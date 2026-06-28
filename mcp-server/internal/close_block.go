package internal

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// close_block.go is the MCP-server side of the agent-driven close-block flow.
// The agent — not a server-side Claude call — authors the block report, the
// patched athlete profile, and the next plan; these tools proxy that content to
// the app's /api/mcp/v1/block endpoints. The app's own GenerateCloseBlock path
// (admin UI) is untouched.
//
// Each of the three writes follows the same preview→confirm-token→write shape
// as the plan/prompt write tools, sharing the one token store with a
// previewTokenKindCloseBlock discriminator (targets "report" / "profile" /
// "plan") so cross-flow and cross-step replay are rejected. get_close_block_
// context is read-only and registered unconditionally; the six preview/write
// tools register only when MCP_CLOSE_BLOCK_ENABLED=true.

// requiredProfileSectionsLocal mirrors reporting.requiredProfileSections so the
// profile preview can report missing sections without a round-trip. The app
// re-runs the identical check before persisting (defence-in-depth); skew here
// can only make a preview more permissive, never produce an invalid write. Kept
// in sync by redeploying the MCP server alongside the app.
var requiredProfileSectionsLocal = []string{
	"Heart Rate Zones",
	"Power Zones",
	"How to interpret the pre-computed metrics",
	"Your role as coach",
	"Weekly structure template",
	"Warning flags",
	"Recent training weeks",
	"Stelvio readiness milestones",
}

const profileMinChars = 500

// reportSummaryMaxLines mirrors reporting.reportSummaryMaxLines — the report
// summary is a compact Telegram-style blurb. UX-only; the app re-validates.
const reportSummaryMaxLines = 5

// ── Tool input shapes ─────────────────────────────────────────────────────────

type getCloseBlockContextInput struct {
	BlockEnd          *string `json:"block_end,omitempty"           jsonschema:"Optional proposed block end (YYYY-MM-DD). Defaults to today."`
	InitialBlockStart *string `json:"initial_block_start,omitempty" jsonschema:"Optional bootstrap start (YYYY-MM-DD), only meaningful on the first ever close when no prior report exists."`
}

type previewBlockReportInput struct {
	BlockEnd          string  `json:"block_end"                     jsonschema:"Block end date (YYYY-MM-DD). The start is inferred from the latest saved report."`
	InitialBlockStart *string `json:"initial_block_start,omitempty" jsonschema:"Bootstrap start (YYYY-MM-DD), required only on the first ever close when no prior report exists."`
	Summary           string  `json:"summary"                       jsonschema:"Proposed report summary (Telegram-compact). Max 1000 chars."`
	Narrative         string  `json:"narrative"                     jsonschema:"Proposed report narrative in markdown. Min 300 chars."`
}

type submitBlockReportInput struct {
	BlockEnd          string  `json:"block_end"                     jsonschema:"Same block_end passed to preview_block_report."`
	InitialBlockStart *string `json:"initial_block_start,omitempty" jsonschema:"Same value passed to preview_block_report, if any."`
	Summary           string  `json:"summary"                       jsonschema:"Same body passed to preview_block_report. Must match byte-for-byte."`
	Narrative         string  `json:"narrative"                     jsonschema:"Same body passed to preview_block_report. Must match byte-for-byte."`
	ChangeRationale   string  `json:"change_rationale"              jsonschema:"Required, non-empty. Why this report is being written — captured in the audit marker."`
	ConfirmToken      string  `json:"confirm_token"                 jsonschema:"The token returned by preview_block_report. Single-use; expires after MCP_PROMPT_PREVIEW_TTL."`
	SourceNote        string  `json:"source_note,omitempty"         jsonschema:"Optional short note for the audit marker."`
	Overwrite         bool    `json:"overwrite,omitempty"           jsonschema:"Set true ONLY after the athlete explicitly confirms replacing an existing report for this window. Without it, the write is rejected (409) when a report already exists. Check report_exists from get_close_block_context first."`
}

type previewProfileUpdateInput struct {
	Markdown string `json:"markdown" jsonschema:"Proposed full athlete profile markdown. Must keep all 8 protected section headings and be at least 500 chars."`
}

