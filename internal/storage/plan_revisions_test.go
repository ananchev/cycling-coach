package storage

import (
	"database/sql"
	"errors"
	"testing"
	"time"
)

// seedPlan inserts a weekly_plan row and returns its id. summary/narrative
// are simple non-empty defaults so the snapshot tests can verify they round-
// trip through plan_revisions.
func seedPlan(t *testing.T, db *sql.DB, weekStart, weekEnd time.Time, summary, narrative string) int64 {
	t.Helper()
	s := summary
	n := narrative
	html := "<html>plan</html>"
	id, err := UpsertReport(db, &Report{
		Type:          ReportTypeWeeklyPlan,
		WeekStart:     weekStart,
		WeekEnd:       weekEnd,
		SummaryText:   &s,
		NarrativeText: &n,
		FullHTML:      &html,
		SystemPrompt:  "<athlete profile snapshot>",
		UserPrompt:    "<assembled user prompt>",
	})
	if err != nil {
		t.Fatalf("seedPlan: %v", err)
	}
	return id
}

func seedWeeklyReport(t *testing.T, db *sql.DB, weekStart, weekEnd time.Time) int64 {
	t.Helper()
	s := "report summary"
	n := "report narrative"
	html := "<html>report</html>"
	id, err := UpsertReport(db, &Report{
		Type:          ReportTypeWeeklyReport,
		WeekStart:     weekStart,
		WeekEnd:       weekEnd,
		SummaryText:   &s,
		NarrativeText: &n,
		FullHTML:      &html,
	})
	if err != nil {
		t.Fatalf("seedWeeklyReport: %v", err)
	}
	return id
}

func TestGetCurrentOpenPlan_PicksLatestUnmatchedPlan(t *testing.T) {
	db := openTestDB(t)

	week1Start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	week1End := week1Start.AddDate(0, 0, 6)
	week2Start := week1Start.AddDate(0, 0, 7)
	week2End := week2Start.AddDate(0, 0, 6)

	// Closed cycle: plan + matching report for week 1.
	seedPlan(t, db, week1Start, week1End, "old summary", "old narrative")
	seedWeeklyReport(t, db, week1Start, week1End)

	// Open plan for week 2.
	openID := seedPlan(t, db, week2Start, week2End, "new summary", "new narrative")

	got, err := GetCurrentOpenPlan(db)
	if err != nil {
		t.Fatalf("GetCurrentOpenPlan: %v", err)
	}
	if got.ID != openID {
		t.Errorf("got id %d, want %d (the unmatched plan)", got.ID, openID)
	}
}

func TestGetCurrentOpenPlan_NoOpenPlanReturnsErrNoRows(t *testing.T) {
	db := openTestDB(t)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	seedPlan(t, db, start, end, "summary", "narrative")
	seedWeeklyReport(t, db, start, end)

	_, err := GetCurrentOpenPlan(db)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("err = %v, want sql.ErrNoRows", err)
	}
}

func TestGetCurrentOpenPlan_EmptyDBReturnsErrNoRows(t *testing.T) {
	db := openTestDB(t)
	_, err := GetCurrentOpenPlan(db)
	if !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("err = %v, want sql.ErrNoRows", err)
	}
}

func TestLatestPlanRevisionVersion_ZeroWhenEmpty(t *testing.T) {
	db := openTestDB(t)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	planID := seedPlan(t, db, start, start.AddDate(0, 0, 6), "s", "n")

	v, err := LatestPlanRevisionVersion(db, planID)
	if err != nil {
		t.Fatalf("LatestPlanRevisionVersion: %v", err)
	}
	if v != 0 {
		t.Errorf("version = %d, want 0 (no revisions yet)", v)
	}
}

