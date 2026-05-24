package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"cycling-coach/internal/reporting"
)

// stubOrch returns an orchestrator pre-wired with a *ClaudeProvider so the
// handler's ModelFor lookups return non-empty strings.
func stubOrch(t *testing.T, dir string) *reporting.Orchestrator {
	t.Helper()
	loader := reporting.NewPromptLoader(dir)
	cp := reporting.NewClaudeProvider("test-key", "global-default").WithModelOverrides(map[reporting.Capability]string{
		reporting.CapReport: "report-specific",
	})
	return reporting.NewOrchestrator(nil, "", cp).WithPromptLoader(loader)
}

func TestPromptsList_ReturnsAllCapabilities(t *testing.T) {
	orch := stubOrch(t, "")
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/prompts", nil)
	promptsListHandler(orch).ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}

	var resp promptsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Dir != "" {
		t.Errorf("Dir = %q, want empty (no override dir)", resp.Dir)
	}
	// 6 slots = 5 user prompts + 1 system prompt (progress only).
	if len(resp.Items) != 6 {
		t.Errorf("len(items) = %d, want 6", len(resp.Items))
	}
	for _, it := range resp.Items {
		if it.Source != "default" {
			t.Errorf("%s/%s source = %q, want default", it.Capability, it.Kind, it.Source)
		}
		if it.Body == "" {
			t.Errorf("%s/%s body empty", it.Capability, it.Kind)
		}
		if it.Model == "" {
			t.Errorf("%s/%s model empty — ModelFor wiring broken", it.Capability, it.Kind)
		}
	}
}

func TestPromptsList_FlagsOverridesAndModel(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "report_user.md"),
		[]byte("OVERRIDE: report from {{period_from}}"), 0644); err != nil {
		t.Fatalf("write override: %v", err)
	}
	orch := stubOrch(t, dir)

	rr := httptest.NewRecorder()
	promptsListHandler(orch).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/prompts", nil))

	var resp promptsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Dir != dir {
		t.Errorf("Dir = %q, want %q", resp.Dir, dir)
	}

	var got *promptsListEntry
	for i, it := range resp.Items {
		if it.Capability == "report" && it.Kind == "user" {
			got = &resp.Items[i]
			break
		}
	}
	if got == nil {
		t.Fatal("report/user entry missing")
	}
	if got.Source != "override" {
		t.Errorf("Source = %q, want override", got.Source)
	}
	if got.Path == "" {
		t.Error("Path empty for override entry")
	}
	if !strings.HasPrefix(got.Body, "OVERRIDE") {
		t.Errorf("Body = %q, want OVERRIDE…", got.Body)
	}
	if got.Model != "report-specific" {
		t.Errorf("Model = %q, want report-specific (per-capability override)", got.Model)
	}
}

// TestPromptsList_HotPickup confirms /api/prompts reflects override file
// changes on the very next request — no reload endpoint, no caching.
func TestPromptsList_HotPickup(t *testing.T) {
	dir := t.TempDir()
	orch := stubOrch(t, dir)

	// Before: defaults across the board.
	rr := httptest.NewRecorder()
	promptsListHandler(orch).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/prompts", nil))
	var before promptsResponse
	_ = json.Unmarshal(rr.Body.Bytes(), &before)
	for _, it := range before.Items {
		if it.Capability == "report" && it.Kind == "user" && it.Source != "default" {
			t.Fatalf("expected default before override is written, got %q", it.Source)
		}
	}

	// Drop the override file; the next GET should reflect it immediately.
	if err := os.WriteFile(filepath.Join(dir, "report_user.md"), []byte("NEW"), 0644); err != nil {
		t.Fatalf("write override: %v", err)
	}
	rr = httptest.NewRecorder()
	promptsListHandler(orch).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/api/prompts", nil))
	var after promptsResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &after); err != nil {
		t.Fatalf("decode after write: %v", err)
	}
	found := false
	for _, it := range after.Items {
		if it.Capability == "report" && it.Kind == "user" {
			found = true
			if it.Source != "override" {
				t.Errorf("after write, Source = %q, want override (no reload should be needed)", it.Source)
			}
			if it.Body != "NEW" {
				t.Errorf("after write, Body = %q, want NEW", it.Body)
			}
		}
	}
	if !found {
		t.Error("report/user entry missing after write")
	}
}
