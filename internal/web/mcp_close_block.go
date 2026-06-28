package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"cycling-coach/internal/reporting"
	"cycling-coach/internal/storage"
)

// mcp_close_block.go is the app side of the agent-driven close-block flow. The
// MCP-connected agent authors the content (block report, patched profile, next
// plan); these endpoints validate, render, and persist it. No Anthropic call
// happens here — that path is Orchestrator.GenerateCloseBlock, reached only
// through the admin UI and left untouched.
//
// One feature flag (MCP_CLOSE_BLOCK_ENABLED) gates all three writes. The
// read-only close-context endpoint is always available so the agent can inspect
// the window and grounding even when writes are off; the bearer token still
// guards every route.

// MCPCloseBlockOptions toggles registration of the three agent-write endpoints
// under /api/mcp/v1/block. Enabled=false (default) makes the PUT handlers
// return 403; the GET close-context handler is unaffected.
type MCPCloseBlockOptions struct {
	Enabled bool
}

type mcpCloseBlockHandlers struct {
	db          *sql.DB
	profilePath string
	writeOpts   MCPCloseBlockOptions
}

// mountMCPCloseBlockRoutes registers the close-block endpoints onto a router
// that already has the MCP bearer middleware applied. Kept separate from
// mountMCPRoutes / mountMCPPlanRoutes so each write surface stays independent.
func mountMCPCloseBlockRoutes(r chiSubrouter, db *sql.DB, profilePath string, opts MCPCloseBlockOptions) {
	h := &mcpCloseBlockHandlers{db: db, profilePath: profilePath, writeOpts: opts}
	r.Get("/block/close-context", h.getCloseContext)
	r.Put("/block/report", h.putReport)
	r.Put("/block/profile", h.putProfile)
	r.Put("/block/plan", h.putPlan)
}

// ── Response shapes ───────────────────────────────────────────────────────────

type mcpCloseWindow struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type mcpRecentNarrative struct {
	WeekStart string `json:"week_start"`
	WeekEnd   string `json:"week_end"`
	Narrative string `json:"narrative"`
}

type mcpCloseContextResponse struct {
	// Window is the inferred block to close: from = day after the latest saved
	// report (or the bootstrap start), to = the proposed block end.
	Window mcpCloseWindow `json:"window"`
	// BootstrapRequired is true when no prior weekly_report exists, so a write
	// must supply initial_block_start. In that case Window.From is a 28-day
	// hint, not an authoritative start.
	BootstrapRequired bool `json:"bootstrap_required"`
	// ReportExists is true when a weekly_report already covers Window.From — a
	// submit would overwrite it (UpsertReport keys on type+week_start).
	ReportExists bool `json:"report_exists"`
	// SuggestedPlanWindow is the conventional next 7-day plan window
	// (block_end+1 .. +7); the agent may choose a different one.
	SuggestedPlanWindow mcpCloseWindow `json:"suggested_plan_window"`
	// PlanExists is true when a weekly_plan already covers SuggestedPlanWindow.From.
	PlanExists bool `json:"plan_exists"`
	// BlockContextMarkdown is the same assembled grounding the report generator
	// uses (BuildPrompt over the block window) — the agent's primary source.
	BlockContextMarkdown string `json:"block_context_markdown"`
	// RecentReportNarratives are the up-to-3 most recent weekly_report
	// narratives (chronological) for continuity, mirroring the continuity
	// context plan generation receives in the app flow.
	RecentReportNarratives []mcpRecentNarrative `json:"recent_report_narratives"`
	// AthleteProfileMarkdown is the profile the agent should patch and that the
	// written rows will carry as system_prompt.
	AthleteProfileMarkdown string `json:"athlete_profile_markdown"`
}

type mcpAgentWriteResponse struct {
	ReportID  int64  `json:"report_id"`
	Type      string `json:"type"`
	WeekStart string `json:"week_start"`
	WeekEnd   string `json:"week_end"`
	AppliedAt string `json:"applied_at"`
}

type mcpProfileWriteResponseDTO struct {
	BackupPath string `json:"backup_path"`
	AppliedAt  string `json:"applied_at"`
}

// ── Request shapes ────────────────────────────────────────────────────────────

type mcpPutReportRequest struct {
	BlockEnd          string `json:"block_end"`                     // YYYY-MM-DD
	InitialBlockStart string `json:"initial_block_start,omitempty"` // YYYY-MM-DD, first close only
	Summary           string `json:"summary"`
	Narrative         string `json:"narrative"`
	ChangeRationale   string `json:"change_rationale"`
	UserPrompt        string `json:"user_prompt,omitempty"`
	SourceNote        string `json:"source_note,omitempty"`
	Overwrite         bool   `json:"overwrite,omitempty"` // replace an existing report for the window
}

