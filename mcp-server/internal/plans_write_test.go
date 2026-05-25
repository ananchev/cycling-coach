package internal

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// validPlanNarrative returns a markdown body that hits every ISO date in
// [start, start+6d] so the date-anchor validator passes by default. Tests
// that want to fail validation start from validPlanNarrative + a single
// targeted mutation.
func validPlanNarrative(start time.Time) string {
	var b strings.Builder
	b.WriteString("# Updated plan\n\n")
	end := start.AddDate(0, 0, 6)
	for d := start; !d.After(end); d = d.AddDate(0, 0, 1) {
		b.WriteString("## " + d.Format("2006-01-02") + " — refreshed\n\nSession description padded out to clear the 300-char narrative minimum easily.\n\n")
	}
	return b.String()
}

// planAppMock mounts a stub for the /plans/current endpoints plus a passthrough
// for any other /api/* paths the tools may hit. Tracks calls so tests can
// assert what the MCP tool sent the app.
type planAppMock struct {
	currentBundle map[string]any
	putBody       []byte
	patchBody     []byte
	putCalls      int
	patchCalls    int
	putStatus     int
	putRespBody   string
}

func newPlanAppMock(t *testing.T, start, end time.Time) (*AppClient, *planAppMock) {
	t.Helper()
	m := &planAppMock{
		currentBundle: map[string]any{
			"current_plan": map[string]any{
				"id":         float64(42),
				"week_start": start.Format("2006-01-02"),
				"week_end":   end.Format("2006-01-02"),
				"summary":    "current summary",
				"narrative":  "## current narrative",
			},
			"last_report_narrative":     "previous week report",
			"rides_so_far":              []any{},
			"athlete_profile_markdown":  "FTP: 250W",
			"plan_instructions":         "Generate a plan…",
		},
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/mcp/v1/plans/current":
			_ = json.NewEncoder(w).Encode(m.currentBundle)
		case r.Method == http.MethodPut && r.URL.Path == "/api/mcp/v1/plans/current":
			m.putCalls++
			body, _ := io.ReadAll(r.Body)
			m.putBody = body
			if m.putStatus != 0 {
				w.WriteHeader(m.putStatus)
				if m.putRespBody != "" {
					_, _ = w.Write([]byte(m.putRespBody))
				} else {
					_, _ = fmt.Fprintf(w, `{"error":"forced status %d"}`, m.putStatus)
				}
				return
			}
			_, _ = fmt.Fprint(w, `{"plan_id":42,"new_version":2,"week_end":"2026-05-10","applied_at":"2026-05-25T10:00:00Z","source":"mcp_update_content"}`)
		case r.Method == http.MethodPatch && r.URL.Path == "/api/mcp/v1/plans/current/end":
			m.patchCalls++
			body, _ := io.ReadAll(r.Body)
			m.patchBody = body
			_, _ = fmt.Fprint(w, `{"plan_id":42,"new_version":2,"week_end":"2026-05-13","applied_at":"2026-05-25T10:00:00Z","source":"mcp_extend_end"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(srv.Close)
	return newAppClientWithHTTPClient(srv.URL, srv.Client()), m
}

func TestGetPlanEditContext_ProxiesGet(t *testing.T) {
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	cl, _ := newPlanAppMock(t, start, end)

	res, _, err := toolGetPlanEditContext(t.Context(), cl, getPlanEditContextInput{})
	if err != nil {
		t.Fatalf("Go error: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool error: %s", resultText(t, res))
	}
	if !strings.Contains(resultText(t, res), "FTP: 250W") {
		t.Errorf("body did not include profile excerpt: %s", resultText(t, res))
	}
}

func TestPreviewPlanUpdate_ValidationOKMintsToken(t *testing.T) {
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	cl, _ := newPlanAppMock(t, start, end)
	store := newPromptTokenStore(5 * time.Minute)

	res, _, err := toolPreviewPlanUpdate(t.Context(), cl, store, previewPlanUpdateInput{
		NewSummary:   "Refreshed summary",
		NewNarrative: validPlanNarrative(start),
	})
	if err != nil {
		t.Fatalf("Go error: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool error: %s", resultText(t, res))
	}
	var out previewPlanUpdateResult
	_ = json.Unmarshal([]byte(resultText(t, res)), &out)
	if !out.ValidationOK {
		t.Errorf("ValidationOK = false, reasons = %v", out.ValidationErrors)
	}
	if !strings.HasPrefix(out.ConfirmToken, "PLT_") {
		t.Errorf("ConfirmToken = %q, want PLT_ prefix", out.ConfirmToken)
	}
	if out.GroundingContext == nil {
		t.Error("grounding_context missing from preview response")
	}
}

func TestPreviewPlanUpdate_ValidationFailureSuppressesToken(t *testing.T) {
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	cl, _ := newPlanAppMock(t, start, end)
	store := newPromptTokenStore(5 * time.Minute)

	res, _, err := toolPreviewPlanUpdate(t.Context(), cl, store, previewPlanUpdateInput{
		NewSummary:   "x",
		NewNarrative: "short",
	})
	if err != nil {
		t.Fatalf("Go error: %v", err)
	}
	if res.IsError {
		t.Fatalf("preview itself must not be an error: %s", resultText(t, res))
	}
	var out previewPlanUpdateResult
	_ = json.Unmarshal([]byte(resultText(t, res)), &out)
	if out.ValidationOK {
		t.Error("ValidationOK = true on broken body")
	}
	if out.ConfirmToken != "" {
		t.Errorf("ConfirmToken = %q, want empty when validation fails", out.ConfirmToken)
	}
	joined := strings.Join(out.ValidationErrors, " | ")
	for _, want := range []string{"too short", "missing date anchors"} {
		if !strings.Contains(joined, want) {
			t.Errorf("validation errors missing %q in: %s", want, joined)
		}
	}
}

func TestUpdateCurrentPlan_TokenBoundToBody(t *testing.T) {
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	cl, m := newPlanAppMock(t, start, end)
	store := newPromptTokenStore(5 * time.Minute)

	canonical := canonicalPlanBody("Refreshed summary", validPlanNarrative(start), nil)
	tk, _ := store.mint(previewTokenKindPlan, "current", canonical)

	// Tampered narrative must be rejected before any HTTP call.
	res, _, _ := toolUpdateCurrentPlan(t.Context(), cl, store, updatePlanInput{
		NewSummary:      "Refreshed summary",
		NewNarrative:    validPlanNarrative(start) + "\n<!-- tampered -->",
		ChangeRationale: "Travel adjustment",
		ConfirmToken:    tk.Token,
	})
	if !res.IsError {
		t.Errorf("expected tool error for body mismatch, got: %s", resultText(t, res))
	}
	if m.putCalls != 0 {
		t.Errorf("PUT called despite token mismatch (%d times)", m.putCalls)
	}
}

func TestUpdateCurrentPlan_CrossFlowTokenRejected(t *testing.T) {
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	cl, _ := newPlanAppMock(t, start, end)
	store := newPromptTokenStore(5 * time.Minute)

	// Mint a PROMPT token, try to use it on the PLAN flow.
	canonical := canonicalPlanBody("Refreshed", validPlanNarrative(start), nil)
	tk, _ := store.mint(previewTokenKindPrompt, "current", canonical)

	res, _, _ := toolUpdateCurrentPlan(t.Context(), cl, store, updatePlanInput{
		NewSummary:      "Refreshed",
		NewNarrative:    validPlanNarrative(start),
		ChangeRationale: "Travel",
		ConfirmToken:    tk.Token,
	})
	if !res.IsError {
		t.Fatal("expected cross-flow replay to be rejected")
	}
	if !strings.Contains(resultText(t, res), "cross-flow replay") {
		t.Errorf("error message missing cross-flow note: %s", resultText(t, res))
	}
}

func TestUpdateCurrentPlan_SuccessProxiesToApp(t *testing.T) {
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	cl, m := newPlanAppMock(t, start, end)
	store := newPromptTokenStore(5 * time.Minute)

	canonical := canonicalPlanBody("Refreshed summary", validPlanNarrative(start), nil)
	tk, _ := store.mint(previewTokenKindPlan, "current", canonical)

	res, _, err := toolUpdateCurrentPlan(t.Context(), cl, store, updatePlanInput{
		NewSummary:      "Refreshed summary",
		NewNarrative:    validPlanNarrative(start),
		ChangeRationale: "Travel adjustment after Tuesday's chat",
		ConfirmToken:    tk.Token,
		SourceNote:      "chat refresh",
	})
	if err != nil {
		t.Fatalf("Go error: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool error: %s", resultText(t, res))
	}
	if m.putCalls != 1 {
		t.Errorf("PUT calls = %d, want 1", m.putCalls)
	}
	var sent map[string]any
	_ = json.Unmarshal(m.putBody, &sent)
	if sent["change_rationale"] != "Travel adjustment after Tuesday's chat" {
		t.Errorf("change_rationale not forwarded: %v", sent["change_rationale"])
	}
	userPrompt, _ := sent["user_prompt"].(string)
	if !strings.Contains(userPrompt, "[mcp:update_current_plan") {
		t.Errorf("user_prompt missing MCP marker: %q", userPrompt)
	}
	if !strings.Contains(userPrompt, "grounding_sha256") {
		t.Errorf("user_prompt missing grounding_sha256: %q", userPrompt)
	}
}

func TestUpdateCurrentPlan_RationaleRequired(t *testing.T) {
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	cl, m := newPlanAppMock(t, start, end)
	store := newPromptTokenStore(5 * time.Minute)

	canonical := canonicalPlanBody("Refreshed", validPlanNarrative(start), nil)
	tk, _ := store.mint(previewTokenKindPlan, "current", canonical)

	res, _, _ := toolUpdateCurrentPlan(t.Context(), cl, store, updatePlanInput{
		NewSummary:      "Refreshed",
		NewNarrative:    validPlanNarrative(start),
		ChangeRationale: "    ", // whitespace-only
		ConfirmToken:    tk.Token,
	})
	if !res.IsError {
		t.Fatal("expected tool error for missing rationale")
	}
	if m.putCalls != 0 {
		t.Errorf("PUT should not fire when rationale is empty (called %d times)", m.putCalls)
	}
}

func TestExtendCurrentPlanEnd_ProxiesPatch(t *testing.T) {
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	cl, m := newPlanAppMock(t, start, end)

	res, _, err := toolExtendCurrentPlanEnd(t.Context(), cl, extendPlanEndInput{
		NewWeekEnd: "2026-05-13",
		SourceNote: "+2 days recovery",
	})
	if err != nil {
		t.Fatalf("Go error: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool error: %s", resultText(t, res))
	}
	if m.patchCalls != 1 {
		t.Errorf("PATCH calls = %d, want 1", m.patchCalls)
	}
	var sent map[string]string
	_ = json.Unmarshal(m.patchBody, &sent)
	if sent["new_week_end"] != "2026-05-13" {
		t.Errorf("new_week_end forwarded as %q, want 2026-05-13", sent["new_week_end"])
	}
}

func TestExtendCurrentPlanEnd_BadDateRejected(t *testing.T) {
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	cl, m := newPlanAppMock(t, start, end)

	res, _, _ := toolExtendCurrentPlanEnd(t.Context(), cl, extendPlanEndInput{NewWeekEnd: "not-a-date"})
	if !res.IsError {
		t.Fatal("expected tool error for bad date")
	}
	if m.patchCalls != 0 {
		t.Errorf("PATCH should not be called for invalid date (called %d times)", m.patchCalls)
	}
}

func TestUpdateCurrentPlan_AppErrorSurfaces(t *testing.T) {
	start := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	cl, m := newPlanAppMock(t, start, end)
	m.putStatus = http.StatusForbidden
	m.putRespBody = `{"error":"plan writes are disabled (set MCP_PLAN_WRITES_ENABLED=true)"}`
	store := newPromptTokenStore(5 * time.Minute)

	canonical := canonicalPlanBody("Refreshed", validPlanNarrative(start), nil)
	tk, _ := store.mint(previewTokenKindPlan, "current", canonical)

	res, _, _ := toolUpdateCurrentPlan(t.Context(), cl, store, updatePlanInput{
		NewSummary:      "Refreshed",
		NewNarrative:    validPlanNarrative(start),
		ChangeRationale: "Travel",
		ConfirmToken:    tk.Token,
	})
	if !res.IsError {
		t.Fatal("expected tool error when app returns 403")
	}
	if !strings.Contains(resultText(t, res), "disabled") {
		t.Errorf("app's reason not surfaced, got: %s", resultText(t, res))
	}
}
