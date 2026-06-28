package internal

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// previewTokenKind discriminates which flow a token belongs to. Cross-flow
// replay is rejected by take() so a prompt-write token can't be used to
// commit a plan edit and vice versa.
type previewTokenKind string

const (
	previewTokenKindPrompt     previewTokenKind = "prompt"
	previewTokenKindPlan       previewTokenKind = "plan"
	previewTokenKindCloseBlock previewTokenKind = "close_block"
)

// previewToken couples a (kind, target, sha256(body)) tuple so the update
// call cannot substitute different content than the operator just reviewed
// in chat, nor cross-replay between flows.
type previewToken struct {
	Token     string           `json:"token"`
	Kind      previewTokenKind `json:"kind"`
	Target    string           `json:"target"` // filename for prompts, "current" for plans
	BodyHash  string           `json:"body_hash"`
	ExpiresAt time.Time        `json:"expires_at"`
}

// promptTokenStore is the MCP-server-side state backing every two-step
// preview/update flow on this server. In-memory and per-process — fine for a
// single MCP server instance and a 5-minute TTL. A restart wipes outstanding
// tokens; the operator just re-runs the preview tool.
//
// The store is generic across flows (prompts, plans). Each tool uses a
// distinct previewTokenKind so a stale prompt token can't be replayed
// against the plan editor and vice versa.
type promptTokenStore struct {
	ttl time.Duration
	mu  sync.Mutex
	by  map[string]previewToken
}

func newPromptTokenStore(ttl time.Duration) *promptTokenStore {
	return &promptTokenStore{ttl: ttl, by: make(map[string]previewToken)}
}

// mint returns a fresh token of the given kind. Token prefix encodes the
// kind so logs surface "PCT_…" (prompt) vs "PLT_…" (plan) at a glance.
// Expired tokens are evicted opportunistically on every mint so the map
// doesn't grow unbounded in the steady state.
func (s *promptTokenStore) mint(kind previewTokenKind, target, body string) (previewToken, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evictExpiredLocked()

	raw, err := randomToken(16)
	if err != nil {
		return previewToken{}, fmt.Errorf("mint preview token: %w", err)
	}
	t := previewToken{
		Token:     tokenPrefix(kind) + raw,
		Kind:      kind,
		Target:    target,
		BodyHash:  sha256Hex([]byte(body)),
		ExpiresAt: time.Now().Add(s.ttl),
	}
	s.by[t.Token] = t
	return t, nil
}

// take consumes a token: returns it on a successful match, errors with a
// human-readable reason otherwise (unknown, expired, kind mismatch, target
// mismatch, body hash mismatch). The token is removed regardless of outcome
// to make replay trivially impossible.
func (s *promptTokenStore) take(token string, kind previewTokenKind, target, body string) (previewToken, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tk, ok := s.by[token]
	if !ok {
		return previewToken{}, fmt.Errorf("unknown or already-consumed token")
	}
	delete(s.by, token)
	if time.Now().After(tk.ExpiresAt) {
		return previewToken{}, fmt.Errorf("token expired (TTL %s); call the matching preview tool again", s.ttl)
	}
	if tk.Kind != kind {
		return previewToken{}, fmt.Errorf("token was issued for %q, not %q (cross-flow replay rejected)", tk.Kind, kind)
	}
	if tk.Target != target {
		return previewToken{}, fmt.Errorf("token was issued for target %q, not %q", tk.Target, target)
	}
	if tk.BodyHash != sha256Hex([]byte(body)) {
		return previewToken{}, fmt.Errorf("body changed since preview — re-run the matching preview tool to confirm the new diff")
	}
	return tk, nil
}

func (s *promptTokenStore) evictExpiredLocked() {
	now := time.Now()
	for k, t := range s.by {
		if now.After(t.ExpiresAt) {
			delete(s.by, k)
		}
	}
}

// tokenPrefix maps each kind to a visible identifier in the minted token.
// Kept tiny — three letters + underscore — so logs stay readable.
func tokenPrefix(kind previewTokenKind) string {
	switch kind {
	case previewTokenKindPlan:
		return "PLT_"
	case previewTokenKindCloseBlock:
		return "CBT_"
	default:
		return "PCT_"
	}
}

// ── Tool input shapes ─────────────────────────────────────────────────────────

