# MCP Server Smoke Test

A diagnostic binary that validates the full MCP server trust chain before going
live with a client (claude.ai, Claude Desktop, Claude Code). Run it after
deploying a new version of the cycling-coach app or after changing the MCP
server configuration.

## What it tests

The smoke test runs three sections in sequence. Each check prints `✓` or `✗`
with HTTP status and timing.

### Section 1 — App connectivity

Creates an `AppClient` (with mTLS and API key if configured) and calls every
`/api/mcp/v1/*` endpoint on the real cycling-coach app. For list endpoints it
automatically chains into a detail call using the first returned ID, so the
full read path is exercised end-to-end.

| Check | Notes |
|-------|-------|
| `GET /api/mcp/v1/profile` | Reads athlete profile markdown |
| `GET /api/mcp/v1/zone-config` | FTP / HR max / zone bounds |
| `GET /api/mcp/v1/block-context?block=current` | Composed coaching context |
| `GET /api/mcp/v1/progress` | KPI snapshot |
| `GET /api/mcp/v1/workouts?limit=5` | Workout list |
| `GET /api/mcp/v1/workouts/{id}` | First workout from list; skips with `list call failed` if the list check itself failed, or `no workouts in database` if the list returned empty |
| `GET /api/mcp/v1/notes?limit=5` | Notes list |
| `GET /api/mcp/v1/body-metrics?limit=5` | Body metrics |
| `GET /api/mcp/v1/reports?limit=5` | Report list |
| `GET /api/mcp/v1/reports/{id}` | First report from list; skips with `list call failed` if the list check itself failed, or `no reports in database` if the list returned empty |

### Section 2 — OAuth in-process

Creates an `OAuthServer` in-process (same config as the running MCP server) and
validates the token lifecycle without any HTTP overhead.

| Check | Notes |
|-------|-------|
| ROPC token issuance (in-process) | Issues a JWT via `IssueROPC` helper — no HTTP surface |
| Valid token passes `RequireBearer` | Inner handler reached |
| Missing token rejected | `401` returned |
| Expired token rejected | `401` returned |
| Wrong-alg token rejected | `401` returned — validates the `alg=HS256` assertion |

Skipped when `MCP_OAUTH_SIGNING_KEY` is not set (local dev mode).

### Section 3 — MCP server end-to-end (opt-in)

Calls the **running** MCP server process over HTTP. Enabled by setting
`MCP_SERVER_URL`. Validates the full auth path including DCR, the real
auth-code + PKCE flow (no HTTP password grant), and MCP endpoint auth.

| Check | Notes |
|-------|-------|
| Protected resource metadata | `GET /.well-known/oauth-protected-resource` returns `200` **and** JSON with a non-empty `authorization_servers` array (RFC 9728 — required for claude.ai AS discovery; body is parsed, not just status) |
| OAuth metadata endpoint | `GET /.well-known/oauth-authorization-server` returns JSON including `registration_endpoint` |
| CORS preflight | `OPTIONS /mcp` (with `Origin`) returns `2xx` **without auth** and carries `Access-Control-Allow-Origin`/`-Methods` — browser clients (claude.ai web) abort the connector without this |
| DCR + redirect_uris echo | `POST /register` returns `201` with a `client_id` **and** echoes the requested `redirect_uris` (RFC 7591 §3.2.1 — claude.ai aborts before `/oauth/authorize` if its callback is not confirmed) |
| Password grant rejected | `POST /oauth/token` with `grant_type=password` must return `400 unsupported_grant_type` |
| PKCE auth-code flow → JWT | `POST /oauth/authorize` → parse code from redirect → `POST /oauth/token` with verifier; JWT issued |
| No token → 401 + discovery pointer | `POST /mcp` without Bearer returns `401` **and** a `WWW-Authenticate` header containing `resource_metadata=` (the pointer claude.ai follows to start discovery; header is asserted, not just status) |
| Valid token → not 401 | `POST /mcp` with PKCE-issued Bearer reaches the MCP handler |

Checks 6–8 are skipped when `MCP_OAUTH_SIGNING_KEY` is not set.

---

## Security model

The `/api/mcp/v1/*` endpoints are protected by two independent layers:

| Layer | Mechanism | Where enforced |
|-------|-----------|----------------|
| 1 — Cloudflare mTLS | Client certificate on every TLS handshake | Edge (Cloudflare) |
| 2 — Static Bearer token | `Authorization: Bearer <key>` on every request | App middleware |