type updateProfileInput struct {
	Markdown        string `json:"markdown"         jsonschema:"Same markdown passed to preview_profile_update. Must match byte-for-byte."`
	ChangeRationale string `json:"change_rationale" jsonschema:"Required, non-empty. Why the profile is being updated."`
	ConfirmToken    string `json:"confirm_token"    jsonschema:"The token returned by preview_profile_update. Single-use."`
}

type previewNextPlanInput struct {
	WeekStart string `json:"week_start" jsonschema:"Plan start date (YYYY-MM-DD), typically the day after the block just closed."`
	WeekEnd   string `json:"week_end"   jsonschema:"Plan end date (YYYY-MM-DD). Within 14 days of week_start."`
	Summary   string `json:"summary"    jsonschema:"Proposed plan summary (Telegram-compact). Max 1000 chars."`
	Narrative string `json:"narrative"  jsonschema:"Proposed plan narrative in markdown. Must contain every ISO date in the plan window. Min 300 chars."`
}

type createNextPlanInput struct {
	WeekStart       string `json:"week_start"       jsonschema:"Same week_start passed to preview_next_plan."`
	WeekEnd         string `json:"week_end"         jsonschema:"Same week_end passed to preview_next_plan."`
	Summary         string `json:"summary"          jsonschema:"Same body passed to preview_next_plan. Must match byte-for-byte."`
	Narrative       string `json:"narrative"        jsonschema:"Same body passed to preview_next_plan. Must match byte-for-byte."`
	ChangeRationale string `json:"change_rationale" jsonschema:"Required, non-empty. Why this plan is being created."`
	ConfirmToken    string `json:"confirm_token"    jsonschema:"The token returned by preview_next_plan. Single-use."`
	SourceNote      string `json:"source_note,omitempty" jsonschema:"Optional short note for the audit marker."`
	Overwrite       bool   `json:"overwrite,omitempty"   jsonschema:"Set true ONLY after the athlete explicitly confirms replacing an existing plan for this window. Without it, the write is rejected (409) when a plan already exists. Check plan_exists from get_close_block_context first."`
}

// ── Response shapes ───────────────────────────────────────────────────────────

// closeBlockPreviewResult is the common preview payload across the three write
// flows. ConfirmToken/ExpiresAt are populated only when ValidationOK is true.
type closeBlockPreviewResult struct {
	Target           string    `json:"target"` // "report" | "profile" | "plan"
	Proposed         any       `json:"proposed"`
	ProposedSHA256   string    `json:"proposed_sha256"`
	ValidationOK     bool      `json:"validation_ok"`
	ValidationErrors []string  `json:"validation_errors,omitempty"`
	ConfirmToken     string    `json:"confirm_token,omitempty"`
	ExpiresAt        time.Time `json:"expires_at,omitempty"`
}

// ── Tool implementations ──────────────────────────────────────────────────────

// toolGetCloseBlockContext proxies GET /api/mcp/v1/block/close-context. The
// returned bundle has the inferred window, overwrite warnings, the assembled
// block grounding, recent report narratives for continuity, and the athlete
// profile — everything the agent needs to author the three writes.
func toolGetCloseBlockContext(ctx context.Context, client *AppClient, in getCloseBlockContextInput) (*mcp.CallToolResult, any, error) {
	q := url.Values{}
	if in.BlockEnd != nil && *in.BlockEnd != "" {
		q.Set("block_end", *in.BlockEnd)
	}
	if in.InitialBlockStart != nil && *in.InitialBlockStart != "" {
		q.Set("initial_block_start", *in.InitialBlockStart)
	}
	path := "/api/mcp/v1/block/close-context"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return proxyGet(ctx, client, path)
}

