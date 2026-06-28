package reporting

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"cycling-coach/internal/storage"
)

// ErrTargetExists signals that a report/plan already exists for the target
// window and the caller did not pass Overwrite=true. The HTTP layer maps it to
// 409 Conflict so the agent must come back for explicit confirmation before
// clobbering an existing row.
var ErrTargetExists = errors.New("target already exists")

// reportSummaryMaxLines bounds the report summary to the Telegram-compact shape
// the report output-format contract specifies ("max 5 lines, no markdown").
// This is the convention the app-generated report follows via the prompt; the
// agent-authored path enforces it so MCP-written reports match.
const reportSummaryMaxLines = 5

// agent_close.go holds the provider-free close-block writers used by the
// agent-driven MCP flow. Unlike Orchestrator.GenerateCloseBlock — which calls
// Anthropic server-side — these persist content that the MCP-connected agent
// authored itself. The app's job is only to validate, render, and store:
// RenderHTML → UpsertReport, the same tail Generate runs once the provider
// returns. The server-side generator (and the admin UI that drives it) is
// untouched.

// AgentReportInput is the agent-authored weekly_report for a closed block. The
// window is inferred from the latest saved report (see ResolveCloseBlockWindow)
// so the caller supplies only the end date plus, on the first ever close, the
// one-time bootstrap start.
type AgentReportInput struct {
	BlockEnd          time.Time
	InitialBlockStart *time.Time // required only when no prior weekly report exists
	Summary           string
	Narrative         string
	ChangeRationale   string // required, non-empty — captured in the audit marker
	UserPrompt        string // synthetic marker built by the caller (falls back below)
	// Overwrite must be true to replace an existing report for the resolved
	// window; otherwise WriteAgentReport returns ErrTargetExists. Guards against
	// clobbering a prior close without explicit confirmation.
	Overwrite bool
}

// AgentPlanInput is the agent-authored weekly_plan for an explicit window. The
// agent picks the window (typically the 7 days after the block it just closed),
// so both ends are supplied directly rather than inferred.
type AgentPlanInput struct {
	WeekStart       time.Time
	WeekEnd         time.Time
	Summary         string
	Narrative       string
	ChangeRationale string // required, non-empty
	UserPrompt      string // synthetic marker built by the caller (falls back below)
	// Overwrite must be true to replace an existing plan for WeekStart;
	// otherwise WriteAgentPlan returns ErrTargetExists.
	Overwrite bool
}

// AgentWriteResult is the metadata returned to the caller after a successful
// agent-authored write — enough for the MCP response and the audit log.
type AgentWriteResult struct {
	ReportID  int64
	Type      storage.ReportType
	WeekStart time.Time
	WeekEnd   time.Time
}

// WriteAgentReport persists an agent-authored weekly_report for the closed
// block. The window is resolved with the shared close-block logic; content is
// validated (length floors only — a report is retrospective prose, not a
// per-day plan), rendered, and upserted. The athlete profile active at write
// time is captured as the report's system_prompt so the stored row matches the
// shape an app-generated report would have.
//
// Errors:
//   - *PlanValidationError when the content fails the always-on validators
//   - ErrTargetExists when a report already covers the window and Overwrite is
//     false — the HTTP layer maps it to 409
//   - a plain window error from ResolveCloseBlockWindow (no prior report /
//     end-before-start) — the HTTP layer maps these to 400
func WriteAgentReport(db *sql.DB, profilePath string, in AgentReportInput) (*AgentWriteResult, error) {
	blockStart, blockEnd, err := ResolveCloseBlockWindow(db, in.BlockEnd, in.InitialBlockStart)
	if err != nil {
		return nil, err
	}

	if vErr := validateReportContent(in.ChangeRationale, in.Summary, in.Narrative); vErr != nil {
		return nil, vErr
	}

	if err := guardOverwrite(db, storage.ReportTypeWeeklyReport, blockStart, in.Overwrite); err != nil {
		return nil, err
	}

	systemPrompt, err := readProfileForSystemPrompt(profilePath)
	if err != nil {
		return nil, err
	}

	id, err := upsertAgentContent(db, storage.ReportTypeWeeklyReport, blockStart, blockEnd,
		in.Summary, in.Narrative, systemPrompt, in.UserPrompt)
	if err != nil {
		return nil, err
	}
	return &AgentWriteResult{
		ReportID:  id,
		Type:      storage.ReportTypeWeeklyReport,
		WeekStart: blockStart,
		WeekEnd:   blockEnd,
	}, nil
}

