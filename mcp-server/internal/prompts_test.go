package internal

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func promptReq(args map[string]string) *mcp.GetPromptRequest {
	return &mcp.GetPromptRequest{Params: &mcp.GetPromptParams{Arguments: args}}
}

func promptMsg(t *testing.T, r *mcp.GetPromptResult) (string, mcp.Role) {
	t.Helper()
	if r == nil {
		t.Fatal("nil GetPromptResult")
	}
	if r.Description == "" {
		t.Error("empty prompt description")
	}
	if len(r.Messages) != 1 {
		t.Fatalf("want exactly 1 message, got %d", len(r.Messages))
	}
	tc, ok := r.Messages[0].Content.(*mcp.TextContent)
	if !ok {
		t.Fatalf("want *mcp.TextContent, got %T", r.Messages[0].Content)
	}
	if strings.TrimSpace(tc.Text) == "" {
		t.Error("empty prompt message text")
	}
	return tc.Text, r.Messages[0].Role
}

func TestPrompts_NonEmpty_RoleUser_ReferenceGroundingTools(t *testing.T) {
	type handler func(context.Context, *mcp.GetPromptRequest) (*mcp.GetPromptResult, error)
	cases := []struct {
		name     string
		fn       handler
		args     map[string]string
		mustHave []string // grounding tool names + arg echoes
	}{
		{
			"review-recent-training",
			promptReviewRecentTraining,
			map[string]string{"last_days": "42"},
			[]string{"get_training_block_context", "get_progress", "42"},
		},
		{
			"plan-outdoor-ride",
			promptPlanOutdoorRide,
			map[string]string{"terrain": "alpine cols", "duration_min": "240", "date": "2026-06-01", "notes": "hot day"},
			[]string{"get_athlete_profile", "get_zone_config", "get_progress", "alpine cols", "240", "2026-06-01", "hot day"},
		},
		{
			"equipment-advice",
			promptEquipmentAdvice,
			map[string]string{"topic": "tubeless tyres"},
			[]string{"get_athlete_profile", "tubeless tyres"},
		},
		{
			"explain-workout",
			promptExplainWorkout,
			map[string]string{"workout_ref": "1421"},
			[]string{"get_workout", "1421"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := tc.fn(t.Context(), promptReq(tc.args))
			if err != nil {
				t.Fatalf("handler error: %v", err)
			}
			text, role := promptMsg(t, res)
			if role != "user" {
				t.Errorf("role = %q, want %q", role, "user")
			}
			for _, want := range tc.mustHave {
				if !strings.Contains(text, want) {
					t.Errorf("prompt content missing %q\n---\n%s", want, text)
				}
			}
		})
	}
}

func TestPrompts_DefaultsWhenArgsAbsent(t *testing.T) {
	// review-recent-training defaults last_days to 28.
	res, err := promptReviewRecentTraining(t.Context(), promptReq(nil))
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	text, role := promptMsg(t, res)
	if role != "user" {
		t.Errorf("role = %q, want user", role)
	}
	if !strings.Contains(text, "28") {
		t.Errorf("expected default last_days=28 in content:\n%s", text)
	}
	if !strings.Contains(text, "get_training_block_context") || !strings.Contains(text, "get_progress") {
		t.Errorf("review prompt must reference grounding tools:\n%s", text)
	}
}

func TestArgOr(t *testing.T) {
	req := promptReq(map[string]string{"a": "value", "blank": "   "})
	if got := argOr(req, "a", "def"); got != "value" {
		t.Errorf("present arg: got %q, want %q", got, "value")
	}
	if got := argOr(req, "blank", "def"); got != "def" {
		t.Errorf("blank arg should fall back: got %q, want %q", got, "def")
	}
	if got := argOr(req, "missing", "def"); got != "def" {
		t.Errorf("missing arg: got %q, want %q", got, "def")
	}
	if got := argOr(nil, "x", "def"); got != "def" {
		t.Errorf("nil req: got %q, want %q", got, "def")
	}
}

func TestNewServer_RegistersToolsAndPromptsWithoutPanic(t *testing.T) {
	cfg := &Config{AppBaseURL: "https://example.com"}
	cl, err := NewAppClient(cfg)
	if err != nil {
		t.Fatalf("NewAppClient: %v", err)
	}
	if NewServer(cfg, cl) == nil {
		t.Fatal("NewServer returned nil")
	}
}
