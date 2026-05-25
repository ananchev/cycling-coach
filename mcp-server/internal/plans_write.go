package internal

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The plan-mutation tools follow the same defence-in-depth pattern as the
// prompt-mutation tools, with one tweak: the "target" of a plan write is
// always the single current open plan, so we use the literal string
// "current" as the target argument throughout. That keeps the
// preview/update token logic identical to the prompt path while making it
// obvious in logs that this isn't a per-filename allowlist.

// ── Tool input shapes ─────────────────────────────────────────────────────────

type getPlanEditContextInput struct{}

type previewPlanUpdateInput struct {
	NewSummary   string  `json:"new_summary"            jsonschema:"Proposed new plan summary (Telegram-compact). Max 1000 chars."`
	NewNarrative string  `json:"new_narrative"          jsonschema:"Proposed new plan narrative in markdown. Must contain every ISO date in the plan window."`
	NewWeekEnd   *string `json:"new_week_end,omitempty" jsonschema:"Optional new week_end (YYYY-MM-DD). Extend-only: must be strictly after the current week_end."`
}

type updatePlanInput struct {
	NewSummary      string  `json:"new_summary"            jsonschema:"Same body passed to preview_plan_update. Must match byte-for-byte."`
	NewNarrative    string  `json:"new_narrative"          jsonschema:"Same body passed to preview_plan_update. Must match byte-for-byte."`
	NewWeekEnd      *string `json:"new_week_end,omitempty" jsonschema:"Optional new week_end (YYYY-MM-DD); must match the value used in preview_plan_update."`
	ChangeRationale string  `json:"change_rationale"       jsonschema:"Required, non-empty. Explain why this edit is being made — captures the conversation context for the audit trail."`
	ConfirmToken    string  `json:"confirm_token"          jsonschema:"The token returned by preview_plan_update. Single-use; expires after MCP_PROMPT_PREVIEW_TTL."`
	SourceNote      string  `json:"source_note,omitempty"  jsonschema:"Optional short note recorded with the plan_revisions row (e.g. \"travel mid-week\")."`
}

type extendPlanEndInput struct {
	NewWeekEnd string `json:"new_week_end"           jsonschema:"New week_end (YYYY-MM-DD). Extend-only: must be strictly after the current week_end."`
	SourceNote string `json:"source_note,omitempty"  jsonschema:"Optional short note recorded with the plan_revisions row."`
}

// ── Response shapes ───────────────────────────────────────────────────────────

// previewPlanUpdateResult is what claude.ai renders the diff from. The
// grounding_context is forwarded verbatim from the app so the calling model
// can self-conform to the same context a fresh app-generation would use.
type previewPlanUpdateResult struct {
	CurrentPlan       map[string]any `json:"current_plan"`
	ProposedPlan      map[string]any `json:"proposed_plan"`
	ProposedSHA256    string         `json:"proposed_sha256"`
	GroundingContext  map[string]any `json:"grounding_context"`
	ValidationOK      bool           `json:"validation_ok"`
	ValidationErrors  []string       `json:"validation_errors,omitempty"`
	ConfirmToken      string         `json:"confirm_token,omitempty"`
	ExpiresAt         time.Time      `json:"expires_at,omitempty"`
}

// ── Tool implementations ──────────────────────────────────────────────────────

// toolGetPlanEditContext is a thin proxy over GET /api/mcp/v1/plans/current —
// returns whatever grounding bundle the app assembled. Available as a read
// tool regardless of MCP_PLAN_WRITES_ENABLED so the calling model can
// inspect plan context even when writes are off.
func toolGetPlanEditContext(ctx context.Context, client *AppClient, _ getPlanEditContextInput) (*mcp.CallToolResult, any, error) {
	body, err := client.Get(ctx, "/api/mcp/v1/plans/current")
	if err != nil {
		return MapAppError(err)
	}
	return toolResult(body)
}

