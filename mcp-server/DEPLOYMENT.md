# MCP Server — Deployment & Connecting Claude

How to deploy the cycling-coach MCP server and connect it as a **custom
connector** in Claude (claude.ai, Claude Desktop, Claude Code).

For capabilities/config see [`README.md`](README.md); for internals see
[`ARCHITECTURE.md`](ARCHITECTURE.md).

---

## Manual step

Everything in the MCP server is built, tested, and reconciled in code. **One
action remains that only a human operator can perform** — the live claude.ai
connect. It needs a real claude.ai account and a publicly reachable origin, so
it is intentionally not a code deliverable and not covered by the test suite.

Do this once, in order:

1. **Deploy behind `mcp.<domain>`** — a dedicated public HTTPS origin, exempt
   from the cycling-coach app's Cloudflare mTLS policy (see §2).
2. **Set `MCP_OAUTH_ALLOWED_REDIRECTS=https://claude.ai/api/mcp/auth_callback`**
   (the exact hosted callback; loopback for Claude Code is auto-allowed).
3. **Set `MCP_PUBLIC_URL` to the public origin** (e.g. `https://mcp.<domain>`) —
   it is the OAuth issuer and the RFC 9728 `resource` identifier; a wrong value
   breaks discovery.
4. **Run the smoke test against the deployed origin** (`MCP_SERVER_URL=https://mcp.<domain>`)
   and confirm all 23 checks pass (see §5).
5. **Add the custom connector in Claude** pointing at `MCP_PUBLIC_URL` (see §4).

**Watch-item:** this server issues no refresh tokens (locked decision §5.3.4).
If a future Claude client rejects the connector for advertising no
`refresh_token` grant, that is the documented item to revisit — re-opening it
requires a design review.

The rest of this document is the detailed reference for each step above.

---

## 1. Deploy

### Docker (recommended)

The `mcp-server` service is defined in the root
[`../docker-compose.yml`](../docker-compose.yml):

```sh
docker compose up -d mcp-server          # from the repository root
```

