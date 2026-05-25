package internal

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const validReportBody = "Generate a training report for the period from {{period_from}} to {{period_to}}.\n\n" +
	"## Exact calendar for this period\n\n" +
	"{{period_calendar}}\n\n" +
	"{{rides_block}}{{body_metrics_block}}{{notes_block}}{{prior_plan_block}}{{output_format_block}}\n"

// promptAppMock spins up an HTTPS mock that answers the three app-side
// endpoints the prompt-write flow hits: GET /api/prompts (used by preview),
// PUT /api/mcp/v1/prompts/{filename} (used by update), DELETE same path
// (used by reset).
type promptAppMock struct {
	currentBody string
	putBody     []byte
	putPath     string
	delPath     string
	putCalls    int
	delCalls    int
	putStatus   int    // override status code for PUT (0 = 200)
	putRespBody string // override body for PUT (empty = synthesize)
}

func newPromptAppMock(t *testing.T, current string) (*AppClient, *promptAppMock) {
	t.Helper()
	m := &promptAppMock{currentBody: current}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/prompts":
			resp := map[string]any{
				"dir": "/tmp/prompts",
				"items": []map[string]any{
					{
						"filename": "report_user.md",
						"source":   "default",
						"body":     m.currentBody,
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/mcp/v1/prompts/"):
			m.putCalls++
			m.putPath = r.URL.Path
			body := make([]byte, r.ContentLength)
			_, _ = r.Body.Read(body)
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
			_, _ = fmt.Fprint(w, `{"filename":"report_user.md","action":"update","path":"/data/prompts/report_user.md"}`)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/mcp/v1/prompts/"):
			m.delCalls++
			m.delPath = r.URL.Path
			_, _ = fmt.Fprint(w, `{"filename":"report_user.md","action":"reset"}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(srv.Close)
	return newAppClientWithHTTPClient(srv.URL, srv.Client()), m
}

func TestPreviewPromptChange_ValidationOKMintsToken(t *testing.T) {
	cl, _ := newPromptAppMock(t, "current body")
	store := newPromptTokenStore(5 * time.Minute)
	res, _, err := toolPreviewPromptChange(t.Context(), cl, store,
		previewPromptInput{Filename: "report_user.md", NewBody: validReportBody})
	if err != nil {
		t.Fatalf("Go error: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool error: %s", resultText(t, res))
	}
	var out previewPromptResult
	if err := json.Unmarshal([]byte(resultText(t, res)), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.ValidationOK {
		t.Errorf("ValidationOK = false, reasons = %v", out.ValidationErrors)
	}
	if out.ConfirmToken == "" {
		t.Error("ConfirmToken empty for a valid body")
	}
	if !strings.HasPrefix(out.ConfirmToken, "PCT_") {
		t.Errorf("ConfirmToken = %q, want PCT_ prefix", out.ConfirmToken)
	}
	if out.CurrentBody != "current body" {
		t.Errorf("CurrentBody = %q, want the app-supplied value", out.CurrentBody)
	}
}

func TestPreviewPromptChange_ValidationFailureSuppressesToken(t *testing.T) {
	cl, _ := newPromptAppMock(t, "current body")
	store := newPromptTokenStore(5 * time.Minute)
	res, _, err := toolPreviewPromptChange(t.Context(), cl, store,
		previewPromptInput{Filename: "report_user.md", NewBody: "too short {{garbage}}"})
	if err != nil {
		t.Fatalf("Go error: %v", err)
	}
	if res.IsError {
		t.Fatalf("preview itself must not be an error: %s", resultText(t, res))
	}
	var out previewPromptResult
	_ = json.Unmarshal([]byte(resultText(t, res)), &out)
	if out.ValidationOK {
		t.Error("ValidationOK = true on broken body")
	}
	if out.ConfirmToken != "" {
		t.Errorf("ConfirmToken = %q, want empty when validation fails", out.ConfirmToken)
	}
	// Operator-visible reasons should mention each failure mode.
	joined := strings.Join(out.ValidationErrors, " | ")
	for _, want := range []string{"too short", "missing required variables", "unknown variables", "missing required marker"} {
		if !strings.Contains(joined, want) {
			t.Errorf("validation errors missing %q in: %s", want, joined)
		}
	}
}

func TestUpdatePrompt_TokenBoundToBodyHash(t *testing.T) {
	cl, m := newPromptAppMock(t, "current")
	store := newPromptTokenStore(5 * time.Minute)
	tk, err := store.mint(previewTokenKindPrompt, "report_user.md", validReportBody)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}

	// Tamper: same token but different body — must be rejected before any
	// HTTP call to the app.
	res, _, _ := toolUpdatePrompt(t.Context(), cl, store, updatePromptInput{
		Filename: "report_user.md", NewBody: validReportBody + "\n<!-- tampered -->",
		ConfirmToken: tk.Token,
	})
	if !res.IsError {
		t.Errorf("expected tool error for body-hash mismatch, got: %s", resultText(t, res))
	}
	if m.putCalls != 0 {
		t.Errorf("PUT must not be called when token validation fails, got %d calls", m.putCalls)
	}

	// And the token has been consumed even though the body mismatched, so a
	// retry with the same token can't fire either.
	res, _, _ = toolUpdatePrompt(t.Context(), cl, store, updatePromptInput{
		Filename: "report_user.md", NewBody: validReportBody, ConfirmToken: tk.Token,
	})
	if !res.IsError || !strings.Contains(resultText(t, res), "unknown") {
		t.Errorf("expected token-already-consumed error, got: %s", resultText(t, res))
	}
}

func TestUpdatePrompt_SuccessfulFlowProxiesToApp(t *testing.T) {
	cl, m := newPromptAppMock(t, "current")
	store := newPromptTokenStore(5 * time.Minute)
	tk, _ := store.mint(previewTokenKindPrompt, "report_user.md", validReportBody)

	res, _, err := toolUpdatePrompt(t.Context(), cl, store, updatePromptInput{
		Filename: "report_user.md", NewBody: validReportBody, ConfirmToken: tk.Token,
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
	if m.putPath != "/api/mcp/v1/prompts/report_user.md" {
		t.Errorf("PUT path = %q", m.putPath)
	}
	// Body was wrapped as {"body": "..."}
	var sent map[string]string
	if err := json.Unmarshal(m.putBody, &sent); err != nil {
		t.Fatalf("decode PUT body: %v", err)
	}
	if sent["body"] != validReportBody {
		t.Errorf("PUT body field mismatched the proposed body")
	}
}

func TestUpdatePrompt_TokenExpiry(t *testing.T) {
	cl, _ := newPromptAppMock(t, "current")
	// 1ms TTL → token is essentially DOA by the time we call take.
	store := newPromptTokenStore(1 * time.Millisecond)
	tk, _ := store.mint(previewTokenKindPrompt, "report_user.md", validReportBody)
	time.Sleep(5 * time.Millisecond)

	res, _, _ := toolUpdatePrompt(t.Context(), cl, store, updatePromptInput{
		Filename: "report_user.md", NewBody: validReportBody, ConfirmToken: tk.Token,
	})
	if !res.IsError || !strings.Contains(resultText(t, res), "expired") {
		t.Errorf("expected expired-token error, got: %s", resultText(t, res))
	}
}

func TestResetPrompt_ProxiesDelete(t *testing.T) {
	cl, m := newPromptAppMock(t, "current")
	res, _, err := toolResetPrompt(t.Context(), cl, resetPromptInput{Filename: "report_user.md"})
	if err != nil {
		t.Fatalf("Go error: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool error: %s", resultText(t, res))
	}
	if m.delCalls != 1 {
		t.Errorf("DELETE calls = %d, want 1", m.delCalls)
	}
	if m.delPath != "/api/mcp/v1/prompts/report_user.md" {
		t.Errorf("DELETE path = %q", m.delPath)
	}
}

func TestUpdatePrompt_AppErrorSurfacesMessage(t *testing.T) {
	cl, m := newPromptAppMock(t, "current")
	m.putStatus = http.StatusForbidden
	m.putRespBody = `{"error":"filename not in writable allowlist (MCP_WRITABLE_PROMPTS): report_user.md"}`

	store := newPromptTokenStore(5 * time.Minute)
	tk, _ := store.mint(previewTokenKindPrompt, "report_user.md", validReportBody)
	res, _, _ := toolUpdatePrompt(t.Context(), cl, store, updatePromptInput{
		Filename: "report_user.md", NewBody: validReportBody, ConfirmToken: tk.Token,
	})
	if !res.IsError {
		t.Fatal("expected tool error when app returns 403")
	}
	if !strings.Contains(resultText(t, res), "allowlist") {
		t.Errorf("app's reason not surfaced, got: %s", resultText(t, res))
	}
}
