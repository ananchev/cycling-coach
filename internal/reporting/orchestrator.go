package reporting

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"cycling-coach/internal/storage"
)

// Orchestrator coordinates report generation: assembles input, calls the provider,
// renders HTML, and persists the result.
type Orchestrator struct {
	db          *sql.DB
	profilePath string
	provider    Provider
	prompts     *PromptLoader // nil → use defaultPromptLoader
}

// CloseBlockResult is the combined output of closing a completed block and generating the next plan.
type CloseBlockResult struct {
	ReportID        int64
	PlanID          int64
	BlockStart      time.Time
	BlockEnd        time.Time
	PlanStart       time.Time
	PlanEnd         time.Time
	ProfilePatched  bool
	PatchBackupPath string
}

// NewOrchestrator creates an Orchestrator with the given dependencies.
// The prompt loader is sourced from defaultPromptLoader at call time; main.go
// calls SetDefaultPromptLoader during startup so the override-aware loader is
// active before any orchestrator method runs. Tests can attach a custom
// loader via WithPromptLoader.
func NewOrchestrator(db *sql.DB, profilePath string, provider Provider) *Orchestrator {
	return &Orchestrator{
		db:          db,
		profilePath: profilePath,
		provider:    provider,
	}
}

// WithPromptLoader attaches a specific loader to this orchestrator, overriding
// the package default. Mainly useful in tests.
func (o *Orchestrator) WithPromptLoader(loader *PromptLoader) *Orchestrator {
	o.prompts = loader
	return o
}

// promptLoader returns the effective loader (instance-attached or package default).
func (o *Orchestrator) promptLoader() *PromptLoader {
	if o.prompts != nil {
		return o.prompts
	}
	return defaultPromptLoader
}

// PromptLoader returns the loader the orchestrator uses, for admin/inspection
// endpoints. Always non-nil.
func (o *Orchestrator) PromptLoader() *PromptLoader { return o.promptLoader() }

// ModelFor reports which Anthropic model the orchestrator's provider will
// invoke for the given capability. Returns "" when the provider is not a
// *ClaudeProvider (e.g. tests using a stub).
func (o *Orchestrator) ModelFor(cap Capability) string {
	if cp, ok := o.provider.(*ClaudeProvider); ok {
		return cp.ModelFor(cap)
	}
	return ""
}

// EvolveProfile regenerates the athlete profile using the last lastN weekly reports.
// The Orchestrator's provider must be a *ClaudeProvider; an error is returned
// when using a stub provider (e.g. in tests).
func (o *Orchestrator) EvolveProfile(ctx context.Context, lastN int) (*EvolveProfileResult, error) {
	cp, ok := o.provider.(*ClaudeProvider)
	if !ok {
		return nil, fmt.Errorf("reporting.Orchestrator.EvolveProfile: provider does not support raw calls (not a *ClaudeProvider)")
	}
	return EvolveProfile(ctx, o.db, o.profilePath, cp, o.promptLoader(), lastN)
}

