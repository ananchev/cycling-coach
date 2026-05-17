# MCP Server — Architecture

Implementation-aligned architecture of the cycling-coach MCP server. For
capabilities, configuration, and deployment see
[`README.md`](README.md). For the full design rationale and the work-package
tracker see [`../MCP_SERVER_SPEC.md`](../MCP_SERVER_SPEC.md).

If this document drifts from the code, the code wins.

---

## 1. Topology

```
  ┌──────────────────────────────────────────────────────────┐
  │  MCP Client  (claude.ai / Claude Desktop / Claude Code)  │
  └──────────────────────────┬───────────────────────────────┘
                             │  OAuth 2.1 Bearer + HTTPS
                             ▼
  ┌──────────────────────────────────────────────────────────┐
  │  MCP Server  (mcp-server/  ·  separate Go module)        │
  │  • Streamable HTTP transport  (:8091)                    │
  │  • 10 read-only tools + 4 prompt templates               │
  │  • Embedded OAuth 2.1 authorization server               │
  │  • AppClient: mTLS HTTP proxy → cycling-coach app        │
  └──────────────────────────┬───────────────────────────────┘
                             │  mTLS + HTTPS  (Cloudflare edge)
                             │  GET /api/mcp/v1/*
                             ▼
  ┌──────────────────────────────────────────────────────────┐
  │  cycling-coach app  (separate Go module, port 8080)      │
  │  • 10 read-only /api/mcp/v1/* endpoints                  │
  │  • Protected by Cloudflare mTLS (Layer 1)                │
  │  • Protected by Bearer API key (Layer 2)                 │
  └──────────────────────────────────────────────────────────┘
```

## 2. Thin stateless proxy

The MCP server is a **thin stateless proxy**. It accepts MCP tool calls,
translates each into an HTTP GET against the app's `/api/mcp/v1/*` endpoints,
shapes the JSON for LLM consumption, and streams results back.

It deliberately does **not**:

- hold a database or any persistent state
- parse FIT files or compute ride metrics
- contain coaching/business logic beyond response shaping
- import any Go package from the cycling-coach app

All domain logic lives in the app. The contract between the two is the versioned
`/api/mcp/v1/*` surface, frozen in [`contract/api.md`](contract/api.md) and
documented app-side in [`../docs/mcp-api.md`](../docs/mcp-api.md).

## 3. Request flow

```
MCP tool call
  → tool handler (internal/server.go)
  → AppClient.Get(ctx, "/api/mcp/v1/...")          (internal/appclient.go)
      → mTLS handshake at Cloudflare edge           (Perimeter 2, Layer 1)
      → Authorization: Bearer <MCP_APP_API_KEY>     (Perimeter 2, Layer 2)
  → response shaping for LLM consumption            (internal/shape.go)
  → streamed back over Streamable HTTP transport
```

Every inbound MCP request first passes the `RequireBearer` middleware
(Perimeter 1) before any tool handler runs.

## 4. Security model

Two independent perimeters protect the data. Neither depends on the other.

### Perimeter 1 — MCP clients → MCP server (OAuth 2.1)

Clients must obtain a Bearer token through the embedded OAuth 2.1 authorization
server before any MCP request is accepted.

