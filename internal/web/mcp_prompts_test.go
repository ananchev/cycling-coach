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

	"github.com/go-chi/chi/v5"

	"cycling-coach/internal/reporting"
)

// promptsTestRouter spins up the MCP routes against a temp prompts dir so each
// test gets a clean override directory and an isolated PromptLoader.
func promptsTestRouter(t *testing.T, writeOpts MCPWriteOptions) (http.Handler, *reporting.PromptLoader, string) {
	t.Helper()
	dir := t.TempDir()
	loader := reporting.NewPromptLoader(dir)
	store := openMCPTestDB(t)
	r := chi.NewRouter()
	mountMCPRoutes(r, store.DB(), mcpTestProfilePath, "", loader, writeOpts, MCPPlanWriteOptions{}, MCPCloseBlockOptions{})
	return r, loader, dir
}

// minimalValidReportBody returns an override body that passes every validation
// rule for report_user.md — the long template with required markers. Tests
// that want to focus on a single failure mode start here and break one thing.
func minimalValidReportBody() string {
	// One {{var}} per declared variable + every required marker + comfortably
	// over the 200-char floor.
	return "Generate a training report for the period from {{period_from}} to {{period_to}}.\n\n" +
		"## Exact calendar for this period\n\n" +
		"{{period_calendar}}\n\n" +
		"{{rides_block}}{{body_metrics_block}}{{notes_block}}{{prior_plan_block}}{{output_format_block}}\n"
}

func TestPutPrompt_DisabledByDefault(t *testing.T) {
	r, _, _ := promptsTestRouter(t, MCPWriteOptions{}) // Enabled=false
	body, _ := json.Marshal(mcpPutPromptRequest{Body: minimalValidReportBody()})
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPut,
		"/api/mcp/v1/prompts/report_user.md", bytes.NewReader(body)))
	if rr.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "disabled") {
		t.Errorf("body = %q, want it to mention disabled", rr.Body.String())
	}
}

func TestPutPrompt_EmptyAllowlistFailsClosed(t *testing.T) {
	r, _, _ := promptsTestRouter(t, MCPWriteOptions{Enabled: true})
	body, _ := json.Marshal(mcpPutPromptRequest{Body: minimalValidReportBody()})
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPut,
		"/api/mcp/v1/prompts/report_user.md", bytes.NewReader(body)))
	if rr.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403 (empty allowlist must fail closed)", rr.Code)
	}
}

func TestPutPrompt_AllSentinelOpensEverything(t *testing.T) {
	r, _, dir := promptsTestRouter(t, MCPWriteOptions{Enabled: true, Writable: []string{"all"}})
	body, _ := json.Marshal(mcpPutPromptRequest{Body: minimalValidReportBody()})
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPut,
		"/api/mcp/v1/prompts/report_user.md", bytes.NewReader(body)))
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rr.Code, rr.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "report_user.md")); err != nil {
		t.Errorf("override file not written: %v", err)
	}
}

func TestPutPrompt_AllowlistEnforcedByFilename(t *testing.T) {
	// Only plan_user is writable. A write to report_user must be rejected.
	r, _, _ := promptsTestRouter(t, MCPWriteOptions{
		Enabled: true, Writable: []string{"plan_user.md"},
	})
	body, _ := json.Marshal(mcpPutPromptRequest{Body: minimalValidReportBody()})
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPut,
		"/api/mcp/v1/prompts/report_user.md", bytes.NewReader(body)))
	if rr.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rr.Code)
	}
}

func TestPutPrompt_UnknownFilenameIs404(t *testing.T) {
	r, _, _ := promptsTestRouter(t, MCPWriteOptions{
		Enabled: true, Writable: []string{"all"},
	})
	body, _ := json.Marshal(mcpPutPromptRequest{Body: minimalValidReportBody()})
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPut,
		"/api/mcp/v1/prompts/../etc/passwd.md", bytes.NewReader(body)))
	// chi routes only /prompts/{filename}; the literal "../etc/passwd.md"
	// reaches the handler and is bounced as unknown.
	if rr.Code != http.StatusNotFound && rr.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 404 or 403 for non-registered filename", rr.Code)
	}
}

