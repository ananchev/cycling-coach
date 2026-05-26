package reporting

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"cycling-coach/internal/storage"
)

// PlanEditor wraps the storage helpers for editing the current open plan via
// MCP. It enforces the always-on validators (length floors, per-day date
// anchors, extend-only week_end) and re-renders HTML via the existing
// RenderHTML so the /plans/{id} page reflects the edit immediately.
//
// All mutations run inside a single transaction: snapshot of the current
// state → mutation → optional follow-up snapshot of the new state. That
// makes the lazy-v1 / v2 pattern atomic and crash-safe.
type PlanEditor struct {
	db *sql.DB
}

// NewPlanEditor returns an editor bound to the given database handle.
func NewPlanEditor(db *sql.DB) *PlanEditor { return &PlanEditor{db: db} }

// PlanContentUpdate is the input to UpdateContent. Caller has already
// validated the confirm token at the transport layer; the editor still runs
// the always-on validators server-side as defence-in-depth.
type PlanContentUpdate struct {
	NewSummary      string
	NewNarrative    string
	NewWeekEnd      *time.Time // optional — applied as part of the same write when present
	ChangeRationale string     // required, non-empty
	UserPrompt      string     // marker + rationale + grounding sha256 (built by caller)
	SourceNote      string     // short excerpt for plan_revisions.source_note
}

// PlanUpdateResult describes a completed edit for the MCP response and the
// audit log.
type PlanUpdateResult struct {
	PlanID     int64
	NewVersion int
	WeekEnd    time.Time
	AppliedAt  time.Time
	Source     storage.PlanRevisionSource
}

// ErrNoOpenPlan signals that there's no weekly_plan without a matching
// weekly_report. Translated to 404 by the HTTP layer.
var ErrNoOpenPlan = errors.New("no open plan to edit")

// PlanValidationError is the shape returned to the caller when one or more
// always-on validators reject the input. Every reason is surfaced in one
// pass so the MCP tool can show every fix needed without a retry round.
type PlanValidationError struct {
	Reasons []string
}

func (e *PlanValidationError) Error() string {
	if len(e.Reasons) == 1 {
		return "plan update rejected: " + e.Reasons[0]
	}
	return "plan update rejected: " + strings.Join(e.Reasons, "; ")
}

// UpdateContent applies a content edit to the current open plan. Runs the
// lazy-v1 snapshot, the in-place reports update, and the v_next snapshot in
// a single transaction. Returns the new revision metadata.
//
// The athlete profile that was active when the plan was originally
// generated stays in system_prompt — content edits don't refresh it. If the
// operator wants a fresh profile they go through close-block.
func (e *PlanEditor) UpdateContent(in PlanContentUpdate) (*PlanUpdateResult, error) {
	plan, err := storage.GetCurrentOpenPlan(e.db)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNoOpenPlan
		}
		return nil, fmt.Errorf("reporting.PlanEditor.UpdateContent: get open plan: %w", err)
	}

	if vErr := validatePlanContent(plan.WeekStart, plan.WeekEnd, in); vErr != nil {
		return nil, vErr
	}

	html, err := RenderHTML(storage.ReportTypeWeeklyPlan, plan.WeekStart, derefOr(in.NewWeekEnd, plan.WeekEnd),
		&ReportOutput{Summary: in.NewSummary, Narrative: in.NewNarrative})
	if err != nil {
		return nil, fmt.Errorf("reporting.PlanEditor.UpdateContent: render: %w", err)
	}

	return e.applyInTx(plan.ID, storage.PlanRevisionSourceMCPUpdateContent, in.SourceNote, func(tx *sql.Tx) (time.Time, error) {
		if err := storage.UpdatePlanContent(tx, plan.ID, in.NewSummary, in.NewNarrative, html, in.UserPrompt, in.NewWeekEnd); err != nil {
			return time.Time{}, err
		}
		return derefOr(in.NewWeekEnd, plan.WeekEnd), nil
	})
}

