package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"cycling-coach/internal/reporting"
	"cycling-coach/internal/storage"
)

// plansTestRouter wires the MCP routes against a fresh in-memory DB so each
// test starts clean. The plan-edit flow doesn't need real fixture data —
// every test seeds exactly what it asserts against.
func plansTestRouter(t *testing.T, opts MCPPlanWriteOptions) (http.Handler, *storage.DB) {
	t.Helper()
	store, err := storage.Open(":memory:")
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	r := chi.NewRouter()
	mountMCPRoutes(r, store.DB(), mcpTestProfilePath, "", reporting.NewPromptLoader(""), MCPWriteOptions{}, opts, MCPCloseBlockOptions{})
	return r, store
}

func seedPlanForHandler(t *testing.T, store *storage.DB, start time.Time, summary string) int64 {
	t.Helper()
	end := start.AddDate(0, 0, 6)
	var narrative strings.Builder
	narrative.WriteString("# Plan\n\n")
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		narrative.WriteString("## " + d.Format("2006-01-02") + "\n\nSeed content for this day, long enough to clear validators.\n\n")
	}
	html := "<html>plan</html>"
	sumPtr := summary
	narPtr := narrative.String()
	id, err := storage.UpsertReport(store.DB(), &storage.Report{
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
		t.Fatalf("seedPlanForHandler: %v", err)
	}
	return id
}

func validPutBody(start time.Time) []byte {
	end := start.AddDate(0, 0, 6)
	var narrative strings.Builder
	narrative.WriteString("# Updated\n\n")
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		narrative.WriteString("## " + d.Format("2006-01-02") + " — refreshed\n\nFresh body for this day, padded to clear the 300-char narrative minimum easily.\n\n")
	}
	payload, _ := json.Marshal(mcpPutPlanRequest{
		Summary:         "Refreshed plan summary",
		Narrative:       narrative.String(),
		ChangeRationale: "Travel adjustment after Tuesday's chat",
		SourceNote:      "chat refresh",
	})
	return payload
}

func TestGetCurrentPlan_NotFoundWhenNoneOpen(t *testing.T) {
	r, _ := plansTestRouter(t, MCPPlanWriteOptions{})
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/mcp/v1/plans/current", nil))
	if rr.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rr.Code)
	}
}

func TestGetCurrentPlan_ReturnsGroundingBundle(t *testing.T) {
	r, store := plansTestRouter(t, MCPPlanWriteOptions{})
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	planID := seedPlanForHandler(t, store, start, "Seed plan summary")

	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/mcp/v1/plans/current", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
	}

	var resp mcpPlanCurrentResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.CurrentPlan.ID != planID {
		t.Errorf("CurrentPlan.ID = %d, want %d", resp.CurrentPlan.ID, planID)
	}
	if resp.CurrentPlan.WeekStart != "2026-05-04" {
		t.Errorf("week_start = %q", resp.CurrentPlan.WeekStart)
	}
	if resp.AthleteProfileMD == "" {
		t.Error("AthleteProfileMD empty — grounding bundle should include the profile")
	}
	if resp.PlanInstructions == "" {
		t.Error("PlanInstructions empty — grounding bundle should include the canonical BuildPrompt body")
	}
}

func TestPutCurrentPlan_DisabledByDefault(t *testing.T) {
	r, store := plansTestRouter(t, MCPPlanWriteOptions{}) // Enabled=false
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	seedPlanForHandler(t, store, start, "x")

	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPut,
		"/api/mcp/v1/plans/current", bytes.NewReader(validPutBody(start))))
	if rr.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rr.Code)
	}
}