type previewPromptInput struct {
	Filename string `json:"filename" jsonschema:"Override filename (e.g. report_user.md). Must match one of the registered templates."`
	NewBody  string `json:"new_body" jsonschema:"Proposed new body. The {{var}} placeholders must satisfy the template's variable schema and any required markers."`
}

type updatePromptInput struct {
	Filename     string `json:"filename"      jsonschema:"Same filename passed to preview_prompt_change."`
	NewBody      string `json:"new_body"      jsonschema:"Same body passed to preview_prompt_change. Must match byte-for-byte."`
	ConfirmToken string `json:"confirm_token" jsonschema:"The token returned by preview_prompt_change. Single-use; expires after MCP_PROMPT_PREVIEW_TTL."`
}

type resetPromptInput struct {
	Filename string `json:"filename" jsonschema:"Override filename to remove (the baked-in default takes over)."`
}

// ── Response shapes ───────────────────────────────────────────────────────────

// previewPromptResult is the payload claude.ai uses to render the diff for the
// operator. Source comes back as "default" / "override" / "absent" so the
// operator knows whether they're proposing a brand-new override or replacing
// an existing one.
type previewPromptResult struct {
	Filename         string    `json:"filename"`
	CurrentBody      string    `json:"current_body"`
	CurrentSource    string    `json:"current_source"`
	ProposedBody     string    `json:"proposed_body"`
	ProposedSHA256   string    `json:"proposed_sha256"`
	ConfirmToken     string    `json:"confirm_token"`
	ExpiresAt        time.Time `json:"expires_at"`
	ValidationOK     bool      `json:"validation_ok"`
	ValidationErrors []string  `json:"validation_errors,omitempty"`
}

// ── Tool implementations ──────────────────────────────────────────────────────

// toolPreviewPromptChange runs server-side validation against the proposed
// body, fetches the currently-active body via the app's GET /api/prompts (so
// the operator's chat shows the real diff against what Claude is actually
// using right now, not against a stale snapshot), and mints a single-use
// token. Validation failures are not fatal — they're returned in the result
// so claude.ai can show them inline; the token is still issued only when
// validation_ok is true.
func toolPreviewPromptChange(ctx context.Context, client *AppClient, store *promptTokenStore, in previewPromptInput) (*mcp.CallToolResult, any, error) {
	if in.Filename == "" || in.NewBody == "" {
		return ToolError("preview_prompt_change requires both filename and new_body")
	}

	// Pull the current state from the read-only /api/prompts endpoint. It is
	// already the canonical source of truth for which body is live and where
	// it came from, so we don't duplicate that logic here.
	body, err := client.Get(ctx, "/api/prompts")
	if err != nil {
		return MapAppError(err)
	}
	current, source, found, derr := lookupCurrentPrompt(body, in.Filename)
	if derr != nil {
		return AppUnavailableError(derr)
	}
	if !found {
		return ToolError("unknown prompt template: " + in.Filename)
	}

	// Validate by attempting a PUT with body but no token — server will return
	// 400 with the reasons (when writes are enabled). We don't actually
	// commit yet: the next step is the user-approved update_prompt call.
	//
	// To avoid that side trip we instead pre-validate by replaying the
	// app-side rules in MCP-server-friendly terms. Cheaper, deterministic.
	validationErrors := validatePreviewLocally(in.Filename, in.NewBody)

	res := previewPromptResult{
		Filename:         in.Filename,
		CurrentBody:      current,
		CurrentSource:    source,
		ProposedBody:     in.NewBody,
		ProposedSHA256:   sha256Hex([]byte(in.NewBody)),
		ValidationOK:     len(validationErrors) == 0,
		ValidationErrors: validationErrors,
	}
	if res.ValidationOK {
		t, err := store.mint(previewTokenKindPrompt, in.Filename, in.NewBody)
		if err != nil {
			return AppUnavailableError(err)
		}
		res.ConfirmToken = t.Token
		res.ExpiresAt = t.ExpiresAt
	}

	out, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return AppUnavailableError(err)
	}
	return toolResult(out)
}