| Mechanism | Detail |
|-----------|--------|
| Flow | Authorization Code + PKCE (S256). No password grant on the HTTP surface. |
| Discovery | RFC 9728 `GET /.well-known/oauth-protected-resource` advertises the authorization server; 401s carry `WWW-Authenticate: …, resource_metadata="…"`. RFC 8414 `GET /.well-known/oauth-authorization-server` advertises endpoints. This is the chain claude.ai follows. |
| DCR | `POST /register` — Dynamic Client Registration stub (RFC 7591). Fixed `client_id`, but echoes the client's `redirect_uris`/`client_name`/`scope` (RFC 7591 §3.2.1) — claude.ai aborts before `/oauth/authorize` otherwise. Required before first use. |
| CORS | `internal.CORS` wraps the whole mux as the outermost layer: reflects `Origin`, answers `OPTIONS` preflight with `204` *before* `RequireBearer`, exposes `WWW-Authenticate`. claude.ai's web client is browser-based; without this its fetch is blocked and the connector "can't reach" the server. |
| Token lifetime | Configurable via `MCP_OAUTH_TOKEN_TTL` (default `1h`). No refresh tokens — single-user server, re-auth is cheap. |
| Redirect URIs | Loopback URIs (`127.0.0.1`, `localhost`, `::1`, any port) always allowed. HTTPS URIs require exact match via `MCP_OAUTH_ALLOWED_REDIRECTS`. |
| Rate limiting | Per-IP sliding-window limiter (20 req/min) + failed-password lockout (5 failures → 15-min lockout) on all auth endpoints. In-process, no external deps. |
| JWT security | HMAC-SHA256 signed; the `alg` header field is asserted to be `HS256` on every verification — neutralizes `alg:none` and RS↔HS confusion attacks. |

When `MCP_OAUTH_SIGNING_KEY` is unset, `RequireBearer` passes through and the
MCP endpoint is open — **local development only**.

### Perimeter 2 — MCP server → cycling-coach app

| Layer | Mechanism | Where enforced |
|-------|-----------|----------------|
| 1 — mTLS | Client certificate on every TLS handshake | Cloudflare edge — fails before the app sees the request |
| 2 — Bearer | `Authorization: Bearer <MCP_APP_API_KEY>` | App middleware — fails regardless of TLS state |

`MCP_APP_API_KEY` here must equal `MCP_API_KEY` on the app. In local development
both layers can be omitted and a plain HTTPS (or HTTP) client is used.

## 5. Module boundary

The MCP server is its own Go module (`mcp-server/go.mod`) and shares no packages
with the cycling-coach app. `internal/modulecheck_test.go` enforces this — it
fails the build if any cycling-coach import is introduced. The `testdata/`
directory is excluded from that check so local cert fixtures don't trip it.

## 6. Implementation status

All work packages are complete. The MCP server is fully implemented.

| Work package | Scope | Status |
|--------------|-------|--------|
| WP0–WP4 | Module scaffold, mTLS AppClient, OAuth, test client | Done |
| WP5 | OAuth hardening (PKCE-only, DCR, allowlist, rate limit, alg assertion, configurable TTL) | Done |
| WP6 | 10 tools proxy real `AppClient.Get` calls (`internal/tools.go`) | Done |
| WP7 | 4 prompt templates with grounding-tool references (`internal/prompts.go`) | Done |
| WP8 | Deployment (Dockerfile, compose, reverse proxy, RFC 9728 discovery, connector guide) | Done |
| WP9 | Docs reconciliation | Done |

The only remaining action is operator-side and cannot be automated: the live
claude.ai connect. See [`DEPLOYMENT.md`](DEPLOYMENT.md) → "Manual step".
[`../MCP_SERVER_SPEC.md`](../MCP_SERVER_SPEC.md) §13 is the authoritative tracker.

---

## Related docs

| Document | Content |
|----------|---------|
| [`README.md`](README.md) | MCP server capabilities, configuration, deployment |
| [`DEPLOYMENT.md`](DEPLOYMENT.md) | Deploy, reverse proxy, Claude discovery handshake, connector setup, troubleshooting |
| [`contract/api.md`](contract/api.md) | Frozen integration contract — all 10 endpoint shapes, query params, fixtures |
| [`cmd/smoketest/README.md`](cmd/smoketest/README.md) | End-to-end trust-chain smoke test (23 checks) |
| [`../docs/mcp-api.md`](../docs/mcp-api.md) | App-side `/api/mcp/v1/*` endpoint reference |
| [`../MCP_SERVER_SPEC.md`](../MCP_SERVER_SPEC.md) | Full design specification + work-package tracker |
| [`../ARCHITECTURE.md`](../ARCHITECTURE.md) | Main cycling-coach app architecture |