Populate the `mcp-certs` volume with the mTLS client cert/key and create
`mcp-server/.env` from [`.env.example`](.env.example). The full env-var
reference and a production `.env` template are in
[`README.md` → Deployment](README.md#deployment).

### Binary

```sh
go build -o /tmp/mcp-server ./cmd/server
MCP_APP_BASE_URL=… MCP_PUBLIC_URL=… MCP_OAUTH_SIGNING_KEY=… /tmp/mcp-server
```

`MCP_PUBLIC_URL` **must** be the exact public HTTPS origin clients will reach
(it is the OAuth issuer and the RFC 9728 `resource` identifier). A wrong value
breaks discovery.

---

## 2. Reverse proxy

The MCP server is a **separate public origin** from the cycling-coach app and
must **not** sit behind the app's Cloudflare mTLS policy — MCP clients present
an OAuth Bearer token, not a client certificate.

Recommended topology: a dedicated hostname `mcp.<domain>` terminating TLS and
proxying to the container on `:8091`.

Requirements:

| Concern | Requirement |
|---------|-------------|
| TLS | Valid public certificate on `mcp.<domain>`. All OAuth endpoints **must** be HTTPS (loopback is the only non-HTTPS exception, used by Claude Code). |
| mTLS exemption | This origin is **exempt** from the app's Cloudflare client-cert requirement. Do not require a client cert here. |
| Transport | Streamable HTTP. Disable response buffering and proxy read timeouts on `POST /mcp` so streamed responses are not held or cut. |
| Public reachability | Anthropic connects from its cloud (not your browser). The origin must be reachable from the public internet, including the two `/.well-known/*` paths and `/register`, `/oauth/*`, `/mcp`. |
| Path passthrough | Pass the full path and `Authorization` header unchanged. Do not strip `/.well-known/`. |
| CORS / preflight | The server emits CORS headers and answers `OPTIONS` itself (see `internal/cors.go`). The proxy must pass `OPTIONS` through and not strip `Access-Control-*` — claude.ai's web client is browser-based and aborts the connector on a failed preflight. |
| `MCP_PUBLIC_URL` | Set to the externally visible origin (e.g. `https://mcp.example.com`), matching what the proxy serves — used verbatim in issued metadata. |

Rate limiting is already enforced in-process per IP on `/oauth/authorize`,
`/oauth/token`, `/register` (defence-in-depth; independent of any edge limiter).

---

## 3. How Claude connects (the discovery handshake)

Per the MCP authorization spec, a client (claude.ai) discovers and authenticates
in this sequence. The server implements every step:

```
1. Client → POST /mcp  (no token)
2. Server → 401 + WWW-Authenticate: Bearer …, resource_metadata="<pub>/.well-known/oauth-protected-resource"
3. Client → GET /.well-known/oauth-protected-resource        (RFC 9728)
   Server → { resource, authorization_servers:[<pub>], … }
4. Client → GET /.well-known/oauth-authorization-server       (RFC 8414)
   Server → { authorization_endpoint, token_endpoint, registration_endpoint, … }
5. Client → POST /register                                    (RFC 7591 DCR)
   Server → 201 { client_id }
6. Client → GET /oauth/authorize  + PKCE S256 + state + resource
   Server → consent form → 302 to the client's redirect_uri with ?code=…
7. Client → POST /oauth/token  (authorization_code + code_verifier)
   Server → { access_token (HS256 JWT), token_type, expires_in }
8. Client → POST /mcp  Authorization: Bearer <jwt>            → MCP session
```

The client's callback URL is **`https://claude.ai/api/mcp/auth_callback`** for
hosted surfaces (claude.ai, Desktop, mobile, Cowork); Claude Code uses a
loopback redirect.

→ Add the hosted callback to `MCP_OAUTH_ALLOWED_REDIRECTS`:

```env
MCP_OAUTH_ALLOWED_REDIRECTS=https://claude.ai/api/mcp/auth_callback
```

Loopback URIs (`127.0.0.1`/`localhost`/`[::1]`, any port) are always allowed, so
Claude Code needs no allowlist entry.

---

## 4. Add the connector in Claude

### claude.ai / Desktop / mobile

1. **Settings → Connectors** (profile menu → Settings → Connectors).
2. Scroll down → **Add custom connector**.
3. Enter the remote MCP server URL: your `MCP_PUBLIC_URL` (e.g.
   `https://mcp.example.com`). Use the exact origin — include `https://`.
4. Click **Add**. Claude performs steps 1–5 above (DCR + discovery).
5. **Complete authentication**: Claude opens the consent form served by
   `/oauth/authorize`. Enter the `MCP_OAUTH_PASSWORD`. On submit you are
   redirected back and the token is issued.
6. Open a chat → paperclip/attach menu → the 10 tools and 4 prompts appear.
   Optionally restrict tools in the connector settings.

### Claude Code

Add it as a remote MCP server pointed at `MCP_PUBLIC_URL` (or
`http://localhost:8091` for local dev). Claude Code uses a loopback callback —
no allowlist entry required. With `MCP_OAUTH_SIGNING_KEY` unset (local dev) the
Bearer check is bypassed entirely.

---

## 5. Pre-flight verification

Before connecting Claude, prove the trust chain end-to-end with the smoke test
(Section 3 covers the full discovery + PKCE path, 23 checks total):

```sh
MCP_APP_BASE_URL=https://cycling-coach.example.com \
MCP_APP_API_KEY=… MCP_OAUTH_USER=… MCP_OAUTH_PASSWORD=… \
MCP_OAUTH_SIGNING_KEY=… MCP_SERVER_URL=https://mcp.example.com \
  go run ./cmd/smoketest/
```

Manual spot-checks (must all succeed from the public internet):

```sh
# RFC 9728 — must list authorization_servers
curl -s https://mcp.example.com/.well-known/oauth-protected-resource | jq .

# RFC 8414 — must include registration_endpoint, S256
curl -s https://mcp.example.com/.well-known/oauth-authorization-server | jq .

# 401 must carry the discovery pointer
curl -si -X POST https://mcp.example.com/mcp | grep -i www-authenticate
# → WWW-Authenticate: Bearer realm="cycling-coach-mcp", resource_metadata="…/.well-known/oauth-protected-resource"
```

---

## 6. Known deviations & watch-items

These are deliberate, design-reviewed decisions (spec §5.3) — listed so an
operator knows what to expect:

- **No `aud`/`resource` enforcement.** Clients send the RFC 8707 `resource`
  parameter; this single-issuer/single-audience server ignores it and issues
  HS256 JWTs without an `aud` claim (locked decision §5.3.6). The flow still
  completes. Re-opening requires a design review.
- **No refresh tokens.** Access tokens are short-lived (`MCP_OAUTH_TOKEN_TTL`,
  default `1h`); when one expires the client re-runs the auth-code flow.
  Deliberate for a single-user server (§5.3.4). **Watch-item:** if a future
  Claude client refuses a connector that advertises no `refresh_token` grant,
  revisit this decision.
- **DCR is a non-validating stub.** `/register` returns a fixed `client_id`;
  access control is password + PKCE + redirect allowlist, not client identity.
  It does echo the client's `redirect_uris`/`client_name`/`scope` back per
  RFC 7591 §3.2.1 — strict clients (claude.ai) abort before `/oauth/authorize`
  if their callback is not confirmed in the registration response.

---

## 7. Troubleshooting

| Symptom | Likely cause |
|---------|--------------|
| Claude "couldn't connect" immediately after entering the URL | `/.well-known/oauth-protected-resource` not reachable, not HTTPS, `MCP_PUBLIC_URL` ≠ the public origin, **or** the CORS preflight is blocked (proxy strips `Access-Control-*` / answers `OPTIONS /mcp` itself with a non-2xx — the server must answer it) |
| Connects then auth never starts | 401 missing the `resource_metadata` pointer, or `/.well-known/oauth-authorization-server` unreachable |
| Registers (DCR `201`) but never reaches the consent page | Registration response not echoing the client's `redirect_uris` (RFC 7591 §3.2.1) — claude.ai will not call `/oauth/authorize` until its callback is confirmed |
| `/oauth/authorize` → `400 redirect_uri not allowed` | The claude.ai callback is not in `MCP_OAUTH_ALLOWED_REDIRECTS` (exact `https://claude.ai/api/mcp/auth_callback`) |
| Tool calls return `403` (connector otherwise fine) | MCP server reaching the app without the mTLS client cert — `MCP_APP_CLIENT_CERT`/`MCP_APP_CLIENT_KEY` unset/mispathed in the container (Cloudflare mTLS gate on the app blocks it) |
| Tool calls return `401` (connector otherwise fine) | `MCP_APP_API_KEY` unset/wrong in the container — note the MCP server reads `MCP_APP_API_KEY`, **not** the app's `MCP_API_KEY` name; values must be equal |
| Consent form submits but redirect fails | The claude.ai callback is not in `MCP_OAUTH_ALLOWED_REDIRECTS` (must be the exact `https://claude.ai/api/mcp/auth_callback`) |
| Works locally, fails in prod | Origin behind the app's mTLS policy (must be exempt), or proxy buffering/timeouts on `/mcp` |
| Tools return "app unavailable" | MCP server reachable but its mTLS/`MCP_APP_API_KEY` to the cycling-coach app is wrong (Perimeter 2, see ARCHITECTURE §4) |

---

## References

- MCP authorization spec — <https://modelcontextprotocol.io/specification/2025-06-18/basic/authorization>
- Connect to remote MCP servers — <https://modelcontextprotocol.io/docs/develop/connect-remote-servers>
- Claude — building custom connectors — <https://claude.com/docs/connectors/building>
- Claude Help — get started with custom connectors — <https://support.claude.com/en/articles/11175166-get-started-with-custom-connectors-using-remote-mcp>
- RFC 9728 (Protected Resource Metadata), RFC 8414 (AS Metadata), RFC 7591 (DCR), RFC 8707 (Resource Indicators)
