// smoketest validates connectivity across the full MCP server trust chain:
//
//  1. App connectivity  — AppClient (mTLS + Bearer) → cycling-coach /api/mcp/v1/* endpoints
//  2. OAuth in-process  — OAuthServer token issuance, Bearer validation, alg assertion
//  3. MCP server e2e   — running MCP server (opt-in): RFC 9728 protected-resource
//     metadata, DCR, password-grant negative, PKCE auth-code flow,
//     no-token/valid-token MCP endpoint checks
//
// See cmd/smoketest/README.md for configuration and usage.
package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"mcp-server/internal"
)

const callTimeout = 15 * time.Second

func main() {
	cfg, err := internal.LoadConfig()
	if err != nil {
		fatalf("config: %v\n  (set MCP_APP_BASE_URL; add MCP_APP_CLIENT_CERT/KEY for mTLS)", err)
	}

	st := &smokeTest{cfg: cfg}
	st.run()
}

// ── runner ────────────────────────────────────────────────────────────────────

type smokeTest struct {
	cfg    *internal.Config
	passed int
	failed int
	skip   int
}

func (s *smokeTest) run() {
	bar := strings.Repeat("─", 60)
	fmt.Println(bar)
	fmt.Println("  cycling-coach MCP — smoke test")
	fmt.Println(bar)

	s.runAppSection()
	s.runOAuthSection()

	if mcpURL := os.Getenv("MCP_SERVER_URL"); mcpURL != "" {
		s.runMCPSection(strings.TrimRight(mcpURL, "/"))
	} else {
		fmt.Printf("\n  [MCP SERVER]  skipped — set MCP_SERVER_URL to enable\n")
	}

	fmt.Println("\n" + bar)
	total := s.passed + s.failed + s.skip
	fmt.Printf("  %d/%d checks passed", s.passed, total)
	if s.skip > 0 {
		fmt.Printf("  (%d skipped)", s.skip)
	}
	fmt.Println()
	fmt.Println(bar)

	if s.failed > 0 {
		os.Exit(1)
	}
}

// ── Section 1: App connectivity ───────────────────────────────────────────────

func (s *smokeTest) runAppSection() {
	fmt.Printf("\n  [APP CONNECTIVITY]  %s\n\n", s.cfg.AppBaseURL)

	appClient, err := internal.NewAppClient(s.cfg)
	if err != nil {
		s.record(false, "create AppClient", 0, err.Error(), 0)
		return
	}

	s.appGet(appClient, "/api/mcp/v1/profile")
	s.appGet(appClient, "/api/mcp/v1/zone-config")
	s.appGet(appClient, "/api/mcp/v1/block-context?block=current")
	s.appGet(appClient, "/api/mcp/v1/progress")

	// Workout list → detail
	wBody := s.appGet(appClient, "/api/mcp/v1/workouts?limit=5")
	switch {
	case wBody == nil:
		s.skipCheck("GET /api/mcp/v1/workouts/{id}", "list call failed")
	case firstID(wBody, "items") != "":
		s.appGet(appClient, "/api/mcp/v1/workouts/"+firstID(wBody, "items"))
	default:
		s.skipCheck("GET /api/mcp/v1/workouts/{id}", "no workouts in database")
	}

	s.appGet(appClient, "/api/mcp/v1/notes?limit=5")
	s.appGet(appClient, "/api/mcp/v1/body-metrics?limit=5")

	// Report list → detail
	rBody := s.appGet(appClient, "/api/mcp/v1/reports?limit=5")
	switch {
	case rBody == nil:
		s.skipCheck("GET /api/mcp/v1/reports/{id}", "list call failed")
	case firstID(rBody, "items") != "":
		s.appGet(appClient, "/api/mcp/v1/reports/"+firstID(rBody, "items"))
	default:
		s.skipCheck("GET /api/mcp/v1/reports/{id}", "no reports in database")
	}
}

// appGet calls path on the app via AppClient and records the result.
// Returns the raw body on success (used to extract IDs for follow-up calls).
func (s *smokeTest) appGet(client *internal.AppClient, path string) []byte {
	label := "GET " + path
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()

	body, err := client.Get(ctx, path)
	dur := time.Since(start)

	if err != nil {
		var appErr *internal.AppError
		if errors.As(err, &appErr) {
			s.record(false, label, appErr.StatusCode, truncate(appErr.Body, 80), dur)
		} else {
			s.record(false, label, 0, err.Error(), dur)
		}
		return nil
	}

	s.record(true, label, http.StatusOK, bodyHint(body), dur)
	return body
}

