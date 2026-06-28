package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"cycling-coach/internal/reporting"
	"cycling-coach/internal/storage"
)

// closeBlockTestRouter wires the MCP routes against a fresh in-memory DB and a
// temp copy of the athlete profile, so profile writes never clobber the shared
// testdata fixture. Returns the router, store, and the temp profile path.
func closeBlockTestRouter(t *testing.T, opts MCPCloseBlockOptions) (http.Handler, *storage.DB, string) {
	t.Helper()
	store, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	src, err := os.ReadFile(mcpTestProfilePath)
	if err != nil {
		t.Fatalf("read fixture profile: %v", err)
	}
	profilePath := filepath.Join(t.TempDir(), "athlete-profile.md")
	if err := os.WriteFile(profilePath, src, 0644); err != nil {
		t.Fatalf("write temp profile: %v", err)
	}

	r := chi.NewRouter()
	mountMCPRoutes(r, store.DB(), profilePath, "", reporting.NewPromptLoader(""), MCPWriteOptions{}, MCPPlanWriteOptions{}, opts)
	return r, store, profilePath
}

// dayAnchoredNarrative returns markdown that mentions every ISO date in
// [start, end] so the plan date-anchor validator passes.
func dayAnchoredNarrative(start, end time.Time) string {
	var b strings.Builder
	b.WriteString("# Plan\n\n")
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		b.WriteString("## " + d.Format("2006-01-02") + "\n\nSession content padded out to clear the 300-char narrative minimum comfortably.\n\n")
	}
	return b.String()
}

func seedReport(t *testing.T, store *storage.DB, start, end time.Time) {
	t.Helper()
	sum := "seed report"
	nar := "narrative body long enough to be meaningful for continuity context."
	html := "<html>r</html>"
	if _, err := storage.UpsertReport(store.DB(), &storage.Report{
		Type:          storage.ReportTypeWeeklyReport,
		WeekStart:     start,
		WeekEnd:       end,
		SummaryText:   &sum,
		NarrativeText: &nar,
		FullHTML:      &html,
	}); err != nil {
		t.Fatalf("seedReport: %v", err)
	}
}

func doJSON(t *testing.T, r http.Handler, method, path string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	r.ServeHTTP(rr, req)
	return rr
}

// ── close-context ──────────────────────────────────────────────────────────────

func TestCloseContext_BootstrapWhenNoReports(t *testing.T) {
	r, _, _ := closeBlockTestRouter(t, MCPCloseBlockOptions{})
	rr := doJSON(t, r, http.MethodGet, "/api/mcp/v1/block/close-context?block_end=2026-05-07", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
	}
	var resp mcpCloseContextResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.BootstrapRequired {
		t.Error("BootstrapRequired = false, want true with no prior report")
	}
	if resp.AthleteProfileMarkdown == "" {
		t.Error("AthleteProfileMarkdown empty — context should include the profile")
	}
	if resp.SuggestedPlanWindow.From != "2026-05-08" {
		t.Errorf("SuggestedPlanWindow.From = %q, want 2026-05-08", resp.SuggestedPlanWindow.From)
	}
}

func TestCloseContext_InfersFromLatestReport(t *testing.T) {
	r, store, _ := closeBlockTestRouter(t, MCPCloseBlockOptions{})
	seedReport(t, store,
		time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC))

	rr := doJSON(t, r, http.MethodGet, "/api/mcp/v1/block/close-context?block_end=2026-05-17", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
	}
	var resp mcpCloseContextResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp.BootstrapRequired {
		t.Error("BootstrapRequired = true, want false when a prior report exists")
	}
	if resp.Window.From != "2026-05-11" {
		t.Errorf("Window.From = %q, want 2026-05-11 (day after last report)", resp.Window.From)
	}
	if len(resp.RecentReportNarratives) == 0 {
		t.Error("RecentReportNarratives empty — should carry the seeded report for continuity")
	}
}

// ── report write ────────────────────────────────────────────────────────────────

func TestPutReport_DisabledByDefault(t *testing.T) {
	r, _, _ := closeBlockTestRouter(t, MCPCloseBlockOptions{}) // Enabled=false
	rr := doJSON(t, r, http.MethodPut, "/api/mcp/v1/block/report", []byte(`{"block_end":"2026-05-07"}`))
	if rr.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rr.Code)
	}
}

