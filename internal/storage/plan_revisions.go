package storage

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// PlanRevisionSource discriminates how a plan_revisions row was produced.
type PlanRevisionSource string

const (
	PlanRevisionSourceAppGenerate      PlanRevisionSource = "app_generate"
	PlanRevisionSourceMCPUpdateContent PlanRevisionSource = "mcp_update_content"
	PlanRevisionSourceMCPExtendEnd     PlanRevisionSource = "mcp_extend_end"
)

// PlanRevision is one snapshot of a weekly_plan row.
type PlanRevision struct {
	ID            int64
	PlanID        int64
	Version       int
	SummaryText   *string
	NarrativeText *string
	FullHTML      *string
	SystemPrompt  string
	UserPrompt    string
	WeekEnd       time.Time
	Source        PlanRevisionSource
	SourceNote    *string
	CreatedAt     time.Time
}

// GetCurrentOpenPlan returns the most recent weekly_plan whose week_start is
// not matched by any weekly_report row. sql.ErrNoRows when no such plan
// exists — caller decides whether that's a 404 or just "nothing to edit yet".
//
// "Most recent" is by week_start DESC then id DESC as a tiebreaker for the
// degenerate case where two plans somehow share a week_start (the
// (type, week_start) unique index normally prevents this, but the ORDER BY
// keeps GetCurrentOpenPlan deterministic regardless).
func GetCurrentOpenPlan(db *sql.DB) (*Report, error) {
	var rep Report
	var repType string
	err := db.QueryRow(`
		SELECT p.id, p.type, p.week_start, p.week_end, p.summary_text,
		       p.system_prompt, p.user_prompt, p.narrative_text, p.full_html, p.created_at
		FROM reports p
		WHERE p.type = ?
		  AND NOT EXISTS (
		      SELECT 1 FROM reports r
		      WHERE r.type = ? AND r.week_start = p.week_start
		  )
		ORDER BY p.week_start DESC, p.id DESC
		LIMIT 1`,
		string(ReportTypeWeeklyPlan), string(ReportTypeWeeklyReport),
	).Scan(
		&rep.ID, &repType, &rep.WeekStart, &rep.WeekEnd, &rep.SummaryText,
		&rep.SystemPrompt, &rep.UserPrompt, &rep.NarrativeText, &rep.FullHTML, &rep.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, sql.ErrNoRows
		}
		return nil, fmt.Errorf("storage.GetCurrentOpenPlan: %w", err)
	}
	rep.Type = ReportType(repType)
	return &rep, nil
}

// DBOrTx is the read-side interface both *sql.DB and *sql.Tx satisfy. Helpers
// that may be called either standalone or inside an open transaction accept
// this rather than *sql.DB — important when the test/runtime pool is pinned
// to one connection (e.g. SQLite :memory:), where a stand-alone query while
// a transaction is open would deadlock.
type DBOrTx interface {
	QueryRow(query string, args ...any) *sql.Row
}

// LatestPlanRevisionVersion returns the highest version recorded for plan_id,
// or 0 when no revisions exist yet (the plan is still in its original
// app-generated state). Used by the editor to decide whether to write the
// lazy v1 snapshot before applying an edit. Accepts either a *sql.DB (for
// read-only callers) or a *sql.Tx (for the editor's atomic update path).
func LatestPlanRevisionVersion(q DBOrTx, planID int64) (int, error) {
	var v sql.NullInt64
	err := q.QueryRow(
		`SELECT MAX(version) FROM plan_revisions WHERE plan_id = ?`, planID,
	).Scan(&v)
	if err != nil {
		return 0, fmt.Errorf("storage.LatestPlanRevisionVersion: %w", err)
	}
	if !v.Valid {
		return 0, nil
	}
	return int(v.Int64), nil
}