// ── Section 2: OAuth in-process ───────────────────────────────────────────────

func (s *smokeTest) runOAuthSection() {
	fmt.Printf("\n  [OAUTH — in-process]\n\n")

	if s.cfg.OAuthSigningKey == "" {
		fmt.Printf("      skipped — set MCP_OAUTH_SIGNING_KEY to enable\n")
		s.skip += 5
		return
	}

	oauthSrv := internal.NewOAuthServer(s.cfg)

	// 1. Issue token via in-process ROPC helper (no HTTP surface).
	tok, ok := s.oauthROPC(oauthSrv)
	if !ok {
		return
	}

	// 2. Valid token passes RequireBearer.
	s.oauthBearerCheck(oauthSrv, tok)

	// 3. Missing token rejected.
	s.oauthBearerMissingCheck(oauthSrv)

	// 4. Expired token rejected.
	s.oauthExpiredCheck(oauthSrv)

	// 5. Wrong-alg token rejected (alg assertion hardening).
	s.oauthWrongAlgCheck(oauthSrv)
}

func (s *smokeTest) oauthROPC(oauthSrv *internal.OAuthServer) (string, bool) {
	label := "POST /oauth/token (ROPC — in-process)"
	start := time.Now()

	tok, err := oauthSrv.IssueROPC(s.cfg.OAuthUser, s.cfg.OAuthPassword)
	dur := time.Since(start)
	if err != nil {
		s.record(false, label, 0, err.Error(), dur)
		return "", false
	}
	s.record(true, label, http.StatusOK, "JWT issued", dur)
	return tok, true
}

func (s *smokeTest) oauthBearerCheck(oauthSrv *internal.OAuthServer, tok string) {
	label := "RequireBearer — valid token passes"
	start := time.Now()
	reached := false
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	})
	req, _ := http.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rr := &captureWriter{}
	oauthSrv.RequireBearer(inner).ServeHTTP(rr, req)
	dur := time.Since(start)

	if reached && rr.status == http.StatusOK {
		s.record(true, label, rr.status, "", dur)
	} else {
		s.record(false, label, rr.status, "inner handler not reached", dur)
	}
}

func (s *smokeTest) oauthBearerMissingCheck(oauthSrv *internal.OAuthServer) {
	label := "RequireBearer — missing token → 401"
	start := time.Now()
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	req, _ := http.NewRequest(http.MethodPost, "/mcp", nil)
	rr := &captureWriter{}
	oauthSrv.RequireBearer(inner).ServeHTTP(rr, req)
	dur := time.Since(start)

	s.record(rr.status == http.StatusUnauthorized, label, rr.status, "", dur)
}

func (s *smokeTest) oauthExpiredCheck(oauthSrv *internal.OAuthServer) {
	label := "RequireBearer — expired token → 401"
	start := time.Now()
	expiredTok := internal.BuildExpiredJWT(oauthSrv)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	req, _ := http.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+expiredTok)
	rr := &captureWriter{}
	oauthSrv.RequireBearer(inner).ServeHTTP(rr, req)
	dur := time.Since(start)

	s.record(rr.status == http.StatusUnauthorized, label, rr.status, "", dur)
}

func (s *smokeTest) oauthWrongAlgCheck(oauthSrv *internal.OAuthServer) {
	label := "RequireBearer — wrong alg → 401"
	start := time.Now()
	wrongAlgTok := internal.BuildWrongAlgJWT(oauthSrv)
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	req, _ := http.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+wrongAlgTok)
	rr := &captureWriter{}
	oauthSrv.RequireBearer(inner).ServeHTTP(rr, req)
	dur := time.Since(start)

	s.record(rr.status == http.StatusUnauthorized, label, rr.status, "", dur)
}

// ── Section 3: MCP server end-to-end ─────────────────────────────────────────

