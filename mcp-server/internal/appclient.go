package internal

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const appClientTimeout = 30 * time.Second

// AppClient is the single outbound HTTP client for the cycling-coach app's
// /api/mcp/v1/* endpoints.
//
// In production it presents a client certificate for mTLS authentication at
// the Cloudflare edge. The app's server certificate is verified against the
// system root CA — no custom CA bundle is needed because the app is
// Cloudflare-fronted and carries a publicly trusted certificate.
type AppClient struct {
	baseURL    string
	httpClient *http.Client
	apiKey     string // sent as "Authorization: Bearer <apiKey>" when non-empty
}

// NewAppClient builds an AppClient from the provided Config.
//
// When AppClientCert and AppClientKey are both set the client presents the
// certificate on every TLS handshake (mTLS). When either is empty a plain
// HTTPS client is created — suitable for local development where no mTLS edge
// is present.
func NewAppClient(cfg *Config) (*AppClient, error) {
	var transport http.RoundTripper
	if cfg.AppClientCert != "" || cfg.AppClientKey != "" {
		cert, err := tls.LoadX509KeyPair(cfg.AppClientCert, cfg.AppClientKey)
		if err != nil {
			return nil, fmt.Errorf("appclient: load client cert: %w", err)
		}
		transport = &http.Transport{
			TLSClientConfig: &tls.Config{
				Certificates: []tls.Certificate{cert},
				// MinVersion guards against downgrade attacks.
				MinVersion: tls.VersionTLS12,
				// Server cert is verified against the system root CA.
				// InsecureSkipVerify is intentionally NOT set.
			},
		}
	}
	hc := &http.Client{Timeout: appClientTimeout}
	if transport != nil {
		hc.Transport = transport
	}
	return &AppClient{
		baseURL:    strings.TrimRight(cfg.AppBaseURL, "/"),
		httpClient: hc,
		apiKey:     cfg.AppAPIKey,
	}, nil
}

// newAppClientWithHTTPClient creates an AppClient with an injected http.Client.
// Used in tests to supply an httptest server client that trusts the test cert.
func newAppClientWithHTTPClient(baseURL string, hc *http.Client) *AppClient {
	return &AppClient{
		baseURL:    strings.TrimRight(baseURL, "/"),
		httpClient: hc,
	}
}

// AppError is returned by Get when the app responds with a non-2xx status code.
type AppError struct {
	StatusCode int
	Body       string
}

func (e *AppError) Error() string {
	return fmt.Sprintf("app returned HTTP %d: %s", e.StatusCode, e.Body)
}

// Get performs GET <baseURL><path> and returns the response body on success.
// Non-2xx responses are returned as *AppError. Network or context errors are
// wrapped and returned as-is.
func (c *AppClient) Get(ctx context.Context, path string) ([]byte, error) {
	return c.do(ctx, http.MethodGet, path, nil)
}

// Put performs PUT <baseURL><path> with the given JSON body and returns the
// response body on success. Used by the prompt write/reset tools. Same error
// mapping as Get — non-2xx responses become *AppError so MapAppError can
// translate them to a structured tool error.
func (c *AppClient) Put(ctx context.Context, path string, jsonBody []byte) ([]byte, error) {
	return c.do(ctx, http.MethodPut, path, jsonBody)
}

// Delete performs DELETE <baseURL><path> with no request body and returns the
// response body on success.
func (c *AppClient) Delete(ctx context.Context, path string) ([]byte, error) {
	return c.do(ctx, http.MethodDelete, path, nil)
}

// do is the shared method/body codepath behind Get/Put/Delete. Extracted so
// each verb's wrapper stays a one-liner and the auth + status + read logic
// only lives in one place.
func (c *AppClient) do(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return nil, fmt.Errorf("appclient: build request: %w", err)
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("appclient: request failed: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("appclient: read body: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &AppError{StatusCode: resp.StatusCode, Body: strings.TrimSpace(string(respBody))}
	}
	return respBody, nil
}

// MapAppError converts a request error into a structured MCP tool error.
//
// Mapping:
//   - *AppError with 400      → ToolError carrying the app's reason (validation
//     failures from the write endpoints land here so
//     Claude can show the operator which checks failed)
//   - *AppError with 403      → ToolError carrying the app's reason (writes
//     disabled / filename not in allowlist)
//   - *AppError with 404      → NotFoundError
//   - *AppError other 4xx/5xx → AppUnavailableError with the status code
//   - network/context error   → AppUnavailableError wrapping the raw error
func MapAppError(err error) (*mcp.CallToolResult, any, error) {
	var appErr *AppError
	if errors.As(err, &appErr) {
		switch appErr.StatusCode {
		case http.StatusBadRequest, http.StatusForbidden, http.StatusConflict:
			// 409 carries the "already exists; pass overwrite=true" message —
			// surface it as a tool error so the agent can confirm with the user.
			return ToolError(extractErrorMessage(appErr.Body))
		case http.StatusNotFound:
			return NotFoundError("resource")
		}
		return AppUnavailableError(fmt.Errorf("HTTP %d", appErr.StatusCode))
	}
	return AppUnavailableError(err)
}

// extractErrorMessage pulls the app's {"error":"..."} payload back out as a
// plain string for the tool error message. Falls back to the raw body when
// the response isn't the expected JSON shape so we never lose context.
func extractErrorMessage(body string) string {
	type errResp struct {
		Error string `json:"error"`
	}
	body = strings.TrimSpace(body)
	if strings.HasPrefix(body, "{") {
		var e errResp
		if err := json.Unmarshal([]byte(body), &e); err == nil && e.Error != "" {
			return e.Error
		}
	}
	if body == "" {
		return "request rejected by app"
	}
	return body
}