// toolPreviewPlanUpdate validates the proposed content against the same
// rules the app enforces, then — if validation passes — mints a single-use
// token bound to (kind=plan, target="current", sha256(canonical body)) and
// returns the diff payload + grounding bundle so the operator can review in
// chat before approving.
//
// validation_ok=false is *not* a tool error — it's a successful preview
// that surfaces the reasons so claude.ai can show them inline. The token is
// withheld in that case so update_plan can't be called.
func toolPreviewPlanUpdate(ctx context.Context, client *AppClient, store *promptTokenStore, in previewPlanUpdateInput) (*mcp.CallToolResult, any, error) {
	if in.NewSummary == "" || in.NewNarrative == "" {
		return ToolError("preview_plan_update requires both new_summary and new_narrative")
	}

	// Pull the current plan + grounding bundle from the app. Decode into a
	// generic map so we can forward it as JSON without re-binding to typed
	// DTOs the MCP module would otherwise duplicate.
	body, err := client.Get(ctx, "/api/mcp/v1/plans/current")
	if err != nil {
		return MapAppError(err)
	}
	var bundle map[string]any
	if err := json.Unmarshal(body, &bundle); err != nil {
		return AppUnavailableError(fmt.Errorf("decode /plans/current: %w", err))
	}
	currentPlan, _ := bundle["current_plan"].(map[string]any)

	weekStart, weekEnd, err := planWindowFromBundle(currentPlan)
	if err != nil {
		return AppUnavailableError(err)
	}
	effectiveEnd := weekEnd
	if in.NewWeekEnd != nil && *in.NewWeekEnd != "" {
		t, perr := time.Parse("2006-01-02", *in.NewWeekEnd)
		if perr != nil {
			return ToolError("new_week_end must be YYYY-MM-DD")
		}
		effectiveEnd = t
	}

	validationErrors := validatePlanLocally(in.NewSummary, in.NewNarrative, weekStart, effectiveEnd, weekEnd, in.NewWeekEnd != nil)

	proposed := map[string]any{
		"summary":     in.NewSummary,
		"narrative":   in.NewNarrative,
		"week_end":    effectiveEnd.Format("2006-01-02"),
	}
	canonical := canonicalPlanBody(in.NewSummary, in.NewNarrative, in.NewWeekEnd)
	res := previewPlanUpdateResult{
		CurrentPlan:      currentPlan,
		ProposedPlan:     proposed,
		ProposedSHA256:   sha256Hex([]byte(canonical)),
		GroundingContext: bundle,
		ValidationOK:     len(validationErrors) == 0,
		ValidationErrors: validationErrors,
	}
	if res.ValidationOK {
		t, err := store.mint(previewTokenKindPlan, "current", canonical)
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

// toolUpdateCurrentPlan validates the confirm token (kind=plan, target=
// "current", body hash matches the canonical body returned by preview) and
// proxies the write to the app. The app re-runs its validators server-side
// so a poisoned MCP-server process cannot bypass the schema.
func toolUpdateCurrentPlan(ctx context.Context, client *AppClient, store *promptTokenStore, in updatePlanInput) (*mcp.CallToolResult, any, error) {
	if in.NewSummary == "" || in.NewNarrative == "" || in.ConfirmToken == "" {
		return ToolError("update_current_plan requires new_summary, new_narrative, and confirm_token (call preview_plan_update first)")
	}
	if strings.TrimSpace(in.ChangeRationale) == "" {
		return ToolError("change_rationale is required and must be non-empty")
	}

	canonical := canonicalPlanBody(in.NewSummary, in.NewNarrative, in.NewWeekEnd)
	if _, err := store.take(in.ConfirmToken, previewTokenKindPlan, "current", canonical); err != nil {
		return ToolError(err.Error())
	}

	req := map[string]any{
		"summary":          in.NewSummary,
		"narrative":        in.NewNarrative,
		"change_rationale": in.ChangeRationale,
		"source_note":      in.SourceNote,
		"user_prompt":      composeUpdatePlanUserPrompt(in.ChangeRationale, sha256Hex([]byte(canonical))),
	}
	if in.NewWeekEnd != nil && *in.NewWeekEnd != "" {
		req["new_week_end"] = *in.NewWeekEnd
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return AppUnavailableError(err)
	}
	resp, err := client.Put(ctx, "/api/mcp/v1/plans/current", payload)
	if err != nil {
		return MapAppError(err)
	}
	return toolResult(resp)
}

// toolExtendCurrentPlanEnd proxies PATCH /plans/current/end. No confirm
// token — the field is a single date and the backup chain preserves
// history. claude.ai's per-tool approval + destructiveHint annotation are
// the user-facing guardrails.
func toolExtendCurrentPlanEnd(ctx context.Context, client *AppClient, in extendPlanEndInput) (*mcp.CallToolResult, any, error) {
	if in.NewWeekEnd == "" {
		return ToolError("extend_current_plan_end requires new_week_end (YYYY-MM-DD)")
	}
	if _, err := time.Parse("2006-01-02", in.NewWeekEnd); err != nil {
		return ToolError("new_week_end must be YYYY-MM-DD")
	}
	payload, err := json.Marshal(map[string]string{
		"new_week_end": in.NewWeekEnd,
		"source_note":  in.SourceNote,
	})
	if err != nil {
		return AppUnavailableError(err)
	}
	// chi's PATCH is supported by AppClient.do via the http.MethodPatch
	// constant; we reuse the Put-style call site for consistency.
	resp, err := client.do(ctx, "PATCH", "/api/mcp/v1/plans/current/end", payload)
	if err != nil {
		return MapAppError(err)
	}
	return toolResult(resp)
}

// ── helpers ───────────────────────────────────────────────────────────────────

// canonicalPlanBody is the byte-for-byte string the token hash is bound to.
// Including new_week_end (when set) means a stale plan can't sneak a
// week_end change past the preview step.
func canonicalPlanBody(summary, narrative string, newWeekEnd *string) string {
	var sb strings.Builder
	sb.WriteString(summary)
	sb.WriteByte('\n')
	sb.WriteString(narrative)
	if newWeekEnd != nil && *newWeekEnd != "" {
		sb.WriteByte('\n')
		sb.WriteString(*newWeekEnd)
	}
	return sb.String()
}

// composeUpdatePlanUserPrompt is the synthetic user_prompt the snapshot row
// will carry. Always set so the audit-log readability matches what
// internal/web/mcp_plans.go expects when no marker is supplied via the
// admin UI path.
func composeUpdatePlanUserPrompt(rationale, groundingSHA string) string {
	return fmt.Sprintf("[mcp:update_current_plan at=%s]\nrationale: %s\ngrounding_sha256: %s",
		time.Now().UTC().Format(time.RFC3339),
		strings.TrimSpace(rationale),
		groundingSHA)
}

func planWindowFromBundle(currentPlan map[string]any) (time.Time, time.Time, error) {
	startStr, _ := currentPlan["week_start"].(string)
	endStr, _ := currentPlan["week_end"].(string)
	if startStr == "" || endStr == "" {
		return time.Time{}, time.Time{}, fmt.Errorf("/plans/current missing week_start/week_end")
	}
	start, err := time.Parse("2006-01-02", startStr)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("parse week_start %q: %w", startStr, err)
	}
	end, err := time.Parse("2006-01-02", endStr)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("parse week_end %q: %w", endStr, err)
	}
	return start, end, nil
}