// toolPreviewBlockReport validates the proposed report content locally and, on
// success, mints a single-use token bound to (close_block, "report",
// sha256(canonical)). validation_ok=false is a successful preview that surfaces
// the reasons; the token is withheld so submit can't proceed.
func toolPreviewBlockReport(ctx context.Context, client *AppClient, store *promptTokenStore, in previewBlockReportInput) (*mcp.CallToolResult, any, error) {
	if in.BlockEnd == "" || in.Summary == "" || in.Narrative == "" {
		return ToolError("preview_block_report requires block_end, summary, and narrative")
	}
	if _, err := time.Parse("2006-01-02", in.BlockEnd); err != nil {
		return ToolError("block_end must be YYYY-MM-DD")
	}

	reasons := validateReportLocally(in.Summary, in.Narrative)
	canonical := canonicalReportBody(in.BlockEnd, in.InitialBlockStart, in.Summary, in.Narrative)
	res := closeBlockPreviewResult{
		Target: "report",
		Proposed: map[string]any{
			"block_end": in.BlockEnd,
			"summary":   in.Summary,
			"narrative": in.Narrative,
		},
		ProposedSHA256:   sha256Hex([]byte(canonical)),
		ValidationOK:     len(reasons) == 0,
		ValidationErrors: reasons,
	}
	return mintAndMarshal(store, "report", canonical, res)
}

// toolSubmitBlockReport validates the confirm token, then proxies the write to
// PUT /api/mcp/v1/block/report. The app re-runs every validator server-side.
func toolSubmitBlockReport(ctx context.Context, client *AppClient, store *promptTokenStore, in submitBlockReportInput) (*mcp.CallToolResult, any, error) {
	if in.BlockEnd == "" || in.Summary == "" || in.Narrative == "" || in.ConfirmToken == "" {
		return ToolError("submit_block_report requires block_end, summary, narrative, and confirm_token (call preview_block_report first)")
	}
	if strings.TrimSpace(in.ChangeRationale) == "" {
		return ToolError("change_rationale is required and must be non-empty")
	}
	canonical := canonicalReportBody(in.BlockEnd, in.InitialBlockStart, in.Summary, in.Narrative)
	if _, err := store.take(in.ConfirmToken, previewTokenKindCloseBlock, "report", canonical); err != nil {
		return ToolError(err.Error())
	}

	req := map[string]any{
		"block_end":        in.BlockEnd,
		"summary":          in.Summary,
		"narrative":        in.Narrative,
		"change_rationale": in.ChangeRationale,
		"source_note":      in.SourceNote,
		"overwrite":        in.Overwrite,
		"user_prompt":      composeCloseUserPrompt("submit_block_report", in.ChangeRationale, sha256Hex([]byte(canonical))),
	}
	if in.InitialBlockStart != nil && *in.InitialBlockStart != "" {
		req["initial_block_start"] = *in.InitialBlockStart
	}
	return putJSON(ctx, client, "/api/mcp/v1/block/report", req)
}

// toolPreviewProfileUpdate validates the proposed profile locally (length floor
// + every protected section present) and mints a token bound to
// (close_block, "profile", sha256(markdown)) on success.
func toolPreviewProfileUpdate(ctx context.Context, client *AppClient, store *promptTokenStore, in previewProfileUpdateInput) (*mcp.CallToolResult, any, error) {
	if in.Markdown == "" {
		return ToolError("preview_profile_update requires markdown")
	}
	reasons := validateProfileLocally(in.Markdown)
	res := closeBlockPreviewResult{
		Target:           "profile",
		Proposed:         map[string]any{"chars": len(in.Markdown)},
		ProposedSHA256:   sha256Hex([]byte(in.Markdown)),
		ValidationOK:     len(reasons) == 0,
		ValidationErrors: reasons,
	}
	return mintAndMarshal(store, "profile", in.Markdown, res)
}

// toolUpdateAthleteProfile validates the token then proxies PUT
// /api/mcp/v1/block/profile. The app re-validates the 8 protected sections and
// backs up the prior profile.
func toolUpdateAthleteProfile(ctx context.Context, client *AppClient, store *promptTokenStore, in updateProfileInput) (*mcp.CallToolResult, any, error) {
	if in.Markdown == "" || in.ConfirmToken == "" {
		return ToolError("update_athlete_profile requires markdown and confirm_token (call preview_profile_update first)")
	}
	if strings.TrimSpace(in.ChangeRationale) == "" {
		return ToolError("change_rationale is required and must be non-empty")
	}
	if _, err := store.take(in.ConfirmToken, previewTokenKindCloseBlock, "profile", in.Markdown); err != nil {
		return ToolError(err.Error())
	}
	req := map[string]any{
		"markdown":         in.Markdown,
		"change_rationale": in.ChangeRationale,
	}
	return putJSON(ctx, client, "/api/mcp/v1/block/profile", req)
}