// SnapshotPlan inserts a plan_revisions row capturing the current state of
// the reports row identified by planID. The caller computes which version
// number to use (typically LatestPlanRevisionVersion+1) so that lazy
// double-write — v1=original, v2=edit — can happen inside a single
// transaction without race windows.
//
// The reports row is read inside the same transaction the caller passes in,
// so the snapshot is always consistent with what the matching
// UpdatePlanContent / UpdatePlanWeekEnd sees.
func SnapshotPlan(tx *sql.Tx, planID int64, version int, source PlanRevisionSource, sourceNote *string) (*PlanRevision, error) {
	var rep Report
	var repType string
	err := tx.QueryRow(`
		SELECT id, type, week_start, week_end, summary_text,
		       system_prompt, user_prompt, narrative_text, full_html, created_at
		FROM reports WHERE id = ?`, planID,
	).Scan(
		&rep.ID, &repType, &rep.WeekStart, &rep.WeekEnd, &rep.SummaryText,
		&rep.SystemPrompt, &rep.UserPrompt, &rep.NarrativeText, &rep.FullHTML, &rep.CreatedAt,
	)
	if err != nil {
		return nil, fmt.Errorf("storage.SnapshotPlan: read reports row: %w", err)
	}
	if ReportType(repType) != ReportTypeWeeklyPlan {
		return nil, fmt.Errorf("storage.SnapshotPlan: report %d is not a weekly_plan (got %q)", planID, repType)
	}

	now := time.Now().UTC()
	res, err := tx.Exec(`
		INSERT INTO plan_revisions(
			plan_id, version, summary_text, narrative_text, full_html,
			system_prompt, user_prompt, week_end, source, source_note, created_at
		) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		planID, version, rep.SummaryText, rep.NarrativeText, rep.FullHTML,
		rep.SystemPrompt, rep.UserPrompt, rep.WeekEnd, string(source), sourceNote, now,
	)
	if err != nil {
		return nil, fmt.Errorf("storage.SnapshotPlan: insert: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("storage.SnapshotPlan: last id: %w", err)
	}
	return &PlanRevision{
		ID:            id,
		PlanID:        planID,
		Version:       version,
		SummaryText:   rep.SummaryText,
		NarrativeText: rep.NarrativeText,
		FullHTML:      rep.FullHTML,
		SystemPrompt:  rep.SystemPrompt,
		UserPrompt:    rep.UserPrompt,
		WeekEnd:       rep.WeekEnd,
		Source:        source,
		SourceNote:    sourceNote,
		CreatedAt:     now,
	}, nil
}

// UpdatePlanContent mutates the reports row in-place — summary, narrative,
// full HTML, user_prompt (the MCP-source marker + rationale), and optional
// week_end. system_prompt is left untouched so the athlete-profile-at-
// generation-time anchor is preserved across edits; if the operator wants a
// fresh profile they regenerate via close-block.
//
// Always called inside the same transaction as the preceding SnapshotPlan so
// the snapshot + write are atomic. A non-nil newWeekEnd overrides week_end.
func UpdatePlanContent(tx *sql.Tx, planID int64, summary, narrative, fullHTML, userPrompt string, newWeekEnd *time.Time) error {
	if newWeekEnd != nil {
		_, err := tx.Exec(`
			UPDATE reports
			SET summary_text = ?, narrative_text = ?, full_html = ?,
			    user_prompt = ?, week_end = ?
			WHERE id = ? AND type = ?`,
			summary, narrative, fullHTML, userPrompt, *newWeekEnd,
			planID, string(ReportTypeWeeklyPlan),
		)
		if err != nil {
			return fmt.Errorf("storage.UpdatePlanContent: %w", err)
		}
		return nil
	}
	_, err := tx.Exec(`
		UPDATE reports
		SET summary_text = ?, narrative_text = ?, full_html = ?, user_prompt = ?
		WHERE id = ? AND type = ?`,
		summary, narrative, fullHTML, userPrompt,
		planID, string(ReportTypeWeeklyPlan),
	)
	if err != nil {
		return fmt.Errorf("storage.UpdatePlanContent: %w", err)
	}
	return nil
}

// UpdatePlanWeekEnd is the metadata-only update used by extend_current_plan_end.
// Always called inside the same transaction as a SnapshotPlan(source=mcp_extend_end)
// so the snapshot + write are atomic.
func UpdatePlanWeekEnd(tx *sql.Tx, planID int64, newWeekEnd time.Time) error {
	_, err := tx.Exec(`
		UPDATE reports SET week_end = ? WHERE id = ? AND type = ?`,
		newWeekEnd, planID, string(ReportTypeWeeklyPlan),
	)
	if err != nil {
		return fmt.Errorf("storage.UpdatePlanWeekEnd: %w", err)
	}
	return nil
}