// PlanExtendEnd is the input to ExtendEnd. Extend-only: NewWeekEnd must be
// strictly greater than the current week_end. Shrinking belongs to the
// close-block flow.
type PlanExtendEnd struct {
	NewWeekEnd time.Time
	SourceNote string
}

// ExtendEnd applies a metadata-only edit to week_end. No HTML re-render —
// the rendered plan body is unchanged; only the displayed window grows.
func (e *PlanEditor) ExtendEnd(in PlanExtendEnd) (*PlanUpdateResult, error) {
	plan, err := storage.GetCurrentOpenPlan(e.db)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNoOpenPlan
		}
		return nil, fmt.Errorf("reporting.PlanEditor.ExtendEnd: get open plan: %w", err)
	}

	if vErr := validateExtendEnd(plan.WeekStart, plan.WeekEnd, in.NewWeekEnd); vErr != nil {
		return nil, vErr
	}

	return e.applyInTx(plan.ID, storage.PlanRevisionSourceMCPExtendEnd, in.SourceNote, func(tx *sql.Tx) (time.Time, error) {
		if err := storage.UpdatePlanWeekEnd(tx, plan.ID, in.NewWeekEnd); err != nil {
			return time.Time{}, err
		}
		return in.NewWeekEnd, nil
	})
}