// toolPreviewNextPlan validates the proposed plan content (length floors +
// per-day date anchors + sane forward window) and mints a token bound to
// (close_block, "plan", sha256(canonical)) on success.
func toolPreviewNextPlan(ctx context.Context, client *AppClient, store *promptTokenStore, in previewNextPlanInput) (*mcp.CallToolResult, any, error) {
	if in.WeekStart == "" || in.WeekEnd == "" || in.Summary == "" || in.Narrative == "" {
		return ToolError("preview_next_plan requires week_start, week_end, summary, and narrative")
	}
	weekStart, err := time.Parse("2006-01-02", in.WeekStart)
	if err != nil {
		return ToolError("week_start must be YYYY-MM-DD")
	}
	weekEnd, err := time.Parse("2006-01-02", in.WeekEnd)
	if err != nil {
		return ToolError("week_end must be YYYY-MM-DD")
	}
	reasons := validatePlanContentLocally(in.Summary, in.Narrative, weekStart, weekEnd)
	canonical := canonicalPlanCreateBody(in.WeekStart, in.WeekEnd, in.Summary, in.Narrative)
	res := closeBlockPreviewResult{
		Target: "plan",
		Proposed: map[string]any{
			"week_start": in.WeekStart,
			"week_end":   in.WeekEnd,
			"summary":    in.Summary,
			"narrative":  in.Narrative,
		},
		ProposedSHA256:   sha256Hex([]byte(canonical)),
		ValidationOK:     len(reasons) == 0,
		ValidationErrors: reasons,
	}
	return mintAndMarshal(store, "plan", canonical, res)
}

// toolCreateNextPlan validates the token then proxies PUT /api/mcp/v1/block/plan.
func toolCreateNextPlan(ctx context.Context, client *AppClient, store *promptTokenStore, in createNextPlanInput) (*mcp.CallToolResult, any, error) {
	if in.WeekStart == "" || in.WeekEnd == "" || in.Summary == "" || in.Narrative == "" || in.ConfirmToken == "" {
		return ToolError("create_next_plan requires week_start, week_end, summary, narrative, and confirm_token (call preview_next_plan first)")
	}
	if strings.TrimSpace(in.ChangeRationale) == "" {
		return ToolError("change_rationale is required and must be non-empty")
	}
	canonical := canonicalPlanCreateBody(in.WeekStart, in.WeekEnd, in.Summary, in.Narrative)
	if _, err := store.take(in.ConfirmToken, previewTokenKindCloseBlock, "plan", canonical); err != nil {
		return ToolError(err.Error())
	}
	req := map[string]any{
		"week_start":       in.WeekStart,
		"week_end":         in.WeekEnd,
		"summary":          in.Summary,
		"narrative":        in.Narrative,
		"change_rationale": in.ChangeRationale,
		"source_note":      in.SourceNote,
		"overwrite":        in.Overwrite,
		"user_prompt":      composeCloseUserPrompt("create_next_plan", in.ChangeRationale, sha256Hex([]byte(canonical))),
	}
	return putJSON(ctx, client, "/api/mcp/v1/block/plan", req)
}

// ── helpers ───────────────────────────────────────────────────────────────────

// mintAndMarshal mints a confirm token when res.ValidationOK and serialises the
// preview payload. Shared by all three preview tools.
func mintAndMarshal(store *promptTokenStore, target, canonical string, res closeBlockPreviewResult) (*mcp.CallToolResult, any, error) {
	if res.ValidationOK {
		t, err := store.mint(previewTokenKindCloseBlock, target, canonical)
		if err != nil {
			return AppUnavailableError(err)
		}
		res.ConfirmToken = t.Token
		res.ExpiresAt = t.ExpiresAt
	}
	out, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return AppUnavailableError(err)
	}
	return toolResult(out)
}

