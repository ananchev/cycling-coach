package reporting

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	"cycling-coach/internal/storage"
)

// openEditorTestDB mints an in-memory SQLite with the full schema applied
// and returns the raw *sql.DB the editor needs. Test helper, no
// orchestration baggage.
func openEditorTestDB(t *testing.T) *sql.DB {
	t.Helper()
	store, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return store.DB()
}

// seedOpenPlan creates a weekly_plan row covering [start, start+6d] with a
// narrative that contains every ISO date in the window, so the date-anchor
// validator passes by default.
func seedOpenPlan(t *testing.T, db *sql.DB, start time.Time, summary string) int64 {
	t.Helper()
	end := start.AddDate(0, 0, 6)
	var narrative strings.Builder
	narrative.WriteString("# Plan\n\n")
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		narrative.WriteString("## " + d.Format("2006-01-02") + "\n\nSession description here that pads out the narrative for the length floor.\n\n")
	}
	html := "<html>plan</html>"
	sumPtr := summary
	narPtr := narrative.String()
	id, err := storage.UpsertReport(db, &storage.Report{
		Type:          storage.ReportTypeWeeklyPlan,
		WeekStart:     start,
		WeekEnd:       end,
		SummaryText:   &sumPtr,
		NarrativeText: &narPtr,
		FullHTML:      &html,
		SystemPrompt:  "<athlete profile snapshot>",
		UserPrompt:    "<assembled user prompt>",
	})
	if err != nil {
		t.Fatalf("seedOpenPlan: %v", err)
	}
	return id
}

// validContentUpdate returns a PlanContentUpdate that passes every always-on
// validator. Individual tests start from this and break one rule.
func validContentUpdate(start time.Time) PlanContentUpdate {
	end := start.AddDate(0, 0, 6)
	var narrative strings.Builder
	narrative.WriteString("# Updated plan\n\n")
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		narrative.WriteString("## " + d.Format("2006-01-02") + " — Updated session\n\nFresh content for this day, comfortably long enough to pass the length floor.\n\n")
	}
	return PlanContentUpdate{
		NewSummary:      "Updated plan summary for the week.",
		NewNarrative:    narrative.String(),
		ChangeRationale: "Operator requested a content refresh after Tuesday's chat.",
		UserPrompt:      "[mcp:update_current_plan] rationale: …",
		SourceNote:      "chat refresh",
	}
}

func TestUpdateContent_NoOpenPlanReturnsErrNoOpenPlan(t *testing.T) {
	db := openEditorTestDB(t)
	ed := NewPlanEditor(db)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	_, err := ed.UpdateContent(validContentUpdate(start))
	if !errors.Is(err, ErrNoOpenPlan) {
		t.Errorf("err = %v, want ErrNoOpenPlan", err)
	}
}

func TestUpdateContent_LazyV1ThenV2Snapshot(t *testing.T) {
	db := openEditorTestDB(t)
	ed := NewPlanEditor(db)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	planID := seedOpenPlan(t, db, start, "Original summary")

	res, err := ed.UpdateContent(validContentUpdate(start))
	if err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}
	if res.NewVersion != 2 {
		t.Errorf("NewVersion = %d, want 2 (v1 was the lazy snapshot)", res.NewVersion)
	}

	// Both v1 (original) and v2 (edit) must exist.
	var count int
	_ = db.QueryRow(`SELECT COUNT(*) FROM plan_revisions WHERE plan_id = ?`, planID).Scan(&count)
	if count != 2 {
		t.Errorf("plan_revisions rows = %d, want 2", count)
	}

	var v1Summary, v2Summary sql.NullString
	_ = db.QueryRow(`SELECT summary_text FROM plan_revisions WHERE plan_id=? AND version=1`, planID).Scan(&v1Summary)
	_ = db.QueryRow(`SELECT summary_text FROM plan_revisions WHERE plan_id=? AND version=2`, planID).Scan(&v2Summary)
	if v1Summary.String != "Original summary" {
		t.Errorf("v1 captured = %q, want Original summary", v1Summary.String)
	}
	if v2Summary.String != "Updated plan summary for the week." {
		t.Errorf("v2 captured = %q, want updated", v2Summary.String)
	}

	// Live reports row reflects the edit.
	got, _ := storage.GetReportByID(db, planID)
	if got.SummaryText == nil || *got.SummaryText != "Updated plan summary for the week." {
		t.Errorf("live summary = %v, want updated", got.SummaryText)
	}
}