type mcpPutPlanContentRequest struct {
	WeekStart       string `json:"week_start"` // YYYY-MM-DD
	WeekEnd         string `json:"week_end"`   // YYYY-MM-DD
	Summary         string `json:"summary"`
	Narrative       string `json:"narrative"`
	ChangeRationale string `json:"change_rationale"`
	UserPrompt      string `json:"user_prompt,omitempty"`
	SourceNote      string `json:"source_note,omitempty"`
	Overwrite       bool   `json:"overwrite,omitempty"` // replace an existing plan for the window
}

type mcpPutProfileRequest struct {
	Markdown        string `json:"markdown"`
	ChangeRationale string `json:"change_rationale"`
}

// ── Handlers ──────────────────────────────────────────────────────────────────

// getCloseContext returns the block window plus everything the agent needs to
// author the three writes. Read-only and always available (bearer-gated only).
// Optional query params block_end and initial_block_start let the agent preview
// a specific window; defaults are today and the inferred start.
func (h *mcpCloseBlockHandlers) getCloseContext(w http.ResponseWriter, r *http.Request) {
	now := time.Now().UTC()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)

	blockEnd := today
	if s := r.URL.Query().Get("block_end"); s != "" {
		t, err := time.Parse("2006-01-02", s)
		if err != nil {
			writeMCPError(w, http.StatusBadRequest, "block_end must be YYYY-MM-DD")
			return
		}
		blockEnd = t
	}
	var initial *time.Time
	if s := r.URL.Query().Get("initial_block_start"); s != "" {
		t, err := time.Parse("2006-01-02", s)
		if err != nil {
			writeMCPError(w, http.StatusBadRequest, "initial_block_start must be YYYY-MM-DD")
			return
		}
		initial = &t
	}

	from, bootstrap, err := h.inferBlockStart(blockEnd, initial)
	if err != nil {
		slog.Error("mcp: getCloseContext: infer start", "err", err)
		writeMCPError(w, http.StatusInternalServerError, "database error")
		return
	}

	resp, err := h.buildCloseContext(r.Context(), from, blockEnd, bootstrap)
	if err != nil {
		slog.Error("mcp: getCloseContext: build", "err", err)
		writeMCPError(w, http.StatusInternalServerError, "context assembly failed")
		return
	}
	mcpWriteJSON(w, resp)
}

// putReport persists an agent-authored weekly_report for the closed block.
func (h *mcpCloseBlockHandlers) putReport(w http.ResponseWriter, r *http.Request) {
	if !h.writeOpts.Enabled {
		writeMCPError(w, http.StatusForbidden, "close-block writes are disabled (set MCP_CLOSE_BLOCK_ENABLED=true)")
		return
	}
	var req mcpPutReportRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeMCPError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.BlockEnd == "" {
		writeMCPError(w, http.StatusBadRequest, "block_end must be YYYY-MM-DD")
		return
	}
	blockEnd, err := time.Parse("2006-01-02", req.BlockEnd)
	if err != nil {
		writeMCPError(w, http.StatusBadRequest, "block_end must be YYYY-MM-DD")
		return
	}
	var initial *time.Time
	if req.InitialBlockStart != "" {
		t, perr := time.Parse("2006-01-02", req.InitialBlockStart)
		if perr != nil {
			writeMCPError(w, http.StatusBadRequest, "initial_block_start must be YYYY-MM-DD")
			return
		}
		initial = &t
	}

	res, err := reporting.WriteAgentReport(h.db, h.profilePath, reporting.AgentReportInput{
		BlockEnd:          blockEnd,
		InitialBlockStart: initial,
		Summary:           req.Summary,
		Narrative:         req.Narrative,
		ChangeRationale:   req.ChangeRationale,
		UserPrompt:        composeCloseUserPromptMarker(req.UserPrompt, req.ChangeRationale, "submit_block_report"),
		Overwrite:         req.Overwrite,
	})
	h.respondAgentWrite(w, res, err)
}