func (s *smokeTest) runMCPSection(mcpURL string) {
	fmt.Printf("\n  [MCP SERVER]  %s\n\n", mcpURL)

	hc := &http.Client{Timeout: callTimeout}

	// 1. RFC 9728 protected resource metadata — required for claude.ai AS discovery.
	s.protectedResourceCheck(hc, mcpURL)

	// 2. OAuth metadata — must advertise registration_endpoint.
	s.httpCheck(hc, "GET /.well-known/oauth-authorization-server",
		"GET", mcpURL+"/.well-known/oauth-authorization-server", nil, "", http.StatusOK)

	// 3. CORS preflight — browser clients (claude.ai web) fail without it.
	s.corsPreflightCheck(hc, mcpURL)

	// 4. DCR — POST /register returns 201 with client_id + redirect_uris echo.
	s.dcrCheck(hc, mcpURL)

	// 4. Negative: password grant must be rejected (hardening verification).
	s.httpCheck(hc, "POST /oauth/token — password grant → 400",
		"POST", mcpURL+"/oauth/token",
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
		"grant_type=password&username=x&password=y",
		http.StatusBadRequest)

	if s.cfg.OAuthSigningKey == "" {
		fmt.Printf("      (PKCE + token checks skipped — MCP_OAUTH_SIGNING_KEY not set)\n")
		s.skip += 3
		return
	}

	// 5. PKCE auth-code flow → JWT (drives the real auth path, no HTTP password grant).
	tok := s.pkceFlowCheck(hc, mcpURL)

	// 6. No token → 401 + RFC 9728 discovery pointer in WWW-Authenticate.
	s.noTokenChallengeCheck(hc, mcpURL)

	// 7. Valid token → not 401.
	if tok != "" {
		s.httpCheckNot(hc, "POST /mcp — valid token → not 401",
			"POST", mcpURL+"/mcp", map[string]string{"Authorization": "Bearer " + tok},
			`{}`, http.StatusUnauthorized)
	}
}

func (s *smokeTest) dcrCheck(hc *http.Client, mcpURL string) {
	label := "POST /register (DCR — client_id + redirect_uris echo)"
	start := time.Now()
	const cb = "https://claude.ai/api/mcp/auth_callback"
	status, body, err := httpDo(hc, "POST", mcpURL+"/register",
		map[string]string{"Content-Type": "application/json"},
		`{"client_name":"cycling-coach-mcp-smoketest","redirect_uris":["`+cb+`"]}`)
	dur := time.Since(start)
	if err != nil {
		s.record(false, label, 0, err.Error(), dur)
		return
	}
	// RFC 7591 §3.2.1: the response must echo the registered metadata. claude.ai
	// aborts before /oauth/authorize if its redirect_uris is not confirmed here.
	ok := status == http.StatusCreated &&
		strings.Contains(body, "client_id") &&
		strings.Contains(body, cb)
	detail := truncate(body, 80)
	if ok {
		detail = "client_id + redirect_uris echoed"
	}
	s.record(ok, label, status, detail, dur)
}

// corsPreflightCheck verifies the CORS preflight that browser MCP clients
// (claude.ai web) send before the real request: OPTIONS must return 2xx
// WITHOUT auth and carry Access-Control-Allow-Origin/-Methods. If RequireBearer
// 401s the preflight or the headers are absent, the browser aborts and the
// connector "can't reach" the server even though non-browser clients work.
func (s *smokeTest) corsPreflightCheck(hc *http.Client, mcpURL string) {
	label := "OPTIONS /mcp — CORS preflight (browser path)"
	start := time.Now()
	req, err := http.NewRequest(http.MethodOptions, mcpURL+"/mcp", nil)
	if err != nil {
		s.record(false, label, 0, err.Error(), time.Since(start))
		return
	}
	req.Header.Set("Origin", "https://claude.ai")
	req.Header.Set("Access-Control-Request-Method", "POST")
	resp, err := hc.Do(req)
	dur := time.Since(start)
	if err != nil {
		s.record(false, label, 0, err.Error(), dur)
		return
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body) //nolint:errcheck
	acao := resp.Header.Get("Access-Control-Allow-Origin")
	acam := resp.Header.Get("Access-Control-Allow-Methods")
	ok := resp.StatusCode >= 200 && resp.StatusCode < 300 && acao != "" && acam != ""
	detail := fmt.Sprintf("status=%d ACAO=%q", resp.StatusCode, truncate(acao, 32))
	if ok {
		detail = "preflight 2xx + Access-Control-Allow-Origin/-Methods"
	}
	s.record(ok, label, resp.StatusCode, detail, dur)
}