// putJSON marshals req and proxies it as a PUT, mapping app errors.
func putJSON(ctx context.Context, client *AppClient, path string, req map[string]any) (*mcp.CallToolResult, any, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return AppUnavailableError(err)
	}
	resp, err := client.Put(ctx, path, payload)
	if err != nil {
		return MapAppError(err)
	}
	return toolResult(resp)
}

// canonicalReportBody is the byte-for-byte string the report token hash binds
// to. Including block_end + initial_block_start means a stale agent can't slip
// a different window past the preview step.
func canonicalReportBody(blockEnd string, initial *string, summary, narrative string) string {
	var sb strings.Builder
	sb.WriteString(summary)
	sb.WriteByte('\n')
	sb.WriteString(narrative)
	sb.WriteByte('\n')
	sb.WriteString(blockEnd)
	if initial != nil && *initial != "" {
		sb.WriteByte('\n')
		sb.WriteString(*initial)
	}
	return sb.String()
}

// canonicalPlanCreateBody binds the plan token to the window + content.
func canonicalPlanCreateBody(weekStart, weekEnd, summary, narrative string) string {
	return strings.Join([]string{summary, narrative, weekStart, weekEnd}, "\n")
}

// composeCloseUserPrompt is the synthetic user_prompt stored on agent-authored
// rows so an audit read can tell them apart from app-generated rows.
func composeCloseUserPrompt(action, rationale, groundingSHA string) string {
	return fmt.Sprintf("[mcp:%s at=%s]\nrationale: %s\ngrounding_sha256: %s",
		action, time.Now().UTC().Format(time.RFC3339), strings.TrimSpace(rationale), groundingSHA)
}

// ── local validators (UX mirrors of the app's always-on checks) ────────────────

func validateReportLocally(summary, narrative string) []string {
	var reasons []string
	if strings.TrimSpace(summary) == "" {
		reasons = append(reasons, "summary must be non-empty")
	} else if lines := summaryLineCount(summary); lines > reportSummaryMaxLines {
		reasons = append(reasons, fmt.Sprintf("summary must be a compact Telegram-style blurb of at most %d lines (got %d) — plain text, no markdown",
			reportSummaryMaxLines, lines))
	}
	if n := len(strings.TrimSpace(narrative)); n < planNarrativeMinChars {
		reasons = append(reasons, fmt.Sprintf("narrative is too short (%d chars, minimum %d)", n, planNarrativeMinChars))
	}
	return reasons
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

func validatePlanContentLocally(summary, narrative string, weekStart, weekEnd time.Time) []string {
	reasons := summaryNarrativeReasons(summary, narrative)
	if weekEnd.Before(weekStart) {
		reasons = append(reasons, fmt.Sprintf("week_end %s is before week_start %s",
			weekEnd.Format("2006-01-02"), weekStart.Format("2006-01-02")))
	} else if weekEnd.Sub(weekStart) > time.Duration(planMaxWindowDays)*24*time.Hour {
		reasons = append(reasons, fmt.Sprintf("plan window %s..%s is more than %d days",
			weekStart.Format("2006-01-02"), weekEnd.Format("2006-01-02"), planMaxWindowDays))
	} else {
		var missing []string
		for d := weekStart; !d.After(weekEnd); d = d.AddDate(0, 0, 1) {
			iso := d.Format("2006-01-02")
			if !strings.Contains(narrative, iso) {
				missing = append(missing, iso)
			}
		}
		if len(missing) > 0 {
			reasons = append(reasons, "narrative is missing date anchors for: "+strings.Join(missing, ", "))
		}
	}
	return reasons
}

func validateProfileLocally(profile string) []string {
	var reasons []string
	if n := len(strings.TrimSpace(profile)); n < profileMinChars {
		reasons = append(reasons, fmt.Sprintf("profile is too short (%d chars, minimum %d)", n, profileMinChars))
	}
	for _, section := range requiredProfileSectionsLocal {
		if !strings.Contains(profile, section) {
			reasons = append(reasons, fmt.Sprintf("required section %q is missing", section))
		}
	}
	return reasons
}

// summaryNarrativeReasons holds the length floors shared by report and plan.
func summaryNarrativeReasons(summary, narrative string) []string {
	var reasons []string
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