// putPlan persists an agent-authored weekly_plan for the supplied window.
func (h *mcpCloseBlockHandlers) putPlan(w http.ResponseWriter, r *http.Request) {
	if !h.writeOpts.Enabled {
		writeMCPError(w, http.StatusForbidden, "close-block writes are disabled (set MCP_CLOSE_BLOCK_ENABLED=true)")
		return
	}
	var req mcpPutPlanContentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeMCPError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	weekStart, err := time.Parse("2006-01-02", req.WeekStart)
	if err != nil {
		writeMCPError(w, http.StatusBadRequest, "week_start must be YYYY-MM-DD")
		return
	}
	weekEnd, err := time.Parse("2006-01-02", req.WeekEnd)
	if err != nil {
		writeMCPError(w, http.StatusBadRequest, "week_end must be YYYY-MM-DD")
		return
	}

	res, err := reporting.WriteAgentPlan(h.db, h.profilePath, reporting.AgentPlanInput{
		WeekStart:       weekStart,
		WeekEnd:         weekEnd,
		Summary:         req.Summary,
		Narrative:       req.Narrative,
		ChangeRationale: req.ChangeRationale,
		UserPrompt:      composeCloseUserPromptMarker(req.UserPrompt, req.ChangeRationale, "create_next_plan"),
		Overwrite:       req.Overwrite,
	})
	h.respondAgentWrite(w, res, err)
}

// putProfile overwrites the athlete profile with an agent-authored body, after
// the same 8-section + length validation EvolveProfile uses, preserving a
// timestamped backup. change_rationale is required and logged for the audit
// trail (the file backup is the recovery path; there's no structured store).
func (h *mcpCloseBlockHandlers) putProfile(w http.ResponseWriter, r *http.Request) {
	if !h.writeOpts.Enabled {
		writeMCPError(w, http.StatusForbidden, "close-block writes are disabled (set MCP_CLOSE_BLOCK_ENABLED=true)")
		return
	}
	var req mcpPutProfileRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeMCPError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.Markdown) == "" {
		writeMCPError(w, http.StatusBadRequest, "missing required field: markdown")
		return
	}
	if strings.TrimSpace(req.ChangeRationale) == "" {
		writeMCPError(w, http.StatusBadRequest, "change_rationale is required and must be non-empty")
		return
	}

	res, err := reporting.WriteProfile(h.profilePath, req.Markdown)
	if err != nil {
		var pve *reporting.ProfileValidationError
		if errors.As(err, &pve) {
			writeMCPError(w, http.StatusBadRequest, pve.Error())
			return
		}
		slog.Error("mcp: putProfile", "err", err)
		writeMCPError(w, http.StatusInternalServerError, "profile write failed")
		return
	}
	slog.Info("mcp: athlete profile updated (agent-authored)",
		"backup", res.BackupPath, "rationale", strings.TrimSpace(req.ChangeRationale))
	mcpWriteJSON(w, mcpProfileWriteResponseDTO{
		BackupPath: res.BackupPath,
		AppliedAt:  time.Now().UTC().Format(time.RFC3339),
	})
}

// respondAgentWrite shapes the JSON response for putReport/putPlan with shared
// error mapping: content validation → 400, window-inference errors (no prior
// report / end before start) → 400, anything else → 500.
func (h *mcpCloseBlockHandlers) respondAgentWrite(w http.ResponseWriter, res *reporting.AgentWriteResult, err error) {
	if err != nil {
		var ve *reporting.PlanValidationError
		switch {
		case errors.As(err, &ve):
			writeMCPError(w, http.StatusBadRequest, ve.Error())
		case errors.Is(err, reporting.ErrTargetExists):
			// Exists and overwrite not granted — 409 so the agent comes back
			// for explicit confirmation before clobbering the row.
			writeMCPError(w, http.StatusConflict, err.Error())
		case isWindowInferenceError(err):
			writeMCPError(w, http.StatusBadRequest, err.Error())
		default:
			slog.Error("mcp: agent write", "err", err)
			writeMCPError(w, http.StatusInternalServerError, "write failed")
		}
		return
	}
	slog.Info("mcp: agent content written",
		"id", res.ReportID, "type", string(res.Type),
		"week_start", res.WeekStart.Format("2006-01-02"), "week_end", res.WeekEnd.Format("2006-01-02"))
	mcpWriteJSON(w, mcpAgentWriteResponse{
		ReportID:  res.ReportID,
		Type:      string(res.Type),
		WeekStart: res.WeekStart.Format("2006-01-02"),
		WeekEnd:   res.WeekEnd.Format("2006-01-02"),
		AppliedAt: time.Now().UTC().Format(time.RFC3339),
	})
}

// ── Context assembly ──────────────────────────────────────────────────────────