func TestSnapshotPlan_CapturesCurrentRow(t *testing.T) {
	db := openTestDB(t)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	planID := seedPlan(t, db, start, end, "summary v1", "narrative v1")

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	note := "lazy v1 before MCP edit"
	rev, err := SnapshotPlan(tx, planID, 1, PlanRevisionSourceAppGenerate, &note)
	if err != nil {
		t.Fatalf("SnapshotPlan: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if rev.PlanID != planID || rev.Version != 1 {
		t.Errorf("revision id/version = %d/%d, want %d/1", rev.PlanID, rev.Version, planID)
	}
	if rev.SummaryText == nil || *rev.SummaryText != "summary v1" {
		t.Errorf("revision summary = %v, want summary v1", rev.SummaryText)
	}
	if rev.NarrativeText == nil || *rev.NarrativeText != "narrative v1" {
		t.Errorf("revision narrative = %v, want narrative v1", rev.NarrativeText)
	}
	if rev.Source != PlanRevisionSourceAppGenerate {
		t.Errorf("source = %q, want %q", rev.Source, PlanRevisionSourceAppGenerate)
	}

	// LatestPlanRevisionVersion now returns 1.
	v, _ := LatestPlanRevisionVersion(db, planID)
	if v != 1 {
		t.Errorf("LatestPlanRevisionVersion = %d, want 1", v)
	}
}

func TestSnapshotPlan_RefusesNonPlanRow(t *testing.T) {
	db := openTestDB(t)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	reportID := seedWeeklyReport(t, db, start, end)

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback() //nolint:errcheck
	_, err = SnapshotPlan(tx, reportID, 1, PlanRevisionSourceAppGenerate, nil)
	if err == nil {
		t.Fatal("expected error snapshotting a non-plan report")
	}
}

func TestUpdatePlanContent_ReflectsInReportsRow(t *testing.T) {
	db := openTestDB(t)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	planID := seedPlan(t, db, start, end, "old s", "old n")

	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := UpdatePlanContent(tx, planID, "new s", "new n", "<html>v2</html>", "[mcp:update]", nil); err != nil {
		t.Fatalf("UpdatePlanContent: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}

	got, err := GetReportByID(db, planID)
	if err != nil {
		t.Fatalf("GetReportByID: %v", err)
	}
	if got.SummaryText == nil || *got.SummaryText != "new s" {
		t.Errorf("summary = %v, want new s", got.SummaryText)
	}
	if got.NarrativeText == nil || *got.NarrativeText != "new n" {
		t.Errorf("narrative = %v, want new n", got.NarrativeText)
	}
	if got.UserPrompt != "[mcp:update]" {
		t.Errorf("user_prompt = %q, want [mcp:update]", got.UserPrompt)
	}
	if got.SystemPrompt != "<athlete profile snapshot>" {
		t.Errorf("system_prompt = %q, want preserved (untouched by UpdatePlanContent)", got.SystemPrompt)
	}
	if !got.WeekEnd.Equal(end) {
		t.Errorf("week_end changed unexpectedly: got %v, want %v", got.WeekEnd, end)
	}
}

func TestUpdatePlanContent_WithNewWeekEnd(t *testing.T) {
	db := openTestDB(t)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	newEnd := end.AddDate(0, 0, 2)
	planID := seedPlan(t, db, start, end, "old s", "old n")

	tx, _ := db.Begin()
	if err := UpdatePlanContent(tx, planID, "new s", "new n", "<html>", "[mcp]", &newEnd); err != nil {
		t.Fatalf("UpdatePlanContent: %v", err)
	}
	_ = tx.Commit()

	got, _ := GetReportByID(db, planID)
	if !got.WeekEnd.Equal(newEnd) {
		t.Errorf("week_end = %v, want %v (content update should accept new week_end)", got.WeekEnd, newEnd)
	}
}

func TestUpdatePlanWeekEnd_OnlyMutatesWeekEnd(t *testing.T) {
	db := openTestDB(t)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	newEnd := end.AddDate(0, 0, 3)
	planID := seedPlan(t, db, start, end, "s", "n")

	tx, _ := db.Begin()
	if err := UpdatePlanWeekEnd(tx, planID, newEnd); err != nil {
		t.Fatalf("UpdatePlanWeekEnd: %v", err)
	}
	_ = tx.Commit()

	got, _ := GetReportByID(db, planID)
	if !got.WeekEnd.Equal(newEnd) {
		t.Errorf("week_end = %v, want %v", got.WeekEnd, newEnd)
	}
	if got.SummaryText == nil || *got.SummaryText != "s" {
		t.Errorf("summary was mutated by UpdatePlanWeekEnd: %v", got.SummaryText)
	}
}

func TestSnapshotThenUpdate_LazyV1Plus_V2Pattern(t *testing.T) {
	// Reproduces the exact flow the plan editor will use on the first MCP
	// edit: snapshot v1 (the app-generated original), then bump and write
	// the change, then snapshot v2 — all inside one transaction.
	db := openTestDB(t)
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	planID := seedPlan(t, db, start, start.AddDate(0, 0, 6), "v1 summary", "v1 narrative")

	tx, _ := db.Begin()
	if _, err := SnapshotPlan(tx, planID, 1, PlanRevisionSourceAppGenerate, nil); err != nil {
		t.Fatalf("snapshot v1: %v", err)
	}
	if err := UpdatePlanContent(tx, planID, "v2 summary", "v2 narrative", "<html>v2</html>",
		"[mcp:update_current_plan]\nrationale: travel mid-week", nil); err != nil {
		t.Fatalf("update: %v", err)
	}
	note := "travel mid-week"
	if _, err := SnapshotPlan(tx, planID, 2, PlanRevisionSourceMCPUpdateContent, &note); err != nil {
		t.Fatalf("snapshot v2: %v", err)
	}
	_ = tx.Commit()

	v, _ := LatestPlanRevisionVersion(db, planID)
	if v != 2 {
		t.Errorf("LatestPlanRevisionVersion = %d, want 2", v)
	}

	// Verify v1 captured the original, v2 captured the edit.
	var v1Summary, v2Summary sql.NullString
	_ = db.QueryRow(`SELECT summary_text FROM plan_revisions WHERE plan_id=? AND version=1`, planID).Scan(&v1Summary)
	_ = db.QueryRow(`SELECT summary_text FROM plan_revisions WHERE plan_id=? AND version=2`, planID).Scan(&v2Summary)
	if v1Summary.String != "v1 summary" {
		t.Errorf("v1 snapshot summary = %q, want v1 summary", v1Summary.String)
	}
	if v2Summary.String != "v2 summary" {
		t.Errorf("v2 snapshot summary = %q, want v2 summary", v2Summary.String)
	}
}