func TestPutReport_PersistsWithBootstrap(t *testing.T) {
	r, store, _ := closeBlockTestRouter(t, MCPCloseBlockOptions{Enabled: true})
	body, _ := json.Marshal(mcpPutReportRequest{
		BlockEnd:          "2026-05-07",
		InitialBlockStart: "2026-05-01",
		Summary:           "Solid aerobic block, two quality sessions completed.",
		Narrative:         strings.Repeat("Good consistency across the week. ", 12),
		ChangeRationale:   "Closing the first block via MCP",
	})
	rr := doJSON(t, r, http.MethodPut, "/api/mcp/v1/block/report", body)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
	}
	var resp mcpAgentWriteResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp.Type != string(storage.ReportTypeWeeklyReport) || resp.WeekStart != "2026-05-01" || resp.WeekEnd != "2026-05-07" {
		t.Errorf("unexpected response window: %+v", resp)
	}
	if _, err := storage.GetReport(store.DB(), storage.ReportTypeWeeklyReport,
		time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Errorf("report not persisted: %v", err)
	}
}

func TestPutReport_ValidationError(t *testing.T) {
	r, _, _ := closeBlockTestRouter(t, MCPCloseBlockOptions{Enabled: true})
	body, _ := json.Marshal(mcpPutReportRequest{
		BlockEnd:          "2026-05-07",
		InitialBlockStart: "2026-05-01",
		Summary:           "ok",
		Narrative:         "too short",
		ChangeRationale:   "x",
	})
	rr := doJSON(t, r, http.MethodPut, "/api/mcp/v1/block/report", body)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "narrative is too short") {
		t.Errorf("missing validation reason: %s", rr.Body.String())
	}
}

func TestPutReport_SummaryTooManyLines(t *testing.T) {
	r, _, _ := closeBlockTestRouter(t, MCPCloseBlockOptions{Enabled: true})
	body, _ := json.Marshal(mcpPutReportRequest{
		BlockEnd:          "2026-05-07",
		InitialBlockStart: "2026-05-01",
		Summary:           "line1\nline2\nline3\nline4\nline5\nline6", // 6 lines, over the cap
		Narrative:         strings.Repeat("Good consistency across the week. ", 12),
		ChangeRationale:   "Closing block",
	})
	rr := doJSON(t, r, http.MethodPut, "/api/mcp/v1/block/report", body)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "at most 5 lines") {
		t.Errorf("missing line-cap reason: %s", rr.Body.String())
	}
}

// TestPutPlan_OverwriteGate exercises the explicit-overwrite gate on the plan
// path — the realistic collision case, since the agent supplies week_start
// directly (unlike the report window, which is inferred and dodges collisions).
func TestPutPlan_OverwriteGate(t *testing.T) {
	r, _, _ := closeBlockTestRouter(t, MCPCloseBlockOptions{Enabled: true})
	start := time.Date(2026, 5, 18, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	base := mcpPutPlanContentRequest{
		WeekStart:       start.Format("2006-01-02"),
		WeekEnd:         end.Format("2006-01-02"),
		Summary:         "Build week.",
		Narrative:       dayAnchoredNarrative(start, end),
		ChangeRationale: "Next block",
	}

	// First create → 200.
	first, _ := json.Marshal(base)
	if rr := doJSON(t, r, http.MethodPut, "/api/mcp/v1/block/plan", first); rr.Code != http.StatusOK {
		t.Fatalf("first create status = %d, body=%s", rr.Code, rr.Body.String())
	}

	// Second create, same window, no overwrite → 409.
	again, _ := json.Marshal(base)
	rr := doJSON(t, r, http.MethodPut, "/api/mcp/v1/block/plan", again)
	if rr.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 without overwrite, body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "overwrite=true") {
		t.Errorf("409 body should mention overwrite=true: %s", rr.Body.String())
	}

	// With overwrite → 200.
	base.Overwrite = true
	third, _ := json.Marshal(base)
	if rr := doJSON(t, r, http.MethodPut, "/api/mcp/v1/block/plan", third); rr.Code != http.StatusOK {
		t.Fatalf("overwrite status = %d, want 200, body=%s", rr.Code, rr.Body.String())
	}
}