func TestPutPrompt_ValidationCollectsAllReasons(t *testing.T) {
	r, _, _ := promptsTestRouter(t, MCPWriteOptions{
		Enabled: true, Writable: []string{"all"},
	})
	// All four validators should fire simultaneously:
	//   1. too short
	//   2. missing required var (e.g. {{rides_block}})
	//   3. unknown var {{garbage}}
	//   4. missing required marker "## Exact calendar for this period"
	bad := "tiny {{garbage}}"
	body, _ := json.Marshal(mcpPutPromptRequest{Body: bad})
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPut,
		"/api/mcp/v1/prompts/report_user.md", bytes.NewReader(body)))
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (validation)", rr.Code)
	}
	msg := rr.Body.String()
	for _, want := range []string{
		"too short",
		"missing required variables",
		"unknown variables",
		"missing required marker",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("validation error missing %q in: %s", want, msg)
		}
	}
}

func TestPutPrompt_BackupCreatedOnOverwrite(t *testing.T) {
	r, loader, dir := promptsTestRouter(t, MCPWriteOptions{
		Enabled: true, Writable: []string{"all"},
	})
	livePath := filepath.Join(dir, "report_user.md")

	// Write #1.
	v1 := minimalValidReportBody() + "\n<!-- v1 -->\n"
	doPut(t, r, "/api/mcp/v1/prompts/report_user.md", v1, http.StatusOK)

	// Write #2 — should preserve v1 as a timestamped backup sibling.
	v2 := minimalValidReportBody() + "\n<!-- v2 -->\n"
	resp := doPut(t, r, "/api/mcp/v1/prompts/report_user.md", v2, http.StatusOK)

	var out mcpPromptWriteResponse
	if err := json.Unmarshal([]byte(resp), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.BackupPath == "" {
		t.Fatal("BackupPath empty on overwrite; expected sibling .md")
	}
	backup, err := os.ReadFile(out.BackupPath)
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if !strings.Contains(string(backup), "<!-- v1 -->") {
		t.Errorf("backup content unexpected: %s", backup)
	}
	if got, err := os.ReadFile(livePath); err != nil || !strings.Contains(string(got), "<!-- v2 -->") {
		t.Errorf("live file content unexpected: err=%v got=%s", err, got)
	}

	// Audit log should now have two lines (one per write).
	auditPath := loader.AuditLogPath()
	data, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Errorf("audit log line count = %d, want 2 (one per write)", len(lines))
	}
	for i, l := range lines {
		var rec map[string]any
		if err := json.Unmarshal([]byte(l), &rec); err != nil {
			t.Errorf("audit line %d not JSON: %v", i, err)
		}
		if rec["action"] != "update" {
			t.Errorf("audit line %d action = %v, want update", i, rec["action"])
		}
	}
}

func TestDeletePrompt_ReturnsBackupAndRemovesFile(t *testing.T) {
	r, _, dir := promptsTestRouter(t, MCPWriteOptions{
		Enabled: true, Writable: []string{"all"},
	})
	livePath := filepath.Join(dir, "report_user.md")
	doPut(t, r, "/api/mcp/v1/prompts/report_user.md", minimalValidReportBody(), http.StatusOK)

	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodDelete, "/api/mcp/v1/prompts/report_user.md", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("delete status = %d, body = %s", rr.Code, rr.Body.String())
	}

	var out mcpPromptWriteResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Action != "reset" {
		t.Errorf("action = %q, want reset", out.Action)
	}
	if _, err := os.Stat(livePath); !os.IsNotExist(err) {
		t.Errorf("live file still present after reset: %v", err)
	}
	if out.BackupPath == "" {
		t.Error("BackupPath empty on reset")
	}
}

func TestDeletePrompt_MissingOverrideIs404(t *testing.T) {
	r, _, _ := promptsTestRouter(t, MCPWriteOptions{
		Enabled: true, Writable: []string{"all"},
	})
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodDelete, "/api/mcp/v1/prompts/report_user.md", nil))
	if rr.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404 (no override exists)", rr.Code)
	}
}

// doPut is a thin helper to invoke PUT with a JSON body and require the
// expected status. Returns the response body for further assertions.
func doPut(t *testing.T, r http.Handler, path, body string, wantStatus int) string {
	t.Helper()
	payload, _ := json.Marshal(mcpPutPromptRequest{Body: body})
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest(http.MethodPut, path, bytes.NewReader(payload)))
	if rr.Code != wantStatus {
		t.Fatalf("PUT %s status = %d, want %d, body=%s", path, rr.Code, wantStatus, rr.Body.String())
	}
	return rr.Body.String()
}