// WriteAgentPlan persists an agent-authored weekly_plan for the supplied
// window. Content is validated with the full plan rules (length floors plus the
// per-day ISO date-anchor check) so a created plan has the same structural
// guarantees as one the app generated. The window itself must be a forward,
// sane range (week_end ≥ week_start, within planMaxWindowDays).
func WriteAgentPlan(db *sql.DB, profilePath string, in AgentPlanInput) (*AgentWriteResult, error) {
	weekStart := dateOnly(in.WeekStart)
	weekEnd := dateOnly(in.WeekEnd)

	if vErr := validatePlanWindowAndContent(weekStart, weekEnd, in.ChangeRationale, in.Summary, in.Narrative); vErr != nil {
		return nil, vErr
	}

	if err := guardOverwrite(db, storage.ReportTypeWeeklyPlan, weekStart, in.Overwrite); err != nil {
		return nil, err
	}

	systemPrompt, err := readProfileForSystemPrompt(profilePath)
	if err != nil {
		return nil, err
	}

	id, err := upsertAgentContent(db, storage.ReportTypeWeeklyPlan, weekStart, weekEnd,
		in.Summary, in.Narrative, systemPrompt, in.UserPrompt)
	if err != nil {
		return nil, err
	}
	return &AgentWriteResult{
		ReportID:  id,
		Type:      storage.ReportTypeWeeklyPlan,
		WeekStart: weekStart,
		WeekEnd:   weekEnd,
	}, nil
}

// upsertAgentContent renders the HTML body and upserts the reports row. Shared
// by both writers; UpsertReport keys on (type, week_start) so a re-run for the
// same window overwrites in place.
func upsertAgentContent(db *sql.DB, t storage.ReportType, weekStart, weekEnd time.Time,
	summary, narrative, systemPrompt, userPrompt string) (int64, error) {

	html, err := RenderHTML(t, weekStart, weekEnd, &ReportOutput{Summary: summary, Narrative: narrative})
	if err != nil {
		return 0, fmt.Errorf("reporting.upsertAgentContent: render: %w", err)
	}
	report := &storage.Report{
		Type:          t,
		WeekStart:     weekStart,
		WeekEnd:       weekEnd,
		SummaryText:   &summary,
		SystemPrompt:  systemPrompt,
		UserPrompt:    userPrompt,
		NarrativeText: &narrative,
		FullHTML:      &html,
	}
	id, err := storage.UpsertReport(db, report)
	if err != nil {
		return 0, fmt.Errorf("reporting.upsertAgentContent: upsert: %w", err)
	}
	return id, nil
}

// readProfileForSystemPrompt loads the athlete profile to store as the row's
// system_prompt, mirroring Generate (which uses input.AthleteProfile). A
// missing profile is fatal — every generated row carries one.
func readProfileForSystemPrompt(profilePath string) (string, error) {
	data, err := os.ReadFile(profilePath)
	if err != nil {
		return "", fmt.Errorf("reporting: read athlete profile for system_prompt: %w", err)
	}
	return string(data), nil
}

// ── Overwrite guard ───────────────────────────────────────────────────────────

