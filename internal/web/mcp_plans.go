package web

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"cycling-coach/internal/reporting"
	"cycling-coach/internal/storage"
)

// MCPPlanWriteOptions toggles registration of the prompt-mutation endpoints
// under /api/mcp/v1/plans/current. Enabled=false (default) makes all three
// (GET/PUT/PATCH) return 403 from the same handler-level gate.
type MCPPlanWriteOptions struct {
	Enabled bool
}

// mcpPlanHandlers groups the dependencies for the plan-edit endpoints. The
// editor encapsulates the snapshot+update transaction; the assembler is
// used to compute the grounding bundle the MCP server returns to the
// calling model so the new plan body can stay anchored in the same context
// a fresh app-generated plan would have used.
type mcpPlanHandlers struct {
	db          *sql.DB
	profilePath string
	editor      *reporting.PlanEditor
	writeOpts   MCPPlanWriteOptions
}

// mountMCPPlanRoutes registers the three plan endpoints onto a router that
// already has the MCP bearer middleware applied. Kept separate from
// mountMCPRoutes so the read-only API surface and the plan-write surface
// can evolve independently.
func mountMCPPlanRoutes(r chiSubrouter, db *sql.DB, profilePath string, opts MCPPlanWriteOptions) {
	h := &mcpPlanHandlers{
		db:          db,
		profilePath: profilePath,
		editor:      reporting.NewPlanEditor(db),
		writeOpts:   opts,
	}
	r.Get("/plans/current", h.getCurrentPlan)
	r.Put("/plans/current", h.putCurrentPlan)
	r.Patch("/plans/current/end", h.patchCurrentPlanEnd)
}

// chiSubrouter is the subset of chi.Router these handlers need — abstracted
// so the test setup can mount on a bare chi router without exposing the
// full Router interface to the rest of the package.
type chiSubrouter interface {
	Get(pattern string, h http.HandlerFunc)
	Put(pattern string, h http.HandlerFunc)
	Patch(pattern string, h http.HandlerFunc)
}

// ── Response shapes ───────────────────────────────────────────────────────────

type mcpPlanCurrentResponse struct {
	CurrentPlan          mcpCurrentPlanDTO    `json:"current_plan"`
	LastReportNarrative  *string              `json:"last_report_narrative"`
	RidesSoFar           []mcpRideSoFarDTO    `json:"rides_so_far"`
	AthleteProfileMD     string               `json:"athlete_profile_markdown"`
	PlanInstructions     string               `json:"plan_instructions"`
}

type mcpCurrentPlanDTO struct {
	ID        int64   `json:"id"`
	WeekStart string  `json:"week_start"`
	WeekEnd   string  `json:"week_end"`
	Summary   *string `json:"summary"`
	Narrative *string `json:"narrative"`
}

type mcpRideSoFarDTO struct {
	Date            string   `json:"date"`
	WorkoutType     string   `json:"workout_type"`
	DurationMin     *float64 `json:"duration_min"`
	AvgPowerW       *float64 `json:"avg_power_w"`
	NormalizedPower *float64 `json:"np_w"`
	IntensityFactor *float64 `json:"if"`
	AvgHR           *float64 `json:"avg_hr"`
	TSS             *float64 `json:"tss"`
	HRDriftPct      *float64 `json:"hr_drift_pct"`
}

type mcpPlanWriteResponseDTO struct {
	PlanID     int64  `json:"plan_id"`
	NewVersion int    `json:"new_version"`
	WeekEnd    string `json:"week_end"`
	AppliedAt  string `json:"applied_at"`
	Source     string `json:"source"`
}

// ── Request shapes ────────────────────────────────────────────────────────────

type mcpPutPlanRequest struct {
	Summary         string  `json:"summary"`
	Narrative       string  `json:"narrative"`
	NewWeekEnd      *string `json:"new_week_end,omitempty"` // YYYY-MM-DD
	ChangeRationale string  `json:"change_rationale"`
	UserPrompt      string  `json:"user_prompt,omitempty"` // synthetic marker assembled by the MCP server; falls back to a default when empty
	SourceNote      string  `json:"source_note,omitempty"`
}

type mcpPatchPlanEndRequest struct {
	NewWeekEnd string `json:"new_week_end"`           // YYYY-MM-DD
	SourceNote string `json:"source_note,omitempty"`
}

// ── Handlers ──────────────────────────────────────────────────────────────────