// Generate runs the full report pipeline for the given type and week window.
// userPrompt is optional free-text from the athlete (constraints for the plan).
// precedingReports is optional context — when non-empty (typically only on plan
// generation from the close-block flow) it is attached to the prompt so Claude
// can extend recent recommendations rather than restart progression. Pass nil
// when no preceding context applies.
// Returns the ID of the persisted report row.
func (o *Orchestrator) Generate(ctx context.Context, reportType storage.ReportType, weekStart, weekEnd time.Time, userPrompt string, precedingReports []PrecedingReport) (int64, error) {
	slog.Info("reporting: generating", "type", string(reportType), "week_start", weekStart.Format("2006-01-02"))

	input, err := AssembleInput(ctx, o.db, o.profilePath, reportType, weekStart, weekEnd)
	if err != nil {
		return 0, fmt.Errorf("reporting.Orchestrator.Generate: assemble: %w", err)
	}
	input.UserPrompt = userPrompt
	input.PrecedingReports = precedingReports
	systemPrompt := input.AthleteProfile
	userPromptText := BuildPromptWith(o.promptLoader(), input)

	slog.Info("reporting: assembled input", "rides", len(input.Rides), "notes", len(input.Notes))

	output, err := o.provider.Generate(ctx, input)
	if err != nil {
		return 0, fmt.Errorf("reporting.Orchestrator.Generate: provider: %w", err)
	}

	html, err := RenderHTML(reportType, weekStart, weekEnd, output)
	if err != nil {
		return 0, fmt.Errorf("reporting.Orchestrator.Generate: render: %w", err)
	}

	report := &storage.Report{
		Type:          reportType,
		WeekStart:     weekStart,
		WeekEnd:       weekEnd,
		SummaryText:   &output.Summary,
		SystemPrompt:  systemPrompt,
		UserPrompt:    userPromptText,
		NarrativeText: &output.Narrative,
		FullHTML:      &html,
	}

	id, err := storage.UpsertReport(o.db, report)
	if err != nil {
		return 0, fmt.Errorf("reporting.Orchestrator.Generate: upsert report: %w", err)
	}

	slog.Info("reporting: report persisted", "id", id, "type", string(reportType))
	return id, nil
}

// ResolveCloseBlockWindow infers the block window for a close-block run and
// validates the inputs without doing any expensive work. The HTTP layer calls
// this synchronously to surface input errors before kicking off the (long-running)
// async generation; GenerateCloseBlock calls it internally too.
//
// It delegates to the package-level ResolveCloseBlockWindow so the same window
// logic is reachable without an Orchestrator (and therefore without a Claude
// provider) — the agent-driven MCP close-block path needs only the window, not
// the server-side generator.
func (o *Orchestrator) ResolveCloseBlockWindow(blockEnd time.Time, initialBlockStart *time.Time) (time.Time, time.Time, error) {
	return ResolveCloseBlockWindow(o.db, blockEnd, initialBlockStart)
}

// ResolveCloseBlockWindow is the provider-free core of close-block window
// inference. The block starts on the day after the latest weekly report's end
// date; when no prior weekly report exists, initialBlockStart must be provided
// (the one-time bootstrap). Returns the [blockStart, blockEnd] pair (both date-
// only) or an error describing why the window can't be resolved.
func ResolveCloseBlockWindow(db *sql.DB, blockEnd time.Time, initialBlockStart *time.Time) (time.Time, time.Time, error) {
	lastClosed, err := storage.GetLatestReport(db, storage.ReportTypeWeeklyReport)
	var blockStart time.Time
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			if initialBlockStart == nil || initialBlockStart.IsZero() {
				return time.Time{}, time.Time{}, fmt.Errorf("reporting.ResolveCloseBlockWindow: no prior weekly report exists; provide an initial block start for the first close-block run")
			}
			blockStart = dateOnly(*initialBlockStart)
		} else {
			return time.Time{}, time.Time{}, fmt.Errorf("reporting.ResolveCloseBlockWindow: latest weekly report: %w", err)
		}
	} else {
		blockStart = dateOnly(lastClosed.WeekEnd).AddDate(0, 0, 1)
	}
	blockEnd = dateOnly(blockEnd)
	if blockEnd.Before(blockStart) {
		return time.Time{}, time.Time{}, fmt.Errorf("reporting.ResolveCloseBlockWindow: block end %s is before inferred block start %s", blockEnd.Format("2006-01-02"), blockStart.Format("2006-01-02"))
	}
	return blockStart, blockEnd, nil
}