func TestPutCurrentPlan_AppliesAndIncrementsVersion(t *testing.T) {
	r, store := plansTestRouter(t, MCPPlanWriteOptions{Enabled: true})
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	planID := seedPlanForHandler(t, store, start, "Original")

	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPut,
		"/api/mcp/v1/plans/current", bytes.NewReader(validPutBody(start))))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
	}

	var resp mcpPlanWriteResponseDTO
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.PlanID != planID {
		t.Errorf("PlanID = %d, want %d", resp.PlanID, planID)
	}
	if resp.NewVersion != 2 {
		t.Errorf("NewVersion = %d, want 2", resp.NewVersion)
	}
	if resp.Source != string(storage.PlanRevisionSourceMCPUpdateContent) {
		t.Errorf("Source = %q", resp.Source)
	}

	// Live row reflects the edit, system_prompt preserved.
	got, _ := storage.GetReportByID(store.DB(), planID)
	if got.SummaryText == nil || *got.SummaryText != "Refreshed plan summary" {
		t.Errorf("summary = %v, want Refreshed plan summary", got.SummaryText)
	}
	if !strings.Contains(got.UserPrompt, "mcp:update_current_plan") {
		t.Errorf("user_prompt missing MCP marker: %q", got.UserPrompt)
	}
	if got.SystemPrompt != "<athlete profile snapshot>" {
		t.Errorf("system_prompt = %q (should be preserved)", got.SystemPrompt)
	}
}

func TestPutCurrentPlan_ValidationFailureSurfacesReasons(t *testing.T) {
	r, store := plansTestRouter(t, MCPPlanWriteOptions{Enabled: true})
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	seedPlanForHandler(t, store, start, "x")

	// Empty narrative + missing rationale → multiple reasons in one response.
	payload, _ := json.Marshal(mcpPutPlanRequest{
		Summary:         "x",
		Narrative:       "short",
		ChangeRationale: "",
	})
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPut,
		"/api/mcp/v1/plans/current", bytes.NewReader(payload)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rr.Code)
	}
	body := rr.Body.String()
	if !strings.Contains(body, "change_rationale") {
		t.Errorf("missing change_rationale reason in: %s", body)
	}
	if !strings.Contains(body, "too short") {
		t.Errorf("missing too-short reason in: %s", body)
	}
}

func TestPutCurrentPlan_NoOpenPlanIs404(t *testing.T) {
	r, _ := plansTestRouter(t, MCPPlanWriteOptions{Enabled: true})
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPut,
		"/api/mcp/v1/plans/current", bytes.NewReader(validPutBody(start))))
	if rr.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rr.Code)
	}
}

func TestPatchCurrentPlanEnd_ExtendApplied(t *testing.T) {
	r, store := plansTestRouter(t, MCPPlanWriteOptions{Enabled: true})
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	planID := seedPlanForHandler(t, store, start, "x")
	newEnd := start.AddDate(0, 0, 9)

	payload, _ := json.Marshal(mcpPatchPlanEndRequest{NewWeekEnd: newEnd.Format("2006-01-02"), SourceNote: "+2d recovery"})
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPatch,
		"/api/mcp/v1/plans/current/end", bytes.NewReader(payload)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rr.Code, rr.Body.String())
	}
	got, _ := storage.GetReportByID(store.DB(), planID)
	if got.WeekEnd.Format("2006-01-02") != newEnd.Format("2006-01-02") {
		t.Errorf("week_end = %v, want %v", got.WeekEnd, newEnd)
	}
}

func TestPatchCurrentPlanEnd_ShrinkRejected(t *testing.T) {
	r, store := plansTestRouter(t, MCPPlanWriteOptions{Enabled: true})
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	seedPlanForHandler(t, store, start, "x")

	earlier := start.AddDate(0, 0, 3).Format("2006-01-02")
	payload, _ := json.Marshal(mcpPatchPlanEndRequest{NewWeekEnd: earlier})
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPatch,
		"/api/mcp/v1/plans/current/end", bytes.NewReader(payload)))
	if rr.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "extend-only") {
		t.Errorf("body missing extend-only reason: %s", rr.Body.String())
	}
}

func TestPatchCurrentPlanEnd_DisabledByDefault(t *testing.T) {
	r, store := plansTestRouter(t, MCPPlanWriteOptions{})
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	seedPlanForHandler(t, store, start, "x")
	newEnd := start.AddDate(0, 0, 9).Format("2006-01-02")
	payload, _ := json.Marshal(mcpPatchPlanEndRequest{NewWeekEnd: newEnd})

	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPatch,
		"/api/mcp/v1/plans/current/end", bytes.NewReader(payload)))
	if rr.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rr.Code)
	}
}