// toolUpdatePrompt validates the token (filename + body hash match, not
// expired, not already consumed), then proxies the write to the app. The app
// runs its own validation again — defence-in-depth — so a poisoned MCP-server
// process couldn't bypass the schema.
func toolUpdatePrompt(ctx context.Context, client *AppClient, store *promptTokenStore, in updatePromptInput) (*mcp.CallToolResult, any, error) {
	if in.Filename == "" || in.NewBody == "" || in.ConfirmToken == "" {
		return ToolError("update_prompt requires filename, new_body, and confirm_token (call preview_prompt_change first)")
	}
	if _, err := store.take(in.ConfirmToken, previewTokenKindPrompt, in.Filename, in.NewBody); err != nil {
		return ToolError(err.Error())
	}

	payload, err := json.Marshal(map[string]string{"body": in.NewBody})
	if err != nil {
		return AppUnavailableError(err)
	}
	resp, err := client.Put(ctx, "/api/mcp/v1/prompts/"+in.Filename, payload)
	if err != nil {
		return MapAppError(err)
	}
	return toolResult(resp)
}

// toolResetPrompt removes the live override. No token required — the backup
// chain preserves history and you can always re-run update_prompt later. The
// destructiveHint annotation + claude.ai's per-call approval are the user-
// facing guardrails for this one.
func toolResetPrompt(ctx context.Context, client *AppClient, in resetPromptInput) (*mcp.CallToolResult, any, error) {
	if in.Filename == "" {
		return ToolError("reset_prompt requires filename")
	}
	resp, err := client.Delete(ctx, "/api/mcp/v1/prompts/"+in.Filename)
	if err != nil {
		return MapAppError(err)
	}
	return toolResult(resp)
}

// ── helpers ───────────────────────────────────────────────────────────────────

// lookupCurrentPrompt picks the entry for filename out of the /api/prompts
// response. Returns current body, source ("default" | "override"), and
// found=true when the filename matched a registered slot.
func lookupCurrentPrompt(promptsListBody []byte, filename string) (body, source string, found bool, err error) {
	var resp struct {
		Items []struct {
			Filename string `json:"filename"`
			Source   string `json:"source"`
			Body     string `json:"body"`
		} `json:"items"`
	}
	if err := json.Unmarshal(promptsListBody, &resp); err != nil {
		return "", "", false, fmt.Errorf("decode /api/prompts: %w", err)
	}
	for _, it := range resp.Items {
		if it.Filename == filename {
			return it.Body, it.Source, true, nil
		}
	}
	return "", "", false, nil
}

// validatePreviewLocally re-implements the app's anti-drift checks on the
// MCP server so preview_prompt_change can report validation reasons without
// a round-trip. The app re-runs every check itself in WriteOverride —
// this client-side copy is purely for UX (claude.ai shows the reasons
// before the user has to confirm). When defaults change on the app, the
// MCP server is expected to be redeployed too; the worst-case skew is the
// preview saying OK while the app rejects — and that's still safe because
// the actual write requires the app to accept.
//
// The function intentionally enforces the same rules as
// reporting.PromptLoader.ValidateOverrideBody — kept in sync by the
// promptValidationRules table below. There is no shared Go module between
// the two; the MCP server is a separate module.
func validatePreviewLocally(filename, body string) []string {
	rule, ok := promptValidationRules[filename]
	if !ok {
		return []string{"unknown template filename"}
	}
	var reasons []string

	if n := trimmedLen(body); n < 200 {
		reasons = append(reasons, fmt.Sprintf("body is too short (%d chars, minimum 200)", n))
	}

	declared := make(map[string]bool, len(rule.variables))
	for _, v := range rule.variables {
		declared[v] = true
	}
	// Required vars
	var missing []string
	for _, v := range rule.variables {
		if !bodyHasVariable(body, v) {
			missing = append(missing, "{{"+v+"}}")
		}
	}
	if len(missing) > 0 {
		reasons = append(reasons, "missing required variables: "+joinComma(missing))
	}
	// Unknown vars
	seen := map[string]bool{}
	var unknown []string
	for _, m := range previewVarRE.FindAllStringSubmatch(body, -1) {
		name := m[1]
		if !declared[name] && !seen[name] {
			seen[name] = true
			unknown = append(unknown, "{{"+name+"}}")
		}
	}
	if len(unknown) > 0 {
		reasons = append(reasons, "unknown variables (not declared for "+filename+"): "+joinComma(unknown))
	}
	// Required markers
	for _, marker := range rule.markers {
		if !contains(body, marker) {
			reasons = append(reasons, "missing required marker: "+marker)
		}
	}
	return reasons
}