// protectedResourceCheck verifies the RFC 9728 metadata document is reachable
// AND well-formed: status 200 and a non-empty authorization_servers array.
// A reverse proxy returning a 200 HTML page would fail the body assertion.
func (s *smokeTest) protectedResourceCheck(hc *http.Client, mcpURL string) {
	label := "GET /.well-known/oauth-protected-resource"
	start := time.Now()
	status, body, err := httpDo(hc, "GET", mcpURL+"/.well-known/oauth-protected-resource", nil, "")
	dur := time.Since(start)
	if err != nil {
		s.record(false, label, 0, err.Error(), dur)
		return
	}
	var doc struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
	}
	jsonErr := json.Unmarshal([]byte(body), &doc)
	ok := status == http.StatusOK && jsonErr == nil && len(doc.AuthorizationServers) > 0
	detail := truncate(body, 80)
	if ok {
		detail = fmt.Sprintf("authorization_servers=%v", doc.AuthorizationServers)
	}
	s.record(ok, label, status, detail, dur)
}

// noTokenChallengeCheck verifies an unauthenticated /mcp request returns 401
// AND a WWW-Authenticate header carrying the resource_metadata pointer — the
// exact mechanism claude.ai uses to discover the authorization server. Status
// alone is insufficient: a proxy stripping the header still yields 401.
func (s *smokeTest) noTokenChallengeCheck(hc *http.Client, mcpURL string) {
	label := "POST /mcp — no token → 401 + resource_metadata"
	start := time.Now()
	req, err := http.NewRequest(http.MethodPost, mcpURL+"/mcp", nil)
	if err != nil {
		s.record(false, label, 0, err.Error(), time.Since(start))
		return
	}
	resp, err := hc.Do(req)
	dur := time.Since(start)
	if err != nil {
		s.record(false, label, 0, err.Error(), dur)
		return
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body) //nolint:errcheck
	wwwAuth := resp.Header.Get("WWW-Authenticate")
	ok := resp.StatusCode == http.StatusUnauthorized && strings.Contains(wwwAuth, "resource_metadata=")
	detail := truncate(wwwAuth, 80)
	if ok {
		detail = "WWW-Authenticate advertises resource_metadata"
	}
	s.record(ok, label, resp.StatusCode, detail, dur)
}

// pkceFlowCheck drives the full auth-code + PKCE flow against the running server
// and returns the issued token (empty string on failure).
func (s *smokeTest) pkceFlowCheck(hc *http.Client, mcpURL string) string {
	label := "PKCE auth-code flow → JWT"
	start := time.Now()

	tok, status, err := mcpPKCEFlow(hc, mcpURL, s.cfg.OAuthPassword)
	dur := time.Since(start)
	if err != nil {
		s.record(false, label, status, err.Error(), dur)
		return ""
	}
	if tok == "" {
		s.record(false, label, status, "no access_token in response", dur)
		return ""
	}
	s.record(true, label, status, "JWT issued", dur)
	return tok
}

// mcpPKCEFlow drives POST /oauth/authorize → parse code → POST /oauth/token.
// Uses a loopback redirect URI so no callback listener is needed.
func mcpPKCEFlow(hc *http.Client, mcpURL, password string) (string, int, error) {
	verifier, challenge := smoketestPKCE()
	redirectURI := "http://localhost:9999/callback" // loopback always allowed; we parse the redirect without listening

	// POST /oauth/authorize — must not follow the redirect.
	noRedirect := &http.Client{
		Timeout: callTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	form := url.Values{
		"redirect_uri":   {redirectURI},
		"state":          {"smoke"},
		"code_challenge": {challenge},
		"password":       {password},
	}
	authReq, err := http.NewRequest(http.MethodPost, mcpURL+"/oauth/authorize",
		strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, fmt.Errorf("build authorize request: %w", err)
	}
	authReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	authResp, err := noRedirect.Do(authReq)
	if err != nil {
		return "", 0, fmt.Errorf("authorize POST: %w", err)
	}
	authResp.Body.Close()
	if authResp.StatusCode != http.StatusFound {
		return "", authResp.StatusCode, fmt.Errorf("authorize: expected 302, got %d", authResp.StatusCode)
	}

	loc, err := url.Parse(authResp.Header.Get("Location"))
	if err != nil {
		return "", authResp.StatusCode, fmt.Errorf("parse redirect location: %w", err)
	}
	code := loc.Query().Get("code")
	if code == "" {
		return "", authResp.StatusCode, fmt.Errorf("no code in redirect location")
	}

	// POST /oauth/token — exchange code + verifier.
	tokenForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {redirectURI},
	}
	tokenReq, err := http.NewRequest(http.MethodPost, mcpURL+"/oauth/token",
		strings.NewReader(tokenForm.Encode()))
	if err != nil {
		return "", 0, fmt.Errorf("build token request: %w", err)
	}
	tokenReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokenResp, err := hc.Do(tokenReq)
	if err != nil {
		return "", 0, fmt.Errorf("token exchange: %w", err)
	}
	defer tokenResp.Body.Close()
	var body map[string]any
	json.NewDecoder(tokenResp.Body).Decode(&body)
	tok, _ := body["access_token"].(string)
	return tok, tokenResp.StatusCode, nil
}