// getCurrentPlan returns the current open plan together with the grounding
// bundle the calling model uses to draft an edit. Available regardless of
// the write flag — pure read — so the model can still inspect plan context
// when writes are off; the call is gated only by the MCP bearer token.
//
// 404 maps to ErrNoOpenPlan; that's the right shape for "nothing to edit
// right now" rather than 500.
func (h *mcpPlanHandlers) getCurrentPlan(w http.ResponseWriter, r *http.Request) {
	plan, err := storage.GetCurrentOpenPlan(h.db)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeMCPError(w, http.StatusNotFound, "no open plan")
			return
		}
		slog.Error("mcp: getCurrentPlan", "err", err)
		writeMCPError(w, http.StatusInternalServerError, "database error")
		return
	}

	bundle, err := h.buildPlanEditContext(r.Context(), plan)
	if err != nil {
		slog.Error("mcp: getCurrentPlan: context", "err", err)
		writeMCPError(w, http.StatusInternalServerError, "context assembly failed")
		return
	}
	mcpWriteJSON(w, bundle)
}

// putCurrentPlan applies a content edit. The body validator runs on every
// field (length floors, date anchors, extend-only week_end); the editor
// itself takes care of snapshot+update+re-render atomically.
//
// user_prompt has a guaranteed value even when the caller didn't supply one:
// we always store the synthetic [mcp:update_current_plan] marker so future
// audit reads can distinguish MCP-originated edits from app-generated rows
// at a glance.
func (h *mcpPlanHandlers) putCurrentPlan(w http.ResponseWriter, r *http.Request) {
	if !h.writeOpts.Enabled {
		writeMCPError(w, http.StatusForbidden, "plan writes are disabled (set MCP_PLAN_WRITES_ENABLED=true)")
		return
	}

	var req mcpPutPlanRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeMCPError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	newEnd, err := parseOptionalDate(req.NewWeekEnd)
	if err != nil {
		writeMCPError(w, http.StatusBadRequest, "new_week_end: "+err.Error())
		return
	}

	in := reporting.PlanContentUpdate{
		NewSummary:      req.Summary,
		NewNarrative:    req.Narrative,
		NewWeekEnd:      newEnd,
		ChangeRationale: req.ChangeRationale,
		UserPrompt:      composePlanUserPromptMarker(req.UserPrompt, req.ChangeRationale, "update_current_plan"),
		SourceNote:      req.SourceNote,
	}
	res, err := h.editor.UpdateContent(in)
	h.respondToPlanWrite(w, res, err)
}

// patchCurrentPlanEnd is the metadata-only extend. No content body; the
// editor validates extend-only + window-bound. user_prompt isn't rewritten
// because no narrative changed — we want the existing prompt context to
// remain attached to the (still-current) body.
func (h *mcpPlanHandlers) patchCurrentPlanEnd(w http.ResponseWriter, r *http.Request) {
	if !h.writeOpts.Enabled {
		writeMCPError(w, http.StatusForbidden, "plan writes are disabled (set MCP_PLAN_WRITES_ENABLED=true)")
		return
	}

	var req mcpPatchPlanEndRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeMCPError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	end, err := time.Parse("2006-01-02", req.NewWeekEnd)
	if err != nil {
		writeMCPError(w, http.StatusBadRequest, "new_week_end must be YYYY-MM-DD")
		return
	}

	res, err := h.editor.ExtendEnd(reporting.PlanExtendEnd{
		NewWeekEnd: end,
		SourceNote: req.SourceNote,
	})
	h.respondToPlanWrite(w, res, err)
}

// respondToPlanWrite shapes the JSON response for both write handlers, with
// shared error-mapping: validation → 400, no-open-plan → 404, anything else
// → 500.
func (h *mcpPlanHandlers) respondToPlanWrite(w http.ResponseWriter, res *reporting.PlanUpdateResult, err error) {
	if err != nil {
		var ve *reporting.PlanValidationError
		switch {
		case errors.As(err, &ve):
			writeMCPError(w, http.StatusBadRequest, ve.Error())
		case errors.Is(err, reporting.ErrNoOpenPlan):
			writeMCPError(w, http.StatusNotFound, "no open plan to edit")
		default:
			slog.Error("mcp: plan write", "err", err)
			writeMCPError(w, http.StatusInternalServerError, "plan write failed")
		}
		return
	}
	slog.Info("mcp: plan edit applied",
		"plan_id", res.PlanID, "version", res.NewVersion,
		"source", string(res.Source), "week_end", res.WeekEnd.Format("2006-01-02"))
	mcpWriteJSON(w, mcpPlanWriteResponseDTO{
		PlanID:     res.PlanID,
		NewVersion: res.NewVersion,
		WeekEnd:    res.WeekEnd.Format("2006-01-02"),
		AppliedAt:  res.AppliedAt.Format(time.RFC3339),
		Source:     string(res.Source),
	})
}

// ── Grounding bundle assembly ─────────────────────────────────────────────────