// guardOverwrite returns ErrTargetExists when a row of the given type already
// exists for weekStart and overwrite is false. This forces the agent to obtain
// explicit confirmation before clobbering a previously-closed report or plan.
func guardOverwrite(db *sql.DB, t storage.ReportType, weekStart time.Time, overwrite bool) error {
	if overwrite {
		return nil
	}
	_, err := storage.GetReport(db, t, weekStart)
	switch {
	case err == nil:
		return fmt.Errorf("a %s already exists for %s; pass overwrite=true to replace it: %w",
			t, weekStart.Format("2006-01-02"), ErrTargetExists)
	case errors.Is(err, sql.ErrNoRows):
		return nil
	default:
		return fmt.Errorf("reporting.guardOverwrite: %w", err)
	}
}

// ── Validators ──────────────────────────────────────────────────────────────

// validateReportContent runs the report-specific floors: rationale present,
// summary a compact Telegram-style blurb (non-empty, ≤ reportSummaryMaxLines),
// narrative ≥ min. The summary line cap mirrors the report output-format
// contract so MCP-authored reports match the app-generated convention.
func validateReportContent(rationale, summary, narrative string) error {
	var reasons []string
	if strings.TrimSpace(rationale) == "" {
		reasons = append(reasons, "change_rationale is required and must be non-empty")
	}
	if strings.TrimSpace(summary) == "" {
		reasons = append(reasons, "summary must be non-empty")
	} else if lines := summaryLineCount(summary); lines > reportSummaryMaxLines {
		reasons = append(reasons, fmt.Sprintf("summary must be a compact Telegram-style blurb of at most %d lines (got %d) — keep it plain text, no markdown",
			reportSummaryMaxLines, lines))
	}
	if n := len(strings.TrimSpace(narrative)); n < planNarrativeMinChars {
		reasons = append(reasons, fmt.Sprintf("narrative is too short (%d chars, minimum %d)", n, planNarrativeMinChars))
	}
	if len(reasons) > 0 {
		return &PlanValidationError{Reasons: reasons}
	}
	return nil
}

// summaryLineCount counts non-empty lines in the trimmed summary.
func summaryLineCount(summary string) int {
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(summary), "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}

// validatePlanWindowAndContent is the plan content floors plus the plan-only
// rules: a sane forward window and a per-day date anchor for every day in it.
func validatePlanWindowAndContent(weekStart, weekEnd time.Time, rationale, summary, narrative string) error {
	reasons := narrativeContentReasons(rationale, summary, narrative)

	if weekEnd.Before(weekStart) {
		reasons = append(reasons, fmt.Sprintf("week_end %s is before week_start %s",
			weekEnd.Format("2006-01-02"), weekStart.Format("2006-01-02")))
	} else if weekEnd.Sub(weekStart) > time.Duration(planMaxWindowDays)*24*time.Hour {
		reasons = append(reasons, fmt.Sprintf("plan window %s..%s is more than %d days",
			weekStart.Format("2006-01-02"), weekEnd.Format("2006-01-02"), planMaxWindowDays))
	} else if missing := missingDateAnchors(narrative, weekStart, weekEnd); len(missing) > 0 {
		reasons = append(reasons, "narrative is missing date anchors for: "+strings.Join(missing, ", "))
	}

	if len(reasons) > 0 {
		return &PlanValidationError{Reasons: reasons}
	}
	return nil
}

// narrativeContentReasons collects the length-floor reasons shared by report
// and plan writes. Mirrors validatePlanContent's first three checks so the
// agent-write surface enforces the identical floors as plan edits.
func narrativeContentReasons(rationale, summary, narrative string) []string {
	var reasons []string
	if strings.TrimSpace(rationale) == "" {
		reasons = append(reasons, "change_rationale is required and must be non-empty")
	}
	if n := len(strings.TrimSpace(summary)); n == 0 {
		reasons = append(reasons, "summary must be non-empty")
	} else if n > planSummaryMaxChars {
		reasons = append(reasons, fmt.Sprintf("summary is too long (%d chars, max %d)", n, planSummaryMaxChars))
	}
	if n := len(strings.TrimSpace(narrative)); n < planNarrativeMinChars {
		reasons = append(reasons, fmt.Sprintf("narrative is too short (%d chars, minimum %d)", n, planNarrativeMinChars))
	}
	return reasons
}