The smoke test validates both. A `403` on Section 1 with a tampered cert
confirms Layer 1 is active. A `401` when `MCP_APP_API_KEY` is wrong (or
absent while `MCP_API_KEY` is set on the app) confirms Layer 2 is active.

The MCP server's OAuth perimeter (Section 3) is separately hardened:
- `redirect_uri` allowlist (loopback always allowed; HTTPS URIs via `MCP_OAUTH_ALLOWED_REDIRECTS`)
- No HTTP password grant (removed; in-process `IssueROPC` used for CLI/test)
- DCR stub so clients like claude.ai can register before first use
- Per-IP rate limiting + failed-password lockout on all auth endpoints
- Explicit `alg=HS256` assertion on every JWT verification

---

## Configuration

All settings are read from environment variables — the same set used by the
MCP server itself.

### Required

| Variable | Example | Description |
|----------|---------|-------------|
| `MCP_APP_BASE_URL` | `https://cycling-coach.example.com` | Base URL of the cycling-coach app |

### mTLS — Layer 1 (production; omit for local dev)

| Variable | Example | Description |
|----------|---------|-------------|
| `MCP_APP_CLIENT_CERT` | `testdata/client.crt` | Path to the mTLS client certificate PEM |
| `MCP_APP_CLIENT_KEY` | `testdata/client.key` | Path to the mTLS client private key PEM |

Place the certificate files in `mcp-server/testdata/` — that directory is
`.gitignore`d for `*.crt`, `*.key`, and `*.pem` so they will not be committed.

### App API key — Layer 2 (production; omit for local dev)

| Variable | Example | Description |
|----------|---------|-------------|
| `MCP_APP_API_KEY` | `$(openssl rand -hex 32)` | Bearer token sent to the app on every request. Must match `MCP_API_KEY` set on the cycling-coach app. |

Both env vars must hold the same value. When `MCP_APP_API_KEY` is set here but
`MCP_API_KEY` is not set on the app (or vice-versa), Section 1 will return
`401` on every endpoint.

### OAuth (MCP server auth)

| Variable | Example | Description |
|----------|---------|-------------|
| `MCP_OAUTH_USER` | `athlete` | OAuth username (must match server config) |
| `MCP_OAUTH_PASSWORD` | `…` | OAuth password |
| `MCP_OAUTH_SIGNING_KEY` | `…` | JWT signing key — any random 32+ byte string |
| `MCP_OAUTH_TOKEN_TTL` | `1h` | Access-token lifetime (Go duration, default `1h`) |
| `MCP_OAUTH_ALLOWED_REDIRECTS` | `https://claude.ai/api/mcp/auth_callback` | Comma-separated exact HTTPS redirect URIs. Loopback URIs (`127.0.0.1`, `localhost`, `::1`) are always allowed regardless of this setting. |

### MCP server end-to-end (opt-in)

| Variable | Example | Description |
|----------|---------|-------------|
| `MCP_SERVER_URL` | `http://localhost:8091` | URL of a running MCP server process. When set, enables Section 3. |

---

## Usage

```sh
# ── Local dev (no mTLS, no API key, no OAuth) ─────────────────────────────────
MCP_APP_BASE_URL=http://localhost:8080 \
  go run ./cmd/smoketest/

# ── Production: mTLS + API key only ──────────────────────────────────────────
MCP_APP_BASE_URL=https://cycling-coach.example.com \
MCP_APP_CLIENT_CERT=testdata/client.crt \
MCP_APP_CLIENT_KEY=testdata/client.key \
MCP_APP_API_KEY=your-api-key \
  go run ./cmd/smoketest/

# ── Full trust chain: mTLS + API key + OAuth + running MCP server ─────────────
MCP_APP_BASE_URL=https://cycling-coach.example.com \
MCP_APP_CLIENT_CERT=testdata/client.crt \
MCP_APP_CLIENT_KEY=testdata/client.key \
MCP_APP_API_KEY=your-api-key \
MCP_OAUTH_USER=athlete \
MCP_OAUTH_PASSWORD=your-password \
MCP_OAUTH_SIGNING_KEY=your-signing-key \
MCP_OAUTH_ALLOWED_REDIRECTS=https://claude.ai/api/mcp/auth_callback \
MCP_SERVER_URL=http://localhost:8091 \
  go run ./cmd/smoketest/
```