// smoketestPKCE generates a random PKCE verifier + S256 challenge.
func smoketestPKCE() (verifier, challenge string) {
	b := make([]byte, 32)
	rand.Read(b) //nolint:errcheck
	verifier = base64.RawURLEncoding.EncodeToString(b)
	h := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(h[:])
	return
}

// ── Recording helpers ─────────────────────────────────────────────────────────

func (s *smokeTest) record(ok bool, label string, status int, detail string, dur time.Duration) {
	symbol := "✓"
	if !ok {
		symbol = "✗"
		s.failed++
	} else {
		s.passed++
	}

	statusStr := "   "
	if status > 0 {
		statusStr = strconv.Itoa(status)
	}
	durStr := ""
	if dur > 0 {
		durStr = fmtDur(dur)
	}

	fmt.Printf("  %s  %-48s  %s  %s", symbol, label, statusStr, durStr)
	if detail != "" {
		fmt.Printf("  %s", detail)
	}
	fmt.Println()
}

func (s *smokeTest) skipCheck(label, reason string) {
	s.skip++
	fmt.Printf("  -  %-48s  skipped: %s\n", label, reason)
}

// ── HTTP helpers ──────────────────────────────────────────────────────────────

func (s *smokeTest) httpCheck(hc *http.Client, label, method, rawURL string,
	headers map[string]string, body string, wantStatus int) {
	start := time.Now()
	status, respBody, err := httpDo(hc, method, rawURL, headers, body)
	dur := time.Since(start)
	if err != nil {
		s.record(false, label, 0, err.Error(), dur)
		return
	}
	ok := status == wantStatus
	detail := ""
	if !ok {
		detail = truncate(respBody, 80)
	}
	s.record(ok, label, status, detail, dur)
}

func (s *smokeTest) httpCheckNot(hc *http.Client, label, method, rawURL string,
	headers map[string]string, body string, notStatus int) {
	start := time.Now()
	status, respBody, err := httpDo(hc, method, rawURL, headers, body)
	dur := time.Since(start)
	if err != nil {
		s.record(false, label, 0, err.Error(), dur)
		return
	}
	ok := status != notStatus
	detail := ""
	if !ok {
		detail = truncate(respBody, 80)
	}
	s.record(ok, label, status, detail, dur)
}

func httpDo(hc *http.Client, method, rawURL string, headers map[string]string, body string) (int, string, error) {
	var bodyReader io.Reader
	if body != "" {
		bodyReader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, rawURL, bodyReader)
	if err != nil {
		return 0, "", err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), nil
}

// captureWriter records the status code written by an http.Handler under test.
type captureWriter struct {
	status int
	header http.Header
}

func (c *captureWriter) Header() http.Header {
	if c.header == nil {
		c.header = make(http.Header)
	}
	return c.header
}
func (c *captureWriter) Write(b []byte) (int, error) { return len(b), nil }
func (c *captureWriter) WriteHeader(code int)         { c.status = code }

// ── JSON / formatting helpers ─────────────────────────────────────────────────

// firstID extracts the id field from the first element of the named array in JSON.
func firstID(body []byte, arrayKey string) string {
	if body == nil {
		return ""
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil {
		return ""
	}
	raw, ok := envelope[arrayKey]
	if !ok {
		return ""
	}
	var items []struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(raw, &items); err != nil || len(items) == 0 {
		return ""
	}
	return strconv.FormatInt(items[0].ID, 10)
}

// bodyHint returns a short human-readable hint about a JSON response body.
func bodyHint(body []byte) string {
	if len(body) == 0 {
		return "(empty)"
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err == nil {
		for _, key := range []string{"items", "data"} {
			if raw, ok := envelope[key]; ok {
				var arr []json.RawMessage
				if err := json.Unmarshal(raw, &arr); err == nil {
					return fmt.Sprintf("%d items", len(arr))
				}
			}
		}
	}
	preview := strings.ReplaceAll(string(body), "\n", " ")
	return truncate(preview, 80)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func fmtDur(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.1fs", d.Seconds())
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "smoketest: "+format+"\n", args...)
	os.Exit(1)
}