func TestPutReport_BootstrapMissingStart(t *testing.T) {
	r, _, _ := closeBlockTestRouter(t, MCPCloseBlockOptions{Enabled: true})
	body, _ := json.Marshal(mcpPutReportRequest{
		BlockEnd:        "2026-05-07",
		Summary:         "Solid block.",
		Narrative:       strings.Repeat("Good consistency across the week. ", 12),
		ChangeRationale: "Closing block",
	})
	rr := doJSON(t, r, http.MethodPut, "/api/mcp/v1/block/report", body)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (no prior report, no initial start), body=%s", rr.Code, rr.Body.String())
	}
}

// ── plan write ───────────────────────────────────────────────────────────────────

func TestPutPlan_Persists(t *testing.T) {
	r, store, _ := closeBlockTestRouter(t, MCPCloseBlockOptions{Enabled: true})
	start := time.Date(2026, 5, 8, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	body, _ := json.Marshal(mcpPutPlanContentRequest{
		WeekStart:       start.Format("2006-01-02"),
		WeekEnd:         end.Format("2006-01-02"),
		Summary:         "Build week: two threshold sessions plus a long endurance ride.",
		Narrative:       dayAnchoredNarrative(start, end),
		ChangeRationale: "Next block after closing the prior one",
	})
	rr := doJSON(t, r, http.MethodPut, "/api/mcp/v1/block/plan", body)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
	}
	if _, err := storage.GetReport(store.DB(), storage.ReportTypeWeeklyPlan, start); err != nil {
		t.Errorf("plan not persisted: %v", err)
	}
}

func TestPutPlan_MissingDateAnchors(t *testing.T) {
	r, _, _ := closeBlockTestRouter(t, MCPCloseBlockOptions{Enabled: true})
	start := time.Date(2026, 5, 8, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	body, _ := json.Marshal(mcpPutPlanContentRequest{
		WeekStart:       start.Format("2006-01-02"),
		WeekEnd:         end.Format("2006-01-02"),
		Summary:         "Build week",
		Narrative:       strings.Repeat("No date anchors here at all, just filler text. ", 8),
		ChangeRationale: "Next block",
	})
	rr := doJSON(t, r, http.MethodPut, "/api/mcp/v1/block/plan", body)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "missing date anchors") {
		t.Errorf("missing validation reason: %s", rr.Body.String())
	}
}

// ── profile write ────────────────────────────────────────────────────────────────

func TestPutProfile_DisabledByDefault(t *testing.T) {
	r, _, _ := closeBlockTestRouter(t, MCPCloseBlockOptions{})
	rr := doJSON(t, r, http.MethodPut, "/api/mcp/v1/block/profile", []byte(`{"markdown":"x","change_rationale":"y"}`))
	if rr.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rr.Code)
	}
}

func TestPutProfile_PersistsAndBacksUp(t *testing.T) {
	r, _, profilePath := closeBlockTestRouter(t, MCPCloseBlockOptions{Enabled: true})
	orig, _ := os.ReadFile(profilePath)
	newBody := string(orig) + "\n\n<!-- agent-authored edit -->\n"

	body, _ := json.Marshal(mcpPutProfileRequest{Markdown: newBody, ChangeRationale: "Refresh recent weeks"})
	rr := doJSON(t, r, http.MethodPut, "/api/mcp/v1/block/profile", body)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
	}
	var resp mcpProfileWriteResponseDTO
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if resp.BackupPath == "" {
		t.Error("backup_path empty — a backup should have been written")
	}
	if _, err := os.Stat(resp.BackupPath); err != nil {
		t.Errorf("backup file not found at %s: %v", resp.BackupPath, err)
	}
	written, _ := os.ReadFile(profilePath)
	if !strings.Contains(string(written), "agent-authored edit") {
		t.Error("profile not updated with new content")
	}
}

func TestPutProfile_RejectsMissingSection(t *testing.T) {
	r, _, _ := closeBlockTestRouter(t, MCPCloseBlockOptions{Enabled: true})
	// Long enough to clear the length floor but missing every protected section.
	body, _ := json.Marshal(mcpPutProfileRequest{
		Markdown:        strings.Repeat("This profile body has no protected section headings at all. ", 20),
		ChangeRationale: "broken edit",
	})
	rr := doJSON(t, r, http.MethodPut, "/api/mcp/v1/block/profile", body)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "missing") {
		t.Errorf("expected a missing-section reason: %s", rr.Body.String())
	}
}
