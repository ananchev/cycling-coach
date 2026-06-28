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

// closeBlockAppMock stubs the /api/mcp/v1/block endpoints and records what the
// tools sent, mirroring planAppMock.
type closeBlockAppMock struct {
	contextBody string
	putPaths    []string
	putBodies   map[string][]byte
}

func newCloseBlockAppMock(t *testing.T) (*AppClient, *closeBlockAppMock) {
	t.Helper()
	m := &closeBlockAppMock{
		contextBody: `{"window":{"from":"2026-05-11","to":"2026-05-17"},"bootstrap_required":false,"athlete_profile_markdown":"FTP: 250W"}`,
		putBodies:   map[string][]byte{},
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/mcp/v1/block/close-context":
			_, _ = io.WriteString(w, m.contextBody)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/mcp/v1/block/"):
			body, _ := io.ReadAll(r.Body)
			m.putPaths = append(m.putPaths, r.URL.Path)
			m.putBodies[r.URL.Path] = body
			_, _ = fmt.Fprintf(w, `{"ok":true,"path":%q}`, r.URL.Path)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(srv.Close)
	return newAppClientWithHTTPClient(srv.URL, srv.Client()), m
}

// reportNarrative is a body comfortably over the 300-char minimum.
func reportNarrative() string {
	return strings.Repeat("Strong aerobic week with two completed quality sessions. ", 8)
}

func TestGetCloseBlockContext_ProxiesGetWithQuery(t *testing.T) {
	cl, _ := newCloseBlockAppMock(t)
	be := "2026-05-17"
	res, _, err := toolGetCloseBlockContext(t.Context(), cl, getCloseBlockContextInput{BlockEnd: &be})
	if err != nil {
		t.Fatalf("Go error: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool error: %s", resultText(t, res))
	}
	if !strings.Contains(resultText(t, res), "FTP: 250W") {
		t.Errorf("context not forwarded: %s", resultText(t, res))
	}
}

func TestPreviewBlockReport_ValidationOKMintsCBTToken(t *testing.T) {
	cl, _ := newCloseBlockAppMock(t)
	store := newPromptTokenStore(5 * time.Minute)
	res, _, err := toolPreviewBlockReport(t.Context(), cl, store, previewBlockReportInput{
		BlockEnd:  "2026-05-17",
		Summary:   "Solid block.",
		Narrative: reportNarrative(),
	})
	if err != nil {
		t.Fatalf("Go error: %v", err)
	}
	var out closeBlockPreviewResult
	_ = json.Unmarshal([]byte(resultText(t, res)), &out)
	if !out.ValidationOK {
		t.Fatalf("ValidationOK = false, reasons = %v", out.ValidationErrors)
	}
	if !strings.HasPrefix(out.ConfirmToken, "CBT_") {
		t.Errorf("ConfirmToken = %q, want CBT_ prefix", out.ConfirmToken)
	}
}

func TestPreviewNextPlan_MissingAnchorsSuppressesToken(t *testing.T) {
	cl, _ := newCloseBlockAppMock(t)
	store := newPromptTokenStore(5 * time.Minute)
	res, _, _ := toolPreviewNextPlan(t.Context(), cl, store, previewNextPlanInput{
		WeekStart: "2026-05-18",
		WeekEnd:   "2026-05-24",
		Summary:   "Build week",
		Narrative: strings.Repeat("No anchors, just filler text padding the length. ", 8),
	})
	var out closeBlockPreviewResult
	_ = json.Unmarshal([]byte(resultText(t, res)), &out)
	if out.ValidationOK {
		t.Error("ValidationOK = true despite missing date anchors")
	}
	if out.ConfirmToken != "" {
		t.Errorf("token issued on invalid plan: %q", out.ConfirmToken)
	}
	if !strings.Contains(strings.Join(out.ValidationErrors, " | "), "missing date anchors") {
		t.Errorf("reasons missing anchor note: %v", out.ValidationErrors)
	}
}

func TestPreviewProfileUpdate_MissingSection(t *testing.T) {
	cl, _ := newCloseBlockAppMock(t)
	store := newPromptTokenStore(5 * time.Minute)
	res, _, _ := toolPreviewProfileUpdate(t.Context(), cl, store, previewProfileUpdateInput{
		Markdown: strings.Repeat("Body without any protected section headings. ", 20),
	})
	var out closeBlockPreviewResult
	_ = json.Unmarshal([]byte(resultText(t, res)), &out)
	if out.ValidationOK {
		t.Error("ValidationOK = true despite missing protected sections")
	}
}

func TestSubmitBlockReport_TokenBoundToBody(t *testing.T) {
	cl, m := newCloseBlockAppMock(t)
	store := newPromptTokenStore(5 * time.Minute)
	canonical := canonicalReportBody("2026-05-17", nil, "Solid block.", reportNarrative())
	tk, _ := store.mint(previewTokenKindCloseBlock, "report", canonical)

	res, _, _ := toolSubmitBlockReport(t.Context(), cl, store, submitBlockReportInput{
		BlockEnd:        "2026-05-17",
		Summary:         "Solid block.",
		Narrative:       reportNarrative() + " tampered",
		ChangeRationale: "close",
		ConfirmToken:    tk.Token,
	})
	if !res.IsError {
		t.Error("expected tool error for tampered body")
	}
	if len(m.putPaths) != 0 {
		t.Errorf("PUT issued despite body mismatch: %v", m.putPaths)
	}
}

func TestSubmitBlockReport_CrossFlowTokenRejected(t *testing.T) {
	cl, _ := newCloseBlockAppMock(t)
	store := newPromptTokenStore(5 * time.Minute)
	canonical := canonicalReportBody("2026-05-17", nil, "Solid block.", reportNarrative())
	// Mint a PLAN token, try to use it on the close-block report flow.
	tk, _ := store.mint(previewTokenKindPlan, "report", canonical)

	res, _, _ := toolSubmitBlockReport(t.Context(), cl, store, submitBlockReportInput{
		BlockEnd:        "2026-05-17",
		Summary:         "Solid block.",
		Narrative:       reportNarrative(),
		ChangeRationale: "close",
		ConfirmToken:    tk.Token,
	})
	if !res.IsError {
		t.Fatal("expected cross-flow replay rejection")
	}
	if !strings.Contains(resultText(t, res), "cross-flow replay") {
		t.Errorf("missing cross-flow note: %s", resultText(t, res))
	}
}

func TestSubmitBlockReport_SuccessProxies(t *testing.T) {
	cl, m := newCloseBlockAppMock(t)
	store := newPromptTokenStore(5 * time.Minute)
	canonical := canonicalReportBody("2026-05-17", nil, "Solid block.", reportNarrative())
	tk, _ := store.mint(previewTokenKindCloseBlock, "report", canonical)

	res, _, err := toolSubmitBlockReport(t.Context(), cl, store, submitBlockReportInput{
		BlockEnd:        "2026-05-17",
		Summary:         "Solid block.",
		Narrative:       reportNarrative(),
		ChangeRationale: "Closing block after the weekly chat",
		ConfirmToken:    tk.Token,
	})
	if err != nil {
		t.Fatalf("Go error: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool error: %s", resultText(t, res))
	}
	if len(m.putPaths) != 1 || m.putPaths[0] != "/api/mcp/v1/block/report" {
		t.Fatalf("PUT paths = %v, want one /block/report", m.putPaths)
	}
	var sent map[string]any
	_ = json.Unmarshal(m.putBodies["/api/mcp/v1/block/report"], &sent)
	up, _ := sent["user_prompt"].(string)
	if !strings.Contains(up, "[mcp:submit_block_report") {
		t.Errorf("user_prompt missing marker: %q", up)
	}
}

func TestCreateNextPlan_SuccessProxies(t *testing.T) {
	cl, m := newCloseBlockAppMock(t)
	store := newPromptTokenStore(5 * time.Minute)
	start := time.Date(2026, 5, 18, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 0, 6)
	narrative := validPlanNarrative(start) // reused from plans_write_test.go (same package)
	canonical := canonicalPlanCreateBody(start.Format("2006-01-02"), end.Format("2006-01-02"), "Build week", narrative)
	tk, _ := store.mint(previewTokenKindCloseBlock, "plan", canonical)

	res, _, err := toolCreateNextPlan(t.Context(), cl, store, createNextPlanInput{
		WeekStart:       start.Format("2006-01-02"),
		WeekEnd:         end.Format("2006-01-02"),
		Summary:         "Build week",
		Narrative:       narrative,
		ChangeRationale: "Next block",
		ConfirmToken:    tk.Token,
	})
	if err != nil {
		t.Fatalf("Go error: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool error: %s", resultText(t, res))
	}
	if len(m.putPaths) != 1 || m.putPaths[0] != "/api/mcp/v1/block/plan" {
		t.Fatalf("PUT paths = %v, want one /block/plan", m.putPaths)
	}
}

func TestUpdateAthleteProfile_RationaleRequired(t *testing.T) {
	cl, m := newCloseBlockAppMock(t)
	store := newPromptTokenStore(5 * time.Minute)
	md := strings.Repeat("profile body ", 60)
	tk, _ := store.mint(previewTokenKindCloseBlock, "profile", md)

	res, _, _ := toolUpdateAthleteProfile(t.Context(), cl, store, updateProfileInput{
		Markdown:        md,
		ChangeRationale: "   ",
		ConfirmToken:    tk.Token,
	})
	if !res.IsError {
		t.Error("expected rationale-required error")
	}
	if len(m.putPaths) != 0 {
		t.Errorf("PUT issued despite missing rationale: %v", m.putPaths)
	}
}