// GenerateCloseBlock closes the current training block and immediately creates the next 7-day plan.
// The closed block starts on the day after the latest weekly report's end date.
// On first use, when no prior weekly report exists, initialBlockStart must be provided.
func (o *Orchestrator) GenerateCloseBlock(ctx context.Context, blockEnd time.Time, initialBlockStart *time.Time, userPrompt string) (*CloseBlockResult, error) {
	blockStart, blockEnd, err := o.ResolveCloseBlockWindow(blockEnd, initialBlockStart)
	if err != nil {
		return nil, err
	}

	// Assemble input first — we need the rides/metrics for both the report and the patch.
	reportInput, err := AssembleInput(ctx, o.db, o.profilePath, storage.ReportTypeWeeklyReport, blockStart, blockEnd)
	if err != nil {
		return nil, fmt.Errorf("reporting.Orchestrator.GenerateCloseBlock: assemble: %w", err)
	}

	reportID, err := o.Generate(ctx, storage.ReportTypeWeeklyReport, blockStart, blockEnd, "", nil)
	if err != nil {
		return nil, fmt.Errorf("reporting.Orchestrator.GenerateCloseBlock: weekly report: %w", err)
	}

	// Attempt weekly profile patch between report and plan generation.
	// The patch updates rolling context so the plan benefits from the freshest profile.
	// Patch failure is non-fatal — log and continue with plan generation.
	var profilePatched bool
	var patchBackupPath string
	if cp, ok := o.provider.(*ClaudeProvider); ok {
		report, getErr := storage.GetReportByID(o.db, reportID)
		if getErr != nil {
			slog.Warn("reporting: could not fetch report for profile patch", "err", getErr)
		} else {
			narrative := ""
			if report.NarrativeText != nil {
				narrative = *report.NarrativeText
			}
			weekMetrics := ComputeWeekMetrics(reportInput)
			patchResult, patchErr := PatchProfile(ctx, o.profilePath, cp, o.promptLoader(), narrative, weekMetrics)
			if patchErr != nil {
				slog.Warn("reporting: profile patch failed (non-fatal, continuing with plan)", "err", patchErr)
			} else {
				profilePatched = true
				patchBackupPath = patchResult.BackupPath
				slog.Info("reporting: profile patched after block close", "backup", patchResult.BackupPath)
			}
		}
	}

	planStart := blockEnd.AddDate(0, 0, 1)
	planEnd := planStart.AddDate(0, 0, 6)

	precedingReports, err := o.LoadPrecedingReports(3)
	if err != nil {
		// Non-fatal — proceed without continuity context.
		slog.Warn("reporting: could not load preceding reports for plan continuity", "err", err)
	}

	planID, err := o.Generate(ctx, storage.ReportTypeWeeklyPlan, planStart, planEnd, userPrompt, precedingReports)
	if err != nil {
		return nil, fmt.Errorf("reporting.Orchestrator.GenerateCloseBlock: weekly plan: %w", err)
	}

	return &CloseBlockResult{
		ReportID:        reportID,
		PlanID:          planID,
		BlockStart:      blockStart,
		BlockEnd:        blockEnd,
		PlanStart:       planStart,
		PlanEnd:         planEnd,
		ProfilePatched:  profilePatched,
		PatchBackupPath: patchBackupPath,
	}, nil
}

func dateOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// LoadPrecedingReports returns up to n most recent weekly_report narratives,
// ordered chronologically (oldest first). Reports without a narrative are skipped.
// Used to give plan generation continuity with recently generated reports.
func (o *Orchestrator) LoadPrecedingReports(n int) ([]PrecedingReport, error) {
	rows, err := storage.ListReports(o.db, storage.ReportTypeWeeklyReport, n)
	if err != nil {
		return nil, fmt.Errorf("reporting.Orchestrator.LoadPrecedingReports: %w", err)
	}
	out := make([]PrecedingReport, 0, len(rows))
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if r.NarrativeText == nil || *r.NarrativeText == "" {
			continue
		}
		out = append(out, PrecedingReport{
			WeekStart: r.WeekStart,
			WeekEnd:   r.WeekEnd,
			Narrative: *r.NarrativeText,
		})
	}
	return out, nil
}
