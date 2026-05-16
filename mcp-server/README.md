# cycling-coach MCP server

Read-only [Model Context Protocol](https://modelcontextprotocol.io) server for the
cycling-coach app. Exposes workouts, computed ride metrics, zone config, training block
context, notes, body metrics, training reports, and progress KPIs as MCP tools and
prompts so Claude can ground coaching conversations in real personal data.

Designed to be accessed from claude.ai, Claude Desktop, and Claude Code over any
internet connection. Authentication is OAuth 2.1 Authorization Code + PKCE.

This file covers only the MCP server itself. For the main app documentation see
[`../README.md`](../README.md) and [`../ARCHITECTURE.md`](../ARCHITECTURE.md).

---

## Topology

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

The MCP server is a **thin stateless proxy**: it accepts MCP tool calls, translates
them into HTTP GET requests against the app's `/api/mcp/v1/*` endpoints, shapes the
JSON for LLM consumption, and streams results back. It holds no database, no FIT
parsing logic, and no business logic beyond response shaping.

---

## Security model

Two independent perimeters protect the data.

### Perimeter 1 — MCP clients → MCP server (OAuth 2.1)

Clients must obtain a Bearer token through the embedded OAuth 2.1 server before any
MCP request is accepted.

| Mechanism | Detail |
|-----------|--------|
| Flow | Authorization Code + PKCE (S256). No password grant on the HTTP surface. |
| DCR | `POST /register` — Dynamic Client Registration stub (RFC 7591). Required by claude.ai before first use. |
| Token lifetime | Configurable via `MCP_OAUTH_TOKEN_TTL` (default `1h`). |
| Redirect URIs | Loopback URIs (`127.0.0.1`, `localhost`, `::1`, any port) are always allowed. HTTPS URIs require exact match via `MCP_OAUTH_ALLOWED_REDIRECTS`. |
| Rate limiting | Per-IP sliding-window limiter (20 req/min) + failed-password lockout (5 failures → 15-min lockout) on all auth endpoints. |
| JWT security | HMAC-SHA256 signed; `alg` field asserted to be `HS256` on every verification — prevents alg:none and RS↔HS confusion attacks. |

When `MCP_OAUTH_SIGNING_KEY` is not set the Bearer check is bypassed — suitable for
local development only.

### Perimeter 2 — MCP server → cycling-coach app

| Layer | Mechanism | Where enforced |
|-------|-----------|----------------|
| mTLS | Client certificate on every TLS handshake | Cloudflare edge |
| Bearer | `Authorization: Bearer <MCP_APP_API_KEY>` | App middleware |

Both layers are independent. A misconfigured or missing cert fails at the Cloudflare
edge before the app sees the request. A missing or wrong API key fails in app
middleware regardless of TLS state.

---

## Tool catalog

> **Status: WP6 — tool implementations are stubs.** The tool schemas and input types
> are final. Handlers currently return `"not yet implemented — WP6"`. Each tool will
> be replaced with a real `AppClient.Get` call to the corresponding `/api/mcp/v1/*`
> endpoint in WP6.

| Tool | Description |
|------|-------------|
| `get_athlete_profile` | Returns the athlete's profile as markdown. Primary grounding for climb, equipment, and fitness-level advice. |
| `get_zone_config` | Returns FTP, HR max, and all HR/power zone upper bounds. Use before any power- or HR-zone interpretation. |
| `get_training_block_context` | Returns a full assembled coaching view of the requested training period — the same grounding the report generator uses. Pass `current=true` to get the in-progress block since the last report. |
| `get_progress` | Returns KPIs for the selected period vs the equal-length prior period (aerobic efficiency, TSS, TRIMP, IF, completion rate, weight), plus weekly load series and any saved AI narrative. |
| `list_workouts` | Returns a compact list of workouts in the requested date range with key summary metrics. |
| `get_workout` | Returns full detail for a single workout: aggregates, power/HR zone percentages, cadence bands, zone timeline markdown, and any linked notes. |
| `list_notes` | Returns athlete notes (ride RPE, general notes, body metrics) filtered by date range, type, workout linkage, or text substring. |
| `get_body_metrics` | Returns body metric readings (weight, body fat, muscle mass, body water, BMR) for the requested period, with first-to-last deltas. |
| `list_reports` | Returns a list of training reports and plans with metadata. Default limit 10. |
| `get_report` | Returns the full summary and narrative markdown for a single training report or plan. Lookup by id, by type+week\_start, or by latest\_type. |

All tools accept optional `from`/`to`/`last_days` date range parameters where
relevant. See the tool input type definitions in
[`internal/server.go`](internal/server.go).

---

## Prompt catalog

> **Status: WP7 — prompt implementations are stubs.** The prompt names, descriptions,
> and argument schemas are final. Handlers currently return placeholder text. Each
> prompt will be replaced with real tool pre-pulling and message construction in WP7.

| Prompt | Arguments | Description |
|--------|-----------|-------------|
| `review-recent-training` | `last_days` (optional) | Analyse a recent training block: what went well, what deviated, key metrics, and risks going forward. |
| `plan-outdoor-ride` | `terrain`, `duration_min` (required); `date`, `notes` (optional) | Discuss pacing, fuelling, and climb strategy for an upcoming outdoor ride given the athlete's current fitness. |
| `equipment-advice` | `topic` (required) | Get equipment and gear advice grounded in the athlete's profile, goals, and typical terrain. |
| `explain-workout` | `workout_ref` (required) | Explain the physiology and coaching intent behind a specific workout. |

---

## Configuration

All settings are environment variables. `MCP_APP_BASE_URL` is the only required one.

### MCP server process

| Variable | Default | Description |
|----------|---------|-------------|
| `MCP_APP_BASE_URL` | *(required)* | Base URL of the cycling-coach app, e.g. `https://cycling-coach.example.com` |
| `MCP_HTTP_ADDR` | `:8091` | Listen address for the MCP server HTTP listener |
| `MCP_PUBLIC_URL` | `http://localhost:8091` | Publicly reachable URL of this MCP server — used as the OAuth issuer in metadata |
| `MCP_DEFAULT_WINDOW_DAYS` | `28` | Default lookback window in days when no date range is given to a tool |
| `MCP_MAX_ROWS` | `200` | Hard row cap on list tool results |
| `MCP_BLOCK_CONTEXT_MAX_CHARS` | `60000` | Character cap on assembled coaching markdown returned by `get_training_block_context` |

### App connectivity — Layer 2 Bearer (production)

| Variable | Default | Description |
|----------|---------|-------------|
| `MCP_APP_API_KEY` | *(empty)* | Bearer token sent to the app on every request. Must match `MCP_API_KEY` set on the cycling-coach app. When empty, no Authorization header is sent. |

### App connectivity — mTLS (production)

| Variable | Default | Description |
|----------|---------|-------------|
| `MCP_APP_CLIENT_CERT` | *(empty)* | Path to the mTLS client certificate PEM file |
| `MCP_APP_CLIENT_KEY` | *(empty)* | Path to the mTLS client private key PEM file |

When both are set, the client presents the certificate on every TLS handshake. When
either is empty a plain HTTPS client is used — suitable for local development.

In Docker deployment, set these to paths inside the `mcp-certs` volume (e.g.
`/app/certs/client.crt`). For local development, `testdata/` is `.gitignore`d for
`*.crt`, `*.key`, and `*.pem` and can be used as a convenient local path.

### OAuth (MCP client authentication)

| Variable | Default | Description |
|----------|---------|-------------|
| `MCP_OAUTH_USER` | *(empty)* | OAuth username accepted by the authorization server |
| `MCP_OAUTH_PASSWORD` | *(empty)* | OAuth password accepted by the authorization server |
| `MCP_OAUTH_SIGNING_KEY` | *(empty)* | HMAC-SHA256 JWT signing key — any random 32+ byte hex or base64 string. **When empty, OAuth is disabled and the Bearer check is bypassed.** |
| `MCP_OAUTH_TOKEN_TTL` | `1h` | Access-token lifetime (Go duration string, e.g. `1h`, `30m`) |
| `MCP_OAUTH_ALLOWED_REDIRECTS` | *(empty)* | Comma-separated exact HTTPS redirect URIs. Loopback URIs are always allowed regardless of this setting. Example: `https://claude.ai/api/mcp/auth_callback` |

---

## Deployment

### Docker

The MCP server ships as a separate container. A `Dockerfile` is provided in this
directory. Add the service to the root `docker-compose.yml` alongside the
cycling-coach app.

**Build and run:**

```sh
# From the repository root
docker compose up -d mcp-server
```

**docker-compose service definition** (already present in `../docker-compose.yml`):

```yaml
mcp-server:
  build:
    context: ./mcp-server
  container_name: mcp-server
  restart: unless-stopped
  ports:
    - "8091:8091"
  volumes:
    - mcp-certs:/app/certs:ro
  env_file:
    - mcp-server/.env
```

The `mcp-certs` named volume holds the mTLS client certificate and key. Populate it
once with the cert files — Docker will persist them across container restarts:

```sh
# Copy cert files into the named volume (one-time setup)
docker run --rm -v mcp-certs:/certs -v /path/to/local/certs:/src alpine \
  sh -c "cp /src/client.crt /src/client.key /certs/"
```

Create `mcp-server/.env` from the configuration table above. For production, set:

```env
MCP_APP_BASE_URL=https://cycling-coach.example.com
MCP_APP_CLIENT_CERT=/app/certs/client.crt
MCP_APP_CLIENT_KEY=/app/certs/client.key
MCP_APP_API_KEY=<your-api-key>
MCP_HTTP_ADDR=:8091
MCP_PUBLIC_URL=https://mcp.cycling-coach.example.com
MCP_OAUTH_USER=<username>
MCP_OAUTH_PASSWORD=<password>
MCP_OAUTH_SIGNING_KEY=<random-64-hex-chars>
MCP_OAUTH_TOKEN_TTL=1h
MCP_OAUTH_ALLOWED_REDIRECTS=https://claude.ai/api/mcp/auth_callback
```

### Binary

```sh
cd mcp-server
go build -o /tmp/mcp-server ./cmd/server
MCP_APP_BASE_URL=https://cycling-coach.example.com \
MCP_OAUTH_SIGNING_KEY=<key> \
  /tmp/mcp-server
```

### Local development

Use the provided `run-server.sh` as a template. For local dev with a locally running
cycling-coach app and no mTLS:

```sh
MCP_APP_BASE_URL=http://localhost:8080 \
MCP_HTTP_ADDR=:8091 \
MCP_PUBLIC_URL=http://localhost:8091 \
  go run ./cmd/server/
```

OAuth is disabled when `MCP_OAUTH_SIGNING_KEY` is unset — any MCP client connects
without authentication.

---

## Development

### Tests

```sh
cd mcp-server
go test ./...
```

Coverage:

- `internal/` — OAuth server (token issuance, PKCE flow, Bearer validation, alg assertion, rate limiting), AppClient (mTLS, Bearer header, error mapping)
- Module boundary check — verifies the MCP server imports nothing from the cycling-coach app

### Smoke test

A diagnostic binary exercises the full trust chain against a running server:

```sh
# Section 1: app connectivity (calls all /api/mcp/v1/* endpoints)
# Section 2: OAuth in-process (token issuance, Bearer validation)
# Section 3: MCP server end-to-end (DCR, PKCE flow, auth gates)
MCP_APP_BASE_URL=https://cycling-coach.example.com \
MCP_APP_API_KEY=<key> \
MCP_OAUTH_USER=<user> \
MCP_OAUTH_PASSWORD=<pass> \
MCP_OAUTH_SIGNING_KEY=<key> \
MCP_SERVER_URL=http://localhost:8091 \
  go run ./cmd/smoketest/
```

See [`cmd/smoketest/README.md`](cmd/smoketest/README.md) for the full option
reference, all 21 checks, and failure-mode examples.

---

## Related docs

| Document | Content |
|----------|---------|
| [`cmd/smoketest/README.md`](cmd/smoketest/README.md) | Full smoke test reference — all 21 checks, env vars, failure-mode examples |
| [`contract/api.md`](contract/api.md) | Frozen integration contract for all 10 `/api/mcp/v1/*` endpoints — shapes, query params, fixtures |
| [`../docs/mcp-api.md`](../docs/mcp-api.md) | App-side documentation of the `/api/mcp/v1/*` endpoints |
| [`../README.md`](../README.md) | Main cycling-coach app overview |
| [`../ARCHITECTURE.md`](../ARCHITECTURE.md) | Implementation-aligned architecture reference |
| [`../MCP_SERVER_SPEC.md`](../MCP_SERVER_SPEC.md) | Full design specification and work package tracker |