// applyInTx runs the lazy-v1 + edit + v_next snapshot sequence atomically.
// The mutate callback performs the actual reports-row write inside the
// transaction and returns the resulting week_end so the result struct can
// report it without an extra read.
func (e *PlanEditor) applyInTx(planID int64, source storage.PlanRevisionSource, sourceNote string,
	mutate func(tx *sql.Tx) (time.Time, error)) (*PlanUpdateResult, error) {

	tx, err := e.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("reporting.PlanEditor.applyInTx: begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	// Query through the transaction so the version read and the snapshots
	// that depend on it stay on the same connection. Avoids a deadlock when
	// the connection pool is pinned to 1 (SQLite :memory:) and keeps the
	// lazy-v1 check inside the atomic window.
	v, err := storage.LatestPlanRevisionVersion(tx, planID)
	if err != nil {
		return nil, fmt.Errorf("reporting.PlanEditor.applyInTx: latest version: %w", err)
	}

	// Lazy v1: capture the app-generated original the first time we touch
	// this plan via MCP. Skipped when revisions already exist.
	if v == 0 {
		if _, err := storage.SnapshotPlan(tx, planID, 1, storage.PlanRevisionSourceAppGenerate, nil); err != nil {
			return nil, fmt.Errorf("reporting.PlanEditor.applyInTx: snapshot v1: %w", err)
		}
		v = 1
	}

	newWeekEnd, err := mutate(tx)
	if err != nil {
		return nil, fmt.Errorf("reporting.PlanEditor.applyInTx: mutate: %w", err)
	}

	nextVersion := v + 1
	var note *string
	if sourceNote != "" {
		note = &sourceNote
	}
	if _, err := storage.SnapshotPlan(tx, planID, nextVersion, source, note); err != nil {
		return nil, fmt.Errorf("reporting.PlanEditor.applyInTx: snapshot v%d: %w", nextVersion, err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("reporting.PlanEditor.applyInTx: commit: %w", err)
	}

	return &PlanUpdateResult{
		PlanID:     planID,
		NewVersion: nextVersion,
		WeekEnd:    newWeekEnd,
		AppliedAt:  time.Now().UTC(),
		Source:     source,
	}, nil
}

// ── Validators ────────────────────────────────────────────────────────────────

const (
	planSummaryMaxChars   = 1000
	planNarrativeMinChars = 300
	planMaxWindowDays     = 14
)

// validatePlanContent checks the four always-on rules for a content edit.
// currentWeekEnd is the persisted plan's week_end (needed so the extend check
// compares new vs current, not new vs new). Date-anchor coverage uses the
// effective end — new if provided, else current — so an extend + rewrite
// still demands a per-day mention across the larger window.
func validatePlanContent(weekStart, currentWeekEnd time.Time, in PlanContentUpdate) error {
	var reasons []string

	if strings.TrimSpace(in.ChangeRationale) == "" {
		reasons = append(reasons, "change_rationale is required and must be non-empty")
	}
	if n := len(strings.TrimSpace(in.NewSummary)); n == 0 {
		reasons = append(reasons, "new_summary must be non-empty")
	} else if n > planSummaryMaxChars {
		reasons = append(reasons, fmt.Sprintf("new_summary is too long (%d chars, max %d)", n, planSummaryMaxChars))
	}
	if n := len(strings.TrimSpace(in.NewNarrative)); n < planNarrativeMinChars {
		reasons = append(reasons, fmt.Sprintf("new_narrative is too short (%d chars, minimum %d)", n, planNarrativeMinChars))
	}

	if in.NewWeekEnd != nil {
		if vErr := validateExtendEnd(weekStart, currentWeekEnd, *in.NewWeekEnd); vErr != nil {
			// Surface inner reasons inline.
			if pve, ok := vErr.(*PlanValidationError); ok {
				reasons = append(reasons, pve.Reasons...)
			} else {
				reasons = append(reasons, vErr.Error())
			}
		}
	}

	// Per-day date-anchor check: every ISO date in [weekStart, effectiveEnd]
	// must appear as a substring of the narrative. Anchors the per-day
	// structure of a plan and catches rewrites that drop days.
	effectiveEnd := derefOr(in.NewWeekEnd, currentWeekEnd)
	missingDates := missingDateAnchors(in.NewNarrative, weekStart, effectiveEnd)
	if len(missingDates) > 0 {
		reasons = append(reasons, "narrative is missing date anchors for: "+strings.Join(missingDates, ", "))
	}

	if len(reasons) > 0 {
		return &PlanValidationError{Reasons: reasons}
	}
	return nil
}

// validateExtendEnd checks the rules for week_end changes — used by both
// extend_current_plan_end and the optional new_week_end on content updates.
// Extend-only: rejects any value that doesn't move week_end strictly
// forward. The 14-day window from week_start is the sanity bound.
//
// When called from validatePlanContent the second arg is the *current*
// week_end (so a no-op-or-shrink is caught); when called by ExtendEnd it's
// the same value. The semantics are: newEnd must be > currentEnd AND
// newEnd must be within planMaxWindowDays of weekStart.
func validateExtendEnd(weekStart, currentEnd, newEnd time.Time) error {
	var reasons []string
	if !newEnd.After(currentEnd) {
		reasons = append(reasons, fmt.Sprintf("new_week_end %s must be strictly after current week_end %s (extend-only)",
			newEnd.Format("2006-01-02"), currentEnd.Format("2006-01-02")))
	}
	if newEnd.Sub(weekStart) > time.Duration(planMaxWindowDays)*24*time.Hour {
		reasons = append(reasons, fmt.Sprintf("new_week_end %s is more than %d days from week_start %s",
			newEnd.Format("2006-01-02"), planMaxWindowDays, weekStart.Format("2006-01-02")))
	}
	if len(reasons) > 0 {
		return &PlanValidationError{Reasons: reasons}
	}
	return nil
}

// missingDateAnchors lists ISO dates from [weekStart, weekEnd] that don't
// appear anywhere in narrative. Empty list = every day is anchored.
func missingDateAnchors(narrative string, weekStart, weekEnd time.Time) []string {
	weekStart = dateOnly(weekStart)
	weekEnd = dateOnly(weekEnd)
	if weekEnd.Before(weekStart) {
		return nil
	}
	var missing []string
	for d := weekStart; !d.After(weekEnd); d = d.AddDate(0, 0, 1) {
		iso := d.Format("2006-01-02")
		if !strings.Contains(narrative, iso) {
			missing = append(missing, iso)
		}
	}
	return missing
}

func derefOr(p *time.Time, fallback time.Time) time.Time {
	if p == nil {
		return fallback
	}
	return *p
}