// validatePlanLocally mirrors the app's PlanContentUpdate validator. UX-only:
// the app re-runs every check before persisting, so skew here can only make
// a preview more permissive, never produce an invalid write. The pair stays
// in sync because the MCP server is rebuilt and redeployed alongside the
// app for any rule change.
const (
	planSummaryMaxChars   = 1000
	planNarrativeMinChars = 300
	planMaxWindowDays     = 14
)

func validatePlanLocally(summary, narrative string, weekStart, effectiveEnd, currentEnd time.Time, weekEndProvided bool) []string {
	var reasons []string
	if n := len(strings.TrimSpace(summary)); n == 0 {
		reasons = append(reasons, "new_summary must be non-empty")
	} else if n > planSummaryMaxChars {
		reasons = append(reasons, fmt.Sprintf("new_summary is too long (%d chars, max %d)", n, planSummaryMaxChars))
	}
	if n := len(strings.TrimSpace(narrative)); n < planNarrativeMinChars {
		reasons = append(reasons, fmt.Sprintf("new_narrative is too short (%d chars, minimum %d)", n, planNarrativeMinChars))
	}

	if weekEndProvided {
		if !effectiveEnd.After(currentEnd) {
			reasons = append(reasons, fmt.Sprintf("new_week_end %s must be strictly after current week_end %s (extend-only)",
				effectiveEnd.Format("2006-01-02"), currentEnd.Format("2006-01-02")))
		}
		if effectiveEnd.Sub(weekStart) > time.Duration(planMaxWindowDays)*24*time.Hour {
			reasons = append(reasons, fmt.Sprintf("new_week_end %s is more than %d days from week_start %s",
				effectiveEnd.Format("2006-01-02"), planMaxWindowDays, weekStart.Format("2006-01-02")))
		}
	}

	// Date-anchor check: every ISO date in [weekStart, effectiveEnd] must
	// appear in the narrative.
	var missing []string
	for d := weekStart; !d.After(effectiveEnd); d = d.AddDate(0, 0, 1) {
		iso := d.Format("2006-01-02")
		if !strings.Contains(narrative, iso) {
			missing = append(missing, iso)
		}
	}
	if len(missing) > 0 {
		reasons = append(reasons, "narrative is missing date anchors for: "+strings.Join(missing, ", "))
	}
	return reasons
}