// buildPlanEditContext gathers everything the MCP server needs to return from
// get_plan_edit_context / preview_plan_update: the current plan, the last
// closed weekly_report narrative, the rides done so far during the plan's
// window (so the model can avoid duplicating what was already executed), the
// athlete profile markdown, and the canonical "this is what BuildPrompt
// would have produced" instruction text. Wrapping all of this in one DTO
// keeps the MCP server tool a thin proxy.
func (h *mcpPlanHandlers) buildPlanEditContext(ctx context.Context, plan *storage.Report) (mcpPlanCurrentResponse, error) {
	out := mcpPlanCurrentResponse{
		CurrentPlan: mcpCurrentPlanDTO{
			ID:        plan.ID,
			WeekStart: plan.WeekStart.Format("2006-01-02"),
			WeekEnd:   plan.WeekEnd.Format("2006-01-02"),
			Summary:   plan.SummaryText,
			Narrative: plan.NarrativeText,
		},
	}

	// Last weekly_report narrative — what we just closed before this plan
	// was generated. Provides the "what came before" context.
	if last, err := storage.GetLatestReport(h.db, storage.ReportTypeWeeklyReport); err == nil {
		if last.NarrativeText != nil && *last.NarrativeText != "" {
			out.LastReportNarrative = last.NarrativeText
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return mcpPlanCurrentResponse{}, fmt.Errorf("last report: %w", err)
	}

	// Rides done so far in this plan's window — list_workouts surface,
	// trimmed to a compact subset. Pass today as the upper bound so the
	// caller sees only what has actually happened.
	queryTo := time.Now().UTC()
	if queryTo.Before(plan.WeekEnd) {
		// If queryTo is mid-window, only ride days <= today are returned.
	} else {
		queryTo = plan.WeekEnd
	}
	rides, err := storage.ListWorkoutsForMCP(h.db, storage.WorkoutFilter{
		From: plan.WeekStart,
		To:   queryTo.AddDate(0, 0, 1), // inclusive of today's rides (the +1d trick we already use elsewhere)
	}, 200)
	if err != nil {
		return mcpPlanCurrentResponse{}, fmt.Errorf("rides so far: %w", err)
	}
	out.RidesSoFar = make([]mcpRideSoFarDTO, 0, len(rides))
	for _, w := range rides {
		var durMin *float64
		if w.DurationSec != nil {
			d := float64(*w.DurationSec) / 60.0
			durMin = &d
		}
		wt := ""
		if w.WorkoutType != nil {
			wt = *w.WorkoutType
		}
		out.RidesSoFar = append(out.RidesSoFar, mcpRideSoFarDTO{
			Date:            w.StartedAt.Format("2006-01-02"),
			WorkoutType:     wt,
			DurationMin:     durMin,
			AvgPowerW:       w.AvgPower,
			NormalizedPower: w.NormalizedPower,
			IntensityFactor: w.IntensityFactor,
			AvgHR:           w.AvgHR,
			TSS:             w.TSS,
			HRDriftPct:      w.HRDriftPct,
		})
	}

	// Athlete profile + canonical plan-template instructions: the same body
	// BuildPrompt produces for a plan covering this period. The model sees
	// exactly what a fresh app-generation would have been grounded on.
	profileMD, err := readFileTrimmed(h.profilePath)
	if err != nil {
		return mcpPlanCurrentResponse{}, fmt.Errorf("profile: %w", err)
	}
	out.AthleteProfileMD = profileMD

	planInput, err := reporting.AssembleInput(ctx, h.db, h.profilePath, storage.ReportTypeWeeklyPlan, plan.WeekStart, plan.WeekEnd)
	if err != nil {
		return mcpPlanCurrentResponse{}, fmt.Errorf("plan instructions: %w", err)
	}
	out.PlanInstructions = reporting.BuildPrompt(planInput)

	return out, nil
}

// composePlanUserPromptMarker is the canonical synthetic user_prompt for
// MCP-originated edits. When the MCP server already passed a fully-formed
// marker (its preferred mode) we trust it; otherwise we synthesize a
// minimum-viable one so the snapshot row always has the diagnostic info
// future-you needs to tell MCP edits apart from app-generated rows.
func composePlanUserPromptMarker(provided, rationale, action string) string {
	if strings.TrimSpace(provided) != "" {
		return provided
	}
	return fmt.Sprintf("[mcp:%s at=%s]\nrationale: %s",
		action, time.Now().UTC().Format(time.RFC3339), strings.TrimSpace(rationale))
}

func parseOptionalDate(s *string) (*time.Time, error) {
	if s == nil || *s == "" {
		return nil, nil
	}
	t, err := time.Parse("2006-01-02", *s)
	if err != nil {
		return nil, fmt.Errorf("must be YYYY-MM-DD")
	}
	return &t, nil
}

// readFileTrimmed reads a file and returns its content, trimming trailing
// whitespace. Used for the athlete profile so the API response is canonical.
func readFileTrimmed(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(data), "\n"), nil
}