func TestUpdateContent_SecondEditUsesV3NotV2(t *testing.T) {
	db := openEditorTestDB(t)
	ed := NewPlanEditor(db)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	seedOpenPlan(t, db, start, "Original")

	if _, err := ed.UpdateContent(validContentUpdate(start)); err != nil {
		t.Fatalf("first update: %v", err)
	}
	res, err := ed.UpdateContent(validContentUpdate(start))
	if err != nil {
		t.Fatalf("second update: %v", err)
	}
	if res.NewVersion != 3 {
		t.Errorf("NewVersion = %d, want 3 (v1 lazy + v2 first edit + v3 second edit)", res.NewVersion)
	}
}

func TestUpdateContent_MissingRationaleRejected(t *testing.T) {
	db := openEditorTestDB(t)
	ed := NewPlanEditor(db)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	seedOpenPlan(t, db, start, "x")

	in := validContentUpdate(start)
	in.ChangeRationale = "   " // whitespace-only
	_, err := ed.UpdateContent(in)
	var ve *PlanValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("err = %v, want *PlanValidationError", err)
	}
	if !containsString(ve.Reasons, "change_rationale") {
		t.Errorf("reasons %v missing change_rationale check", ve.Reasons)
	}
}

func TestUpdateContent_ShortNarrativeRejected(t *testing.T) {
	db := openEditorTestDB(t)
	ed := NewPlanEditor(db)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	seedOpenPlan(t, db, start, "x")

	in := validContentUpdate(start)
	in.NewNarrative = "too short"
	_, err := ed.UpdateContent(in)
	var ve *PlanValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("err = %v, want validation error", err)
	}
	if !containsString(ve.Reasons, "too short") {
		t.Errorf("reasons %v missing length check", ve.Reasons)
	}
}

func TestUpdateContent_LongSummaryRejected(t *testing.T) {
	db := openEditorTestDB(t)
	ed := NewPlanEditor(db)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	seedOpenPlan(t, db, start, "x")

	in := validContentUpdate(start)
	in.NewSummary = strings.Repeat("x", planSummaryMaxChars+1)
	_, err := ed.UpdateContent(in)
	var ve *PlanValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("err = %v, want validation error", err)
	}
	if !containsString(ve.Reasons, "too long") {
		t.Errorf("reasons %v missing length cap", ve.Reasons)
	}
}

func TestUpdateContent_DateAnchorMissingRejected(t *testing.T) {
	db := openEditorTestDB(t)
	ed := NewPlanEditor(db)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	seedOpenPlan(t, db, start, "x")

	in := validContentUpdate(start)
	// Strip Wednesday from the narrative; validator should catch it.
	in.NewNarrative = strings.ReplaceAll(in.NewNarrative, "2026-05-06", "Wednesday")
	_, err := ed.UpdateContent(in)
	var ve *PlanValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("err = %v, want validation error", err)
	}
	if !containsString(ve.Reasons, "2026-05-06") {
		t.Errorf("reasons %v missing date-anchor check", ve.Reasons)
	}
}