// inferBlockStart resolves the block start without erroring on the bootstrap
// case: when no prior weekly_report exists it returns bootstrap=true and a
// 28-day hint (or the supplied initial start) so the context call can still
// assemble grounding. Only genuine DB errors are returned.
func (h *mcpCloseBlockHandlers) inferBlockStart(blockEnd time.Time, initial *time.Time) (time.Time, bool, error) {
	latest, err := storage.GetLatestReport(h.db, storage.ReportTypeWeeklyReport)
	if err == nil {
		return dateOnly(latest.WeekEnd).AddDate(0, 0, 1), false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, err
	}
	if initial != nil && !initial.IsZero() {
		return dateOnly(*initial), true, nil
	}
	return dateOnly(blockEnd).AddDate(0, 0, -28), true, nil
}

func (h *mcpCloseBlockHandlers) buildCloseContext(ctx context.Context, from, to time.Time, bootstrap bool) (mcpCloseContextResponse, error) {
	from = dateOnly(from)
	to = dateOnly(to)

	resp := mcpCloseContextResponse{
		Window:            mcpCloseWindow{From: from.Format("2006-01-02"), To: to.Format("2006-01-02")},
		BootstrapRequired: bootstrap,
	}

	// Overwrite warnings.
	if _, err := storage.GetReport(h.db, storage.ReportTypeWeeklyReport, from); err == nil {
		resp.ReportExists = true
	} else if !errors.Is(err, sql.ErrNoRows) {
		return mcpCloseContextResponse{}, fmt.Errorf("check report exists: %w", err)
	}

	planFrom := to.AddDate(0, 0, 1)
	planTo := planFrom.AddDate(0, 0, 6)
	resp.SuggestedPlanWindow = mcpCloseWindow{From: planFrom.Format("2006-01-02"), To: planTo.Format("2006-01-02")}
	if _, err := storage.GetReport(h.db, storage.ReportTypeWeeklyPlan, planFrom); err == nil {
		resp.PlanExists = true
	} else if !errors.Is(err, sql.ErrNoRows) {
		return mcpCloseContextResponse{}, fmt.Errorf("check plan exists: %w", err)
	}

	// Block grounding — the same assembled view the report generator uses.
	input, err := reporting.AssembleInput(ctx, h.db, h.profilePath, storage.ReportTypeWeeklyReport, from, to)
	if err != nil {
		return mcpCloseContextResponse{}, fmt.Errorf("assemble block context: %w", err)
	}
	md := reporting.BuildPrompt(input)
	if len(md) > mcpBlockContextMaxChars {
		md = md[:mcpBlockContextMaxChars]
	}
	resp.BlockContextMarkdown = md
	resp.AthleteProfileMarkdown = input.AthleteProfile

	// Recent report narratives (chronological, oldest first) for continuity.
	reports, err := storage.ListReports(h.db, storage.ReportTypeWeeklyReport, 3)
	if err != nil {
		return mcpCloseContextResponse{}, fmt.Errorf("recent reports: %w", err)
	}
	for i := len(reports) - 1; i >= 0; i-- {
		rep := reports[i]
		if rep.NarrativeText == nil || *rep.NarrativeText == "" {
			continue
		}
		resp.RecentReportNarratives = append(resp.RecentReportNarratives, mcpRecentNarrative{
			WeekStart: rep.WeekStart.Format("2006-01-02"),
			WeekEnd:   rep.WeekEnd.Format("2006-01-02"),
			Narrative: *rep.NarrativeText,
		})
	}

	return resp, nil
}

// ── helpers ───────────────────────────────────────────────────────────────────

func dateOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// isWindowInferenceError reports whether err is one of the ResolveCloseBlockWindow
// validation failures the HTTP layer should surface as 400 rather than 500.
func isWindowInferenceError(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "no prior weekly report exists") ||
		strings.Contains(msg, "is before inferred block start")
}

// composeCloseUserPromptMarker is the canonical synthetic user_prompt for
// agent-authored close-block rows. When the MCP server passes a fully-formed
// marker we trust it; otherwise we synthesize a minimal one so the stored row
// is distinguishable from app-generated rows in an audit read.
func composeCloseUserPromptMarker(provided, rationale, action string) string {
	if strings.TrimSpace(provided) != "" {
		return provided
	}
	return fmt.Sprintf("[mcp:%s at=%s]\nrationale: %s",
		action, time.Now().UTC().Format(time.RFC3339), strings.TrimSpace(rationale))
}