Or build the binary first:

```sh
go build -o /tmp/smoketest ./cmd/smoketest/
MCP_APP_BASE_URL=… MCP_APP_API_KEY=… /tmp/smoketest
```

---

## Exit codes

| Code | Meaning |
|------|---------|
| `0` | All executed checks passed |
| `1` | One or more checks failed, or a configuration error occurred |

---

## Example output

```
────────────────────────────────────────────────────────────
  cycling-coach MCP — smoke test
────────────────────────────────────────────────────────────

  [APP CONNECTIVITY]  https://cycling-coach.example.com

  ✓  GET /api/mcp/v1/profile                           200  142ms  {"markdown":"# Athlete Pr…
  ✓  GET /api/mcp/v1/zone-config                       200   88ms  {"ftp_w":270,"hr_max_bpm…
  ✓  GET /api/mcp/v1/block-context?block=current       200  310ms  {"period":{"from":"2026-0…
  ✓  GET /api/mcp/v1/progress                          200  115ms  {"selected_range":{"from"…
  ✓  GET /api/mcp/v1/workouts?limit=5                  200   67ms  5 items
  ✓  GET /api/mcp/v1/workouts/42                       200   91ms  {"id":42,"wahoo_id":"…
  ✓  GET /api/mcp/v1/notes?limit=5                     200   44ms  5 items
  ✓  GET /api/mcp/v1/body-metrics?limit=5              200   38ms  5 items
  ✓  GET /api/mcp/v1/reports?limit=5                   200   29ms  5 items
  ✓  GET /api/mcp/v1/reports/11                        200   61ms  {"id":11,"type":"weekly_r…

  [OAUTH — in-process]

  ✓  POST /oauth/token (ROPC — in-process)             200    0ms  JWT issued
  ✓  RequireBearer — valid token passes                200    0ms
  ✓  RequireBearer — missing token → 401               401    0ms
  ✓  RequireBearer — expired token → 401               401    0ms
  ✓  RequireBearer — wrong alg → 401                   401    0ms

  [MCP SERVER]  http://localhost:8091

  ✓  GET /.well-known/oauth-protected-resource         200    3ms  authorization_servers=[https://mcp.example.com]
  ✓  GET /.well-known/oauth-authorization-server       200    4ms
  ✓  OPTIONS /mcp — CORS preflight (browser path)      204    1ms  preflight 2xx + Access-Control-Allow-Origin/-Methods
  ✓  POST /register (DCR — client_id + redirect_uris)  201    2ms  client_id + redirect_uris echoed
  ✓  POST /oauth/token — password grant → 400          400    1ms
  ✓  PKCE auth-code flow → JWT                         200    6ms  JWT issued
  ✓  POST /mcp — no token → 401 + resource_metadata    401    2ms  WWW-Authenticate advertises resource_metadata
  ✓  POST /mcp — valid token → not 401                 415    8ms

────────────────────────────────────────────────────────────
  23/23 checks passed
────────────────────────────────────────────────────────────
```

**What a bad cert looks like** (Layer 1 active):
```
  ✗  GET /api/mcp/v1/profile          403   50ms  <!DOCTYPE html>…
  ✗  GET /api/mcp/v1/zone-config      403   13ms  <!DOCTYPE html>…
  -  GET /api/mcp/v1/workouts/{id}         skipped: list call failed
```

**What a missing API key looks like** (Layer 2 active):
```
  ✗  GET /api/mcp/v1/profile          401   12ms  {"error":"invalid or missing API key"}
  ✗  GET /api/mcp/v1/zone-config      401    9ms  {"error":"invalid or missing API key"}
  -  GET /api/mcp/v1/workouts/{id}         skipped: list call failed
```

**What a blocked redirect URI looks like** (allowlist active — Section 3 check 6):
```
  ✗  PKCE auth-code flow → JWT             400    3ms  authorize: expected 302, got 400
```

---

## Placing the client certificate

The `testdata/` directory is the conventional location for integration test
fixtures in this module. Put certificate files there:

```
mcp-server/
  testdata/
    client.crt    ← mTLS client certificate  (git-ignored)
    client.key    ← mTLS client private key   (git-ignored)
    .gitignore
```

The `TestModuleBoundary_NoCyclingCoachImport` test in `internal/modulecheck_test.go`
skips the `testdata/` directory, so no files placed there will interfere with
module boundary checks.