// Regression: UpdateContent must compare a proposed new_week_end against the
// *current* persisted week_end, not against itself. The earlier bug passed
// the effective (post-edit) end as the "current" end, so any extend baked
// into a content edit failed with "new_week_end X must be strictly after
// current week_end X" — same date on both sides.
func TestUpdateContent_ExtendBakedIntoContentUpdate(t *testing.T) {
	db := openEditorTestDB(t)
	ed := NewPlanEditor(db)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	seedOpenPlan(t, db, start, "x") // current week_end = start+6d

	newEnd := start.AddDate(0, 0, 9) // extend by 3 days
	in := validContentUpdate(start)
	in.NewWeekEnd = &newEnd
	// Add date anchors for the extended days so the date-anchor validator
	// is happy with the new effective window.
	for d := start.AddDate(0, 0, 7); !d.After(newEnd); d = d.AddDate(0, 0, 1) {
		in.NewNarrative += "## " + d.Format("2006-01-02") + " — Extended day\n\nFiller content for the extended window.\n\n"
	}

	res, err := ed.UpdateContent(in)
	if err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}
	if !res.WeekEnd.Equal(newEnd) {
		t.Errorf("WeekEnd = %v, want %v", res.WeekEnd, newEnd)
	}
}

func TestExtendEnd_AppliesAndSnapshots(t *testing.T) {
	db := openEditorTestDB(t)
	ed := NewPlanEditor(db)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	planID := seedOpenPlan(t, db, start, "x")
	newEnd := start.AddDate(0, 0, 9)

	res, err := ed.ExtendEnd(PlanExtendEnd{NewWeekEnd: newEnd, SourceNote: "+2 days for recovery"})
	if err != nil {
		t.Fatalf("ExtendEnd: %v", err)
	}
	if !res.WeekEnd.Equal(newEnd) {
		t.Errorf("WeekEnd = %v, want %v", res.WeekEnd, newEnd)
	}
	if res.Source != storage.PlanRevisionSourceMCPExtendEnd {
		t.Errorf("Source = %q, want mcp_extend_end", res.Source)
	}

	// Reports row reflects the new week_end.
	got, _ := storage.GetReportByID(db, planID)
	if !got.WeekEnd.Equal(newEnd) {
		t.Errorf("reports.week_end = %v, want %v", got.WeekEnd, newEnd)
	}

	// Snapshot rows: v1 (lazy original) + v2 (the extend itself).
	var count int
	_ = db.QueryRow(`SELECT COUNT(*) FROM plan_revisions WHERE plan_id=?`, planID).Scan(&count)
	if count != 2 {
		t.Errorf("plan_revisions rows = %d, want 2", count)
	}
}

func TestExtendEnd_ShrinkRejected(t *testing.T) {
	db := openEditorTestDB(t)
	ed := NewPlanEditor(db)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	seedOpenPlan(t, db, start, "x")

	earlier := start.AddDate(0, 0, 4)
	_, err := ed.ExtendEnd(PlanExtendEnd{NewWeekEnd: earlier})
	var ve *PlanValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("err = %v, want PlanValidationError", err)
	}
	if !containsString(ve.Reasons, "extend-only") {
		t.Errorf("reasons %v missing extend-only message", ve.Reasons)
	}
}

func TestExtendEnd_BeyondMaxWindowRejected(t *testing.T) {
	db := openEditorTestDB(t)
	ed := NewPlanEditor(db)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	seedOpenPlan(t, db, start, "x")

	tooFar := start.AddDate(0, 0, planMaxWindowDays+1)
	_, err := ed.ExtendEnd(PlanExtendEnd{NewWeekEnd: tooFar})
	var ve *PlanValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("err = %v, want PlanValidationError", err)
	}
	if !containsString(ve.Reasons, "more than") {
		t.Errorf("reasons %v missing window-bound message", ve.Reasons)
	}
}

func TestExtendEnd_NoOpenPlanReturnsErrNoOpenPlan(t *testing.T) {
	db := openEditorTestDB(t)
	ed := NewPlanEditor(db)
	_, err := ed.ExtendEnd(PlanExtendEnd{NewWeekEnd: time.Now().Add(48 * time.Hour)})
	if !errors.Is(err, ErrNoOpenPlan) {
		t.Errorf("err = %v, want ErrNoOpenPlan", err)
	}
}

func containsString(reasons []string, needle string) bool {
	for _, r := range reasons {
		if strings.Contains(r, needle) {
			return true
		}
	}
	return false
}
