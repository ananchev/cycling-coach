# MCP Server — Design Specification

> **Status:** Implemented. WP0–WP9 complete (see §13).
> Per the repo ground rule: the code wins — this document now reflects the
> shipped implementation. The one remaining action is operator-side and cannot
> be automated: the live claude.ai connect (see `mcp-server/DEPLOYMENT.md` →
> "Manual step"). Open watch-item: revisit refresh tokens only if a Claude
> client rejects the connector for advertising no `refresh_token` grant (§5.3.4).

---

## 1. Goal

Let the athlete have an open-ended chat with Claude (ideally from claude.ai,
but from any MCP-capable client) grounded in their real cycling-coach data:
workouts, computed ride metrics, zone distributions, subjective notes, body
metrics, training reports/plans, progress KPIs, and the athlete profile.

Target conversation styles the design must serve:

- "How is my progress trending over the last 8 weeks?"
- "Given my current shape, how should I pace a long outdoor climb?"
- "Was last week's block consistent with the plan? What should change?"
- "What gearing / equipment makes sense for my goals and terrain?"
- "Explain what happened physiologically in this specific ride."

These are conversational and opinion-seeking. The server must expose both
**rich composed context** (so Claude can ground opinions) and **granular
drill-down** (so Claude can answer specific questions).

---

## 2. Locked Decisions

The following are settled and must not be re-opened without a full design
review.

1. **Standalone separate module.** The MCP server lives in `mcp-server/` as
   its own Go module (`mcp-server/go.mod`). It shares no Go packages with the
   cycling-coach app.
2. **Thin stateless proxy.** The MCP server is a thin HTTP proxy: it calls the
   app's `/api/mcp/v1/*` endpoints and reformats responses for LLM consumption.
   No SQLite access, no FIT parsing, no business logic beyond response shaping.
3. **App gains a read-only JSON API.** The cycling-coach app gains 10 new
   `/api/mcp/v1/*` read-only endpoints that serve LLM-shaped JSON. These
   endpoints are the only coupling between app and MCP server.
4. **Versioned contract.** The `/api/mcp/v1/` prefix is a versioned contract.
   Breaking changes require a new version prefix.
5. **mTLS app authentication.** The MCP server authenticates to the app's
   Cloudflare edge using a client certificate (mTLS). In local development,
   no cert is required and a plain HTTPS client is used.
6. **OAuth 2.1 client authentication.** Clients (claude.ai, Claude Desktop,
   Claude Code) authenticate to the MCP server using OAuth 2.1. A minimal
   embedded authorization server handles token issuance; `MCP_PUBLIC_URL`
   is the OAuth issuer URL. *(WP5)*
7. **Streamable HTTP transport only.** No stdio. Remote-first design.
   `mcp.NewStreamableHTTPHandler` from the official SDK.
8. **Tools + prompts only.** No MCP resources. 10 tools + 4 prompt templates.
9. **Single all-in deliverable per WP.** Each work package ships as a
   complete, buildable, tested increment. No partial states checked in.
10. **10 tools + 4 prompts — catalog is fixed.** Additions require a design
    review.

---

## 3. Topology

```
  ┌──────────────────────────────────────────────────────────┐
  │  MCP Client  (claude.ai / Claude Desktop / Claude Code)  │
  └──────────────────────────┬───────────────────────────────┘
                             │  OAuth 2.1 Bearer + HTTPS
                             ▼
  ┌──────────────────────────────────────────────────────────┐
  │  MCP Server  (mcp-server/  ·  separate Go module)        │
  │  • Streamable HTTP transport (port 8091)                 │
  │  • 10 tools + 4 prompts                                  │
  │  • Embedded OAuth 2.1 authorization server               │
  │  • AppClient: mTLS HTTP client → cycling-coach app       │
  └──────────────────────────┬───────────────────────────────┘
                             │  mTLS + HTTPS
                             │  GET /api/mcp/v1/*
                             ▼
  ┌──────────────────────────────────────────────────────────┐
  │  cycling-coach app  (existing Go module)                 │
  │  • 10 new read-only /api/mcp/v1/* endpoints              │
  │  • Protected by Cloudflare mTLS client-cert policy       │
  └──────────────────────────┬───────────────────────────────┘
                             │
                             ▼
                          SQLite DB (owned and migrated by the app)
```

### 3.1 Standalone Module & Decoupling

The `mcp-server/` directory is an independent Go module. The only coupling to
the cycling-coach app is the HTTP+JSON contract at `/api/mcp/v1/*`. This means:

- The MCP server can be deployed, restarted, and updated independently.
- No `import "cycling-coach/internal/..."` anywhere under `mcp-server/`.
- Module boundary is enforced at test time by
  `TestModuleBoundary_NoCyclingCoachImport` (uses `go/parser`; skips the
  `contract/` directory which may hold shared JSON schema files).
- `TestModuleBoundary_GoModHasNoCyclingCoachDep` additionally asserts
  `mcp-server/go.mod` contains no `cycling-coach` dependency.

---

## 4. New Read-only App API

The cycling-coach app gains these 10 endpoints under `/api/mcp/v1/`. All are
`GET`, all return JSON, all are mTLS-protected at the Cloudflare edge (no cert
needed in local dev). Implemented in `internal/web/mcp.go`.

| # | Path | Description |
|---|------|-------------|
| 1 | `GET /api/mcp/v1/profile` | Athlete profile markdown |
| 2 | `GET /api/mcp/v1/zone-config` | FTP watts, HR max, HR zone bounds, power zone bounds |
| 3 | `GET /api/mcp/v1/block-context` | Composed coaching context for a date window |
| 4 | `GET /api/mcp/v1/progress` | Progress KPIs: selected vs. prior window, weekly load, saved narrative |
| 5 | `GET /api/mcp/v1/workouts` | Workout list with metrics (filterable) |
| 6 | `GET /api/mcp/v1/workouts/{id}` | Single workout detail with zone breakdown |
| 7 | `GET /api/mcp/v1/notes` | Notes list (filterable by date / type / workout) |
| 8 | `GET /api/mcp/v1/body-metrics` | Body metric rows (Wyze-dedup aware) with first→last deltas |
| 9 | `GET /api/mcp/v1/reports` | Report/plan list |
| 10 | `GET /api/mcp/v1/reports/{id}` | Single report/plan detail |

### 4.1 Excluded Columns

The following are **never** included in any `/api/mcp/v1/*` response DTO:

- `system_prompt`, `user_prompt` — bulky prompt blobs; not LLM-grounding content
- `full_html` — rendered HTML; narrative markdown is served instead
- `raw_payload_json` — third-party webhook payloads; may carry account identifiers
- `access_token`, `refresh_token` — OAuth credentials

### 4.2 Budget Defaults

| App env var | Default | Meaning |
|-------------|---------|---------|
| `MCP_DEFAULT_WINDOW_DAYS` | `28` | Default date window when no range is given |
| `MCP_MAX_ROWS` | `200` | Hard row cap for all list endpoints |
| `MCP_BLOCK_CONTEXT_MAX_CHARS` | `60000` | Character cap on block-context response |

### 4.3 Query Parameters (list endpoints)

All list endpoints accept:

- `from` / `to` — `YYYY-MM-DD` date range (inclusive)
- `last_days` — integer; computes `from = today − last_days`, `to = today`
- `limit` — integer; capped at `MCP_MAX_ROWS`

If none given, defaults to the `MCP_DEFAULT_WINDOW_DAYS` window.

**Truncation pattern.** Handlers fetch `limit+1` rows, check `len > limit`,
slice to `limit`, and set `truncated: true` plus a `truncation_hint` string
advising the client to narrow the date range.

### 4.4 block-context special parameter

`GET /api/mcp/v1/block-context` additionally accepts `block=current`.

When `block=current`:
- Calls `storage.GetLatestReport(ReportTypeWeeklyReport)` to find the most
  recent weekly report.
- Sets `from = week_end + 1 day`, `to = today`.
- Falls back to `MCP_DEFAULT_WINDOW_DAYS` window if no report exists.

This correctly handles training blocks that are not aligned to Mon–Sun weeks:
the inferred window always starts from the day after the last closed block,
regardless of day-of-week.

When `from`/`to` are supplied directly, they are used as-is with no block
inference — the caller controls the exact window.

### 4.5 Implementation Detail (app side)

Key storage helpers added to support these endpoints:

- `storage.WorkoutFilter` + `storage.ListWorkoutsForMCP(db, f, limit)` —
  filterable workout list with optional `wahoo_id` and type filters.
- `storage.NoteFilter` + `storage.ListNotesFiltered(db, f, limit)` —
  filterable note list.
- `storage.ReportWithDelivery.HasNarrative bool` — added to the struct;
  SQL `CASE WHEN narrative_text IS NOT NULL AND narrative_text != '' THEN 1 ELSE 0 END`.

Data sources per handler:

| Endpoint | Primary source |
|----------|---------------|
| `/profile` | `os.ReadFile(profilePath)` |
| `/zone-config` | `analysis.LoadZoneConfig(db)` |
| `/block-context` | `reporting.AssembleInput` + `reporting.BuildPrompt`; 60 k char cap |
| `/progress` | `storage.BuildProgressSnapshot` + `storage.GetProgressAnalysis` |
| `/workouts` | `storage.ListWorkoutsForMCP` |
| `/workouts/{id}` | `storage.GetWorkoutWithMetricsByID` + `storage.GetRideMetrics` + `reporting.FormatWorkoutZoneDetail` |
| `/notes` | `storage.ListNotesFiltered` |
| `/body-metrics` | `storage.ListBodyMetrics` (Wyze-dedup aware) |
| `/reports` | `storage.ListReportsWithDelivery` |
| `/reports/{id}` | `storage.GetReportByID` |

---

## 5. MCP Server

### 5.1 Layout

```text
mcp-server/
  cmd/server/main.go          entrypoint: LoadConfig → NewAppClient → NewServer → serve
  internal/
    config.go                 Config struct + LoadConfig (env)
    server.go                 NewServer: mcp.Server, register 10 tools + 4 prompts
    shape.go                  ToolError / AppUnavailableError / NotFoundError helpers
    appclient.go              AppClient: mTLS HTTP client for /api/mcp/v1/*
    appclient_test.go         AppClient construction + Get + MapAppError tests
    modulecheck_test.go       module boundary tests (go/parser based)
  go.mod                      module mcp-server; go 1.25.0
  go.sum
```

### 5.2 SDK

`github.com/modelcontextprotocol/go-sdk` v1.6.0. Requires Go 1.25.0 (separate
`go.mod` from the app's Go 1.24).

Key API surface used:

```go
// Typed tool registration
mcp.AddTool[In, Out any](server *mcp.Server, tool *mcp.Tool, handler ToolHandlerFor[In, Out])
// Handler signature
type ToolHandlerFor[In, Out any] func(context.Context, *mcp.CallToolRequest, In) (*mcp.CallToolResult, Out, error)
// HTTP transport
mcp.NewStreamableHTTPHandler(serverFn func(*http.Request) *mcp.Server, opts *StreamableHTTPHandlerOptions) http.Handler
// Prompt registration
mcp.AddPrompt(server, prompt, handler)
// Role is type string — no exported constants; use string literal "user"
```

### 5.3 OAuth 2.1 (WP5 — done)

The MCP server embeds a minimal OAuth 2.1 authorization server. Clients
(claude.ai, Claude Desktop, Claude Code) reach it from any internet address,
so it is treated as an internet-exposed perimeter — the OAuth password is
effectively the entire access-control boundary for the MCP tool surface.

Endpoints:

- `GET  {MCP_PUBLIC_URL}/.well-known/oauth-authorization-server` — RFC 8414 metadata
- `POST {MCP_PUBLIC_URL}/register` — RFC 7591 Dynamic Client Registration (minimal stub)
- `GET  {MCP_PUBLIC_URL}/oauth/authorize` — authorization endpoint (password-gated consent form)
- `POST {MCP_PUBLIC_URL}/oauth/authorize` — consent submission
- `POST {MCP_PUBLIC_URL}/oauth/token` — token endpoint

**Baseline (implemented in `internal/oauth.go`):**

- Authorization Code + PKCE (S256); single-use 5-minute codes
- HS256 JWT access tokens signed with `MCP_OAUTH_SIGNING_KEY`; no external JWT dependency
- `RequireBearer` middleware validates the Bearer token before any MCP dispatch
- Local-dev passthrough when `MCP_OAUTH_SIGNING_KEY` is empty
- In-process `IssueROPC` helper for the smoke test (no HTTP surface)

**Hardening (done):**

1. **redirect_uri allowlist (loopback-aware).** `/oauth/authorize` rejects any
   `redirect_uri` not on the allowlist. Allowed = exact match against
   `MCP_OAUTH_ALLOWED_REDIRECTS` (comma-separated HTTPS URIs) **plus** any
   loopback URI (`http`, host `127.0.0.1` / `localhost` / `[::1]`, any port)
   per RFC 8252. Closes the phishing / code-interception vector that PKCE
   alone does not cover (attacker-initiated flow with an attacker-chosen
   challenge).
2. **No HTTP password grant.** `grant_type=password` is removed from the HTTP
   token endpoint; `authorization_code` is the only HTTP grant, so advertised
   metadata matches reality. The smoke test obtains tokens via in-process
   `IssueROPC` (Section 2) and by driving the real auth-code + PKCE flow
   programmatically (Section 3).
3. **Minimal Dynamic Client Registration.** `POST /register` accepts an
   RFC 7591 request and returns a fixed `client_id` (no persistent registry;
   tokens are not client-scoped — single-tenant). `registration_endpoint` is
   advertised in metadata so claude.ai's connector can complete its handshake.
   `client_id` is accepted but not validated for access control (password +
   PKCE + redirect allowlist are the controls). The response **does** echo the
   client's `redirect_uris`/`client_name`/`scope` per RFC 7591 §3.2.1 — verified
   against real claude.ai (WP10): without the echo the connector aborts before
   `/oauth/authorize`, so this was indeed a connectivity blocker, not just
   hardening.
4. **Configurable token TTL.** Access-token lifetime is `MCP_OAUTH_TOKEN_TTL`
   (Go duration, default `1h`). No refresh tokens — deliberately out of scope
   for a single-user server (avoids rotation / reuse-detection / revocation
   state). Revisit only if claude.ai requires a `refresh_token` grant to
   function (verify at WP8).
5. **In-process rate limiting + failed-attempt backoff.** Per-IP limiter on
   `/oauth/authorize`, `/oauth/token`, and `/register`, plus exponential
   backoff / lockout on repeated bad-password submissions. Independent of the
   Cloudflare edge (defence-in-depth — same rationale as §10 Layer 2).
6. **Explicit `alg` assertion.** `verifyJWT` already recomputes HS256 with the
   server key regardless of the token's declared `alg` (so `alg:none` and
   RS↔HS confusion are de-facto neutralised); it will additionally reject any
   token whose header `alg` ≠ `HS256`. `iss` / `aud` enforcement is documented
   as accepted low-risk for this single-issuer / single-audience deployment
   and is intentionally **not** added.

### 5.4 AppClient (mTLS HTTP client)

Implemented in `mcp-server/internal/appclient.go`:

```go
type AppClient struct {
    baseURL    string
    httpClient *http.Client
}

// NewAppClient: loads cert+key when both env vars are set; plain HTTPS otherwise.
// TLS MinVersion: TLS 1.2. Server cert verified via system root CA.
func NewAppClient(cfg *Config) (*AppClient, error)

// Get: GET {baseURL}{path}; returns body on 2xx or *AppError on non-2xx.
func (c *AppClient) Get(ctx context.Context, path string) ([]byte, error)

type AppError struct { StatusCode int; Body string }

// MapAppError: *AppError 404 → NotFoundError("resource")
//              *AppError other → AppUnavailableError(fmt.Errorf("HTTP %d", code))
//              network/context error → AppUnavailableError(err)
func MapAppError(err error) (*mcp.CallToolResult, any, error)
```

### 5.5 Config (env vars)

| Env var | Config field | Default | Notes |
|---------|-------------|---------|-------|
| `MCP_HTTP_ADDR` | `HTTPAddr` | `:8091` | Listen address |
| `MCP_PUBLIC_URL` | `PublicURL` | `http://localhost:8091` | OAuth issuer URL |
| `MCP_APP_BASE_URL` | `AppBaseURL` | — | **Required.** App's base URL (no trailing slash) |
| `MCP_APP_CLIENT_CERT` | `AppClientCert` | `""` | Path to mTLS client cert PEM |
| `MCP_APP_CLIENT_KEY` | `AppClientKey` | `""` | Path to mTLS client key PEM |
| `MCP_APP_API_KEY` | `AppAPIKey` | `""` | Bearer token sent to app (must match `MCP_API_KEY` on the app) |
| `MCP_OAUTH_USER` | `OAuthUser` | `""` | OAuth resource owner username |
| `MCP_OAUTH_PASSWORD` | `OAuthPassword` | `""` | OAuth resource owner password |
| `MCP_OAUTH_SIGNING_KEY` | `OAuthSigningKey` | `""` | JWT signing key (HS256); empty → local-dev passthrough |
| `MCP_OAUTH_TOKEN_TTL` | `OAuthTokenTTL` | `1h` | Access-token lifetime (Go duration) *(WP5 hardening)* |
| `MCP_OAUTH_ALLOWED_REDIRECTS` | `OAuthAllowedRedirects` | `""` | Comma-separated exact HTTPS redirect URIs; loopback always allowed *(WP5 hardening)* |
| `MCP_DEFAULT_WINDOW_DAYS` | `DefaultWindowDays` | `28` | Default date window |
| `MCP_MAX_ROWS` | `MaxRows` | `200` | List row cap |
| `MCP_BLOCK_CONTEXT_MAX_CHARS` | `BlockContextMaxChars` | `60000` | Block-context char cap |

`LoadConfig` returns an error if `AppBaseURL` is empty. All other fields have
safe defaults.

---

## 6. Tool Catalog

10 tools total. All input structs use pointer fields (all optional at the Go
level; semantic requirements are validated in handlers). All date params are
`YYYY-MM-DD` strings.

### Grounding tools

**`get_athlete_profile`** — Input: none.
Output: `{ markdown: string }` — raw profile (goals, constraints, zone
interpretation, training philosophy, current phase, milestones).
App endpoint: `GET /api/mcp/v1/profile`.
The single most important grounding context for opinion/advice conversations.

**`get_zone_config`** — Input: none.
Output: `{ ftp_w, hr_max_bpm, hr_zone_bounds[], power_zone_bounds[] }`.
App endpoint: `GET /api/mcp/v1/zone-config`.
Lets Claude correctly interpret zone percentages and give pacing advice.

### Composed tools (primary for free-form chat)

**`get_training_block_context`**
Input: `{ from?, to?, last_days?, block? }`.
`block=current` infers the window from `latest_weekly_report.week_end + 1 day`
to today (safe for non-Mon–Sun block boundaries).
Output: markdown — profile excerpt, rides summary table, per-ride zone detail,
notes, body metrics for the window. Capped at `MCP_BLOCK_CONTEXT_MAX_CHARS`;
sets `truncated_chars: int` when capped.
App endpoint: `GET /api/mcp/v1/block-context`.
The default tool Claude should reach for when discussing shape, planning,
block quality, or climb strategy.

**`get_progress`**
Input: `{ from?, aerobic_only_ef? (default true) }`.
Output: `{ selected_range, prior_range, kpis[], weekly_load[], saved_narrative? }`.
App endpoint: `GET /api/mcp/v1/progress`.
Grounds "how am I trending" with computed KPIs (aerobic EF, decoupling,
TSS, TRIMP, avg IF, completion rate, weight) + saved AI interpretation.

### Granular drill-down tools

**`list_workouts`**
Input: `{ from?, to?, last_days?, type?, limit? }`.
Output: compact rows — `date, type, duration_min, avg_power_w, np_w,
intensity_factor, vi, avg_hr, tss, processed`.
App endpoint: `GET /api/mcp/v1/workouts`.

**`get_workout`**
Input: `{ id? | wahoo_id? }` (exactly one required in handler logic).
Output: full detail — aggregates, power/HR zone %s, cadence bands, formatted
zone timelines, linked notes.
App endpoint: `GET /api/mcp/v1/workouts/{id}`.

**`get_workout_timeseries`** — **OUT OF SCOPE / NOT IMPLEMENTED** (see §14).
Deliberately excluded from the locked 10-tool catalog; neither the tool nor its
app endpoint exists. Documented here only as a future-design sketch.
Input: `{ id? | wahoo_id?, bucket_seconds? (default 60, min 10), fields? }`.
Output: downsampled series capped at 500 points, summary stats per field.
App endpoint: `GET /api/mcp/v1/workouts/{id}/timeseries` *(would need to be added)*.
Never return raw per-second data; always bucket/downsample.

**`list_notes`**
Input: `{ from?, to?, last_days?, type?, workout_id?, query?, limit? }`.
`query` = case-insensitive substring filter on note text.
Output: `[{ timestamp, type, rpe?, text?, body_metric_fields?, workout_id? }]`.
App endpoint: `GET /api/mcp/v1/notes`.

**`get_body_metrics`**
Input: `{ from?, to?, last_days?, limit? }`.
Output: `[{ date, weight_kg?, body_fat_pct?, muscle_mass_kg?, body_water_pct?,
bmr_kcal? }]` + first→last deltas for each metric.
App endpoint: `GET /api/mcp/v1/body-metrics`.
Wyze-conflict/dedup-aware (uses `storage.ListBodyMetrics`).

**`list_reports`**
Input: `{ type? (weekly_report|weekly_plan|all), limit? (default 10) }`.
Output: `[{ id, type, week_start, week_end, created_at, has_narrative,
delivery_status? }]`.
App endpoint: `GET /api/mcp/v1/reports`.

**`get_report`**
Input: `{ id? | (type & week_start)? | latest_type? }`.
Output: `{ id, type, week_start, week_end, summary_markdown, narrative_markdown }`.
App endpoint: `GET /api/mcp/v1/reports/{id}`.
Default returns markdown only. `full_html` and stored prompts are excluded (§8).

---

## 7. Prompt Templates

4 prompts. Each pre-pulls grounding context via tool calls so the conversation
starts informed. Handlers use `Role: "user"` (SDK `Role` is `type string`;
no exported constants — use string literal directly).

**`review_recent_training`**
Params: `last_days` (default 28).
Grounding: `get_training_block_context` + `get_progress`.
Opens: block analysis, consistency vs. plan, risks, recommendations.

**`plan_outdoor_ride`**
Params: `terrain`, `duration_min`, `date`, `notes`.
Grounding: `get_athlete_profile` + `get_zone_config` + `get_progress`.
Opens: pacing / fueling / climb strategy grounded in current fitness.

**`equipment_advice`**
Params: `topic`.
Grounding: `get_athlete_profile`.
Opens: gear / buying discussion grounded in rider stats, goals, terrain.

**`explain_workout`**
Params: `workout_id`.
Grounding: `get_workout`.
Opens: physiology explanation of the specific ride.

---

## 7a. Prompt-Mutation Tools (opt-in)

When `MCP_PROMPT_WRITES_ENABLED=true` the server registers three additional
tools. They share a two-step preview→update flow plus a one-shot reset.
Defence-in-depth lives at four layers — the tool isn't even registered when
the toggle is off, the app independently gates writes with
`MCP_PROMPT_WRITES_ENABLED` + `MCP_WRITABLE_PROMPTS`, the preview token binds
filename + body hash, and the loader's validator (length floor, declared vars
present, no unknown vars, required markers for the long templates) runs on
every write.

**`preview_prompt_change`** — read-only.
Params: `filename`, `new_body`.
Returns: current body (from `GET /api/prompts`), proposed body, sha256, any
validation errors, single-use confirm token + expiry. Token TTL =
`MCP_PROMPT_PREVIEW_TTL` (default 5m). Annotations:
`readOnlyHint:true`, `idempotentHint:true`.

**`update_prompt`** — destructive.
Params: `filename`, `new_body`, `confirm_token`.
Validates the token (filename + sha256(new_body) must match the value that
was issued, and the token must not be expired or already consumed), then
proxies `PUT /api/mcp/v1/prompts/{filename}` with `{"body": new_body}`. The
app re-runs validation server-side and refuses anything that doesn't pass.
Annotations: `destructiveHint:true`, `idempotentHint:true`, `readOnlyHint:false`.

**`reset_prompt`** — destructive.
Params: `filename`.
Proxies `DELETE /api/mcp/v1/prompts/{filename}`. No confirm token — the
backup chain preserves history. Annotations: `destructiveHint:true`,
`idempotentHint:true`, `readOnlyHint:false`.

App-side endpoint contract: `mcp-server/contract/api.md` §11–12.

---

## 7b. Plan-Mutation Tools (opt-in)

Lets the calling model edit the current open plan from chat without going
through `Orchestrator.GenerateCloseBlock`. Four tools — one read tool that
is always registered, and three write tools gated by
`MCP_PLAN_WRITES_ENABLED`.

**`get_plan_edit_context`** — read-only.
Input: none.
Returns: current open plan + the grounding bundle the calling model
conforms its edits to: athlete profile markdown, canonical plan-generation
instructions (the same body `BuildPrompt` produces for this period), last
weekly_report narrative, rides done so far during the plan's window.
Single call replaces a chain of 3-4 read tools. App endpoint:
`GET /api/mcp/v1/plans/current`. Annotations:
`readOnlyHint:true`, `idempotentHint:true`.

**`preview_plan_update`** — read-only.
Input: `new_summary`, `new_narrative`, optional `new_week_end` (YYYY-MM-DD).
Returns: current plan, proposed plan, full grounding bundle, validation
errors (if any), and a single-use confirm token. Token = `PLT_<hex>`, TTL
= `MCP_PROMPT_PREVIEW_TTL` (5m default), bound to
`(kind=plan, target="current", sha256(summary + "\n" + narrative + "\n" + week_end?))`.
Validation mirrors the app's: length floor on narrative, length cap on
summary, every ISO date in `[week_start, effective_week_end]` must appear in
the narrative, optional `new_week_end` must be strictly after current AND
within 14 days of `week_start`. App endpoint: `GET /api/mcp/v1/plans/current`.
Annotations: `readOnlyHint:true`, `idempotentHint:true`.

**`update_current_plan`** — destructive.
Input: `new_summary`, `new_narrative`, optional `new_week_end`,
**required non-empty `change_rationale`**, `confirm_token`, optional
`source_note`.
Validates the token (kind=plan, target match, body hash match, not expired,
not consumed), then proxies `PUT /api/mcp/v1/plans/current` with a payload
that includes `change_rationale`, `source_note`, and the synthetic
`user_prompt` marker (`[mcp:update_current_plan at=… rationale=… grounding_sha256=…]`).
The app re-runs validation server-side and refuses anything that doesn't
pass. App endpoint: `PUT /api/mcp/v1/plans/current`. Annotations:
`destructiveHint:true`, `idempotentHint:true`, `readOnlyHint:false`.

**`extend_current_plan_end`** — destructive.
Input: `new_week_end` (YYYY-MM-DD), optional `source_note`.
Proxies `PATCH /api/mcp/v1/plans/current/end`. No confirm token — single-
field change, backup chain in `plan_revisions` is the safety net.
Extend-only: rejects any value at or before the current `week_end`.
App endpoint: `PATCH /api/mcp/v1/plans/current/end`. Annotations:
`destructiveHint:true`, `idempotentHint:true`, `readOnlyHint:false`.

The token store is shared with the prompt-mutation flow but carries a
`kind` field; `take()` enforces the match so a prompt token can't be
replayed as a plan token (and vice versa).

App-side endpoint contract: `mcp-server/contract/api.md` §13–15.
Schema: `internal/storage/plan_revisions.go` (append-only
`plan_revisions(plan_id, version, …, source)` with `source ∈ {app_generate, mcp_update_content, mcp_extend_end}`).

---

## 8. Excluded Data

The following must **never** appear in any tool output, prompt content, or app
endpoint response:

- `system_prompt` / `user_prompt` — bulky prompt storage; not grounding content
- `full_html` — rendered HTML; use narrative markdown
- `raw_payload_json` — third-party payload; may carry account identifiers
- `access_token` / `refresh_token` — OAuth credentials

Exclusion is enforced in the app-side DTOs (columns are never `SELECT`-ed),
not filtered post-query.

---

## 9. Output Budgeting

- Default all unbounded queries to `MCP_DEFAULT_WINDOW_DAYS` (28 days).
- Enforce `MCP_MAX_ROWS` (200) on all list endpoints/tools; return
  `truncated: true` + `truncation_hint` string.
- Cap `get_training_block_context` response at `MCP_BLOCK_CONTEXT_MAX_CHARS`
  (60 000 chars); set `truncated_chars: int` when capped.
- Truncation pattern: fetch `limit+1`, check `len > limit`, slice to `limit`,
  set flag.
- Use markdown narratives, not stored HTML.
- Zone timelines use the `ride_view` formatted summary, not raw JSON arrays.

---

## 10. Security

Two independent layers guard every `/api/mcp/v1/*` request. Either layer alone
blocks an unauthenticated caller.

**Layer 1 — Cloudflare mTLS (edge)**
The MCP server presents a client certificate on every TLS handshake. Cloudflare
rejects connections that carry no certificate or a certificate it does not
recognise. This layer is invisible to the app.

**Layer 2 — Static Bearer token (app, defence-in-depth)**
The app middleware checks `Authorization: Bearer <MCP_API_KEY>` on every
`/api/mcp/v1/*` request. If `MCP_API_KEY` is empty the check is skipped (local
development); in production it must be set. The MCP server's `AppClient` sets
this header on every outbound call via `MCP_APP_API_KEY`. The two env vars must
hold the same value.

| Env var | Where | Purpose |
|---------|-------|---------|
| `MCP_API_KEY` | cycling-coach app | App-level gate — required in production |
| `MCP_APP_API_KEY` | mcp-server | Sent as Bearer by `AppClient` |

This second layer ensures that even if Cloudflare mTLS is misconfigured,
disabled, or bypassed (direct-IP access, infrastructure change), the endpoints
remain protected at the Go level.

**Other controls**
- **Client → MCP server:** OAuth 2.1 (auth-code + PKCE, S256) Bearer token.
  Always HTTPS. The OAuth perimeter is hardened per §5.3: loopback-aware
  `redirect_uri` allowlist, no HTTP password grant, explicit `alg=HS256`
  assertion, in-process per-IP rate limiting + failed-password backoff on
  `/oauth/authorize`, `/oauth/token`, `/register`.
- Short-lived access tokens (`MCP_OAUTH_TOKEN_TTL`, default `1h`); **no refresh
  tokens** — deliberate for a single-user server.
- No generic SQL tool; no arbitrary-query surface; ever.
- Excluded columns (§8) never `SELECT`-ed in any app DTO.
- Log every tool call: tool name, sanitised params (no auth values), row count,
  duration. Never log credentials or full payloads.
- Treat all exposed data as sensitive personal health data.

---

## 11. Deployment (WP8 — done)

- `mcp-server/` builds as a standalone binary: `go build ./cmd/server/`
- Separate `Dockerfile` in `mcp-server/Dockerfile`
- `docker-compose.yml` has an `mcp-server` service — no shared DB volume; talks
  to the app over HTTP only; mTLS certs via the `mcp-certs` named volume
- Reverse proxy: dedicated public origin `mcp.<domain>`, exempt from the app's
  mTLS policy, protected by OAuth Bearer + TLS + in-process rate limiting
- **Discovery (claude.ai connectivity):** the server implements RFC 9728
  protected-resource metadata (`GET /.well-known/oauth-protected-resource`) and
  emits `WWW-Authenticate: …, resource_metadata="…"` on 401, so claude.ai can
  discover the authorization server. This closed the connectivity blocker
  flagged in §5.3. `aud`/`resource` enforcement remains intentionally out per
  §5.3.6 (locked); no refresh tokens per §5.3.4 (watch-item if a client requires
  them).
- Full operator guide (reverse proxy, the discovery handshake, connector setup,
  pre-flight verification, troubleshooting): `mcp-server/DEPLOYMENT.md`

---

## 12. Testing

### App side (`cycling-coach` module — `internal/web/mcp_test.go`)

- Seeded SQLite fixture with representative rows (workouts, metrics, notes,
  body metrics, reports)
- Table-driven tests per endpoint: normal window, over-limit (assert
  `truncated: true`), missing entity (assert 404), all routes mounted
- Excluded columns must never appear in response JSON

### MCP server side (`mcp-server` module)

- `TestModuleBoundary_NoCyclingCoachImport` — `go/parser` walks all `.go`
  files under `mcp-server/`; asserts no import path starts with
  `"cycling-coach/"`. Skips `contract/`, `vendor/`, `.git/`.
- `TestModuleBoundary_GoModHasNoCyclingCoachDep` — reads `mcp-server/go.mod`;
  asserts no `"cycling-coach"` string present.
- `AppClient` tests — construction (no cert, missing cert file, valid ECDSA
  cert), `Get` (200 returns body, 404/500 return `*AppError`, network error
  returns error), `MapAppError` (404 → not-found, 5xx → unavailable,
  network → unavailable).
- Tool handler tests *(WP6)* — per tool, with `httptest` mock server asserting
  correct path, query params, response shaping.
- OAuth tests *(WP5)* — token issuance, token validation, rejection.

---

## 13. Implementation Plan

### Status

| WP | Description | Status |
|----|-------------|--------|
| WP0 | mcp-server module scaffold: `go.mod`, `config.go`, `shape.go`, `server.go` (tool stubs), `modulecheck_test.go` | **Done** |
| WP1 | App-side route stubs: 10 `/api/mcp/v1/*` handler stubs in `internal/web/mcp.go`; test infrastructure (`mcp_test.go`, seeded fixture) | **Done** |
| WP2 | App-side real implementations: all 10 handlers return real data from DB/files; storage helpers (`ListWorkoutsForMCP`, `ListNotesFiltered`, `HasNarrative`) | **Done** |
| WP3 | Module boundary tests finalized; `go/parser`-based import analysis replacing raw string scan | **Done** |
| WP4 | AppClient: `appclient.go` (mTLS HTTP client, `AppError`, `MapAppError`); `appclient_test.go` (real ECDSA cert generation, TLS tests); `main.go` wires `NewAppClient` | **Done** |
| WP5 | Embedded OAuth 2.1 authorization server; token validation middleware; hardening (§5.3) | **Done** |
| WP6 | Tool implementations: all 10 tools proxy real `AppClient.Get` calls (`internal/tools.go`); `tools_test.go` covers path/query/shape + `MapAppError` | **Done** |
| WP7 | Prompt templates: 4 prompts in `internal/prompts.go`, each returns a user message referencing its WP6 grounding tools; `prompts_test.go` covers content/role/defaults | **Done** |
| WP8 | Deployment: `mcp-server/Dockerfile`, compose `mcp-server` service, RFC 9728 protected-resource metadata + `WWW-Authenticate` discovery pointer (claude.ai AS-discovery blocker), `DEPLOYMENT.md` (reverse proxy + connector guide), smoke test §3 protected-resource check | **Done** |
| WP9 | Docs reconciliation: spec marked implemented; `CLAUDE.md`, root + `mcp-server` `README.md`/`ARCHITECTURE.md` aligned; the manual claude.ai live-connect step documented in `DEPLOYMENT.md` | **Done** |

All work packages are complete. The remaining live claude.ai connect is an
operator action documented in `mcp-server/DEPLOYMENT.md` → "Manual step"; it is
intentionally not a code deliverable (it requires a real claude.ai account and
a publicly reachable origin).

### Critical Path

```
WP0 → WP1 → WP2 → WP3 → WP4 → WP5 → WP6 → WP7 → WP8 → WP9
```

WP3 and WP4 are independent of each other (run in parallel if desired).
WP6 requires WP4 (AppClient) and WP5 (OAuth, for end-to-end auth in tests).
WP7 requires WP6 (tools must exist for prompts to call).
WP8 and WP9 require all prior WPs.

### WP5 Acceptance Criteria

**Baseline (done):**

- `GET {MCP_PUBLIC_URL}/.well-known/oauth-authorization-server` returns valid
  RFC 8414 metadata JSON
- Auth-code + PKCE (S256) happy path issues a JWT
- MCP tool call with valid Bearer → dispatches to handler
- MCP tool call with missing/invalid Bearer → 401 before handler executes

**Hardening (this WP — acceptance):**

- Metadata advertises `registration_endpoint`; `grant_types_supported` lists
  **only** `authorization_code`
- `POST /register` returns a `client_id` and echoes `redirect_uris` (RFC 7591 minimal stub, §3.2.1-compliant)
- `/oauth/authorize` rejects a `redirect_uri` that is neither on
  `MCP_OAUTH_ALLOWED_REDIRECTS` nor a loopback URI (`invalid_request`); accepts
  an allowlisted HTTPS URI and any loopback URI (any port)
- HTTP `POST /oauth/token` with `grant_type=password` returns
  `unsupported_grant_type` (no HTTP password grant)
- Reused / expired / tampered-verifier auth codes are rejected
- Access-token lifetime honours `MCP_OAUTH_TOKEN_TTL`
- `verifyJWT` rejects a token whose header `alg` ≠ `HS256` (in addition to bad
  signature / expired `exp`)
- Repeated bad-password submissions on `/oauth/authorize` and `/oauth/token`
  are throttled / locked out; limiter is per-IP
- Smoke test Section 3 drives the real auth-code + PKCE flow (no HTTP password
  grant); Section 2 still uses in-process `IssueROPC`
- Tests cover all branches

### WP6 Acceptance Criteria

- All 10 tool stubs replaced with real `AppClient.Get` + response-shaping logic
- Each tool tested with a `httptest.NewTLSServer` mock asserting correct path,
  query params, and output shape
- `MapAppError` tested end-to-end: 404 from mock server → `IsError: true` tool
  result with not-found message; 5xx → unavailable message

### WP7 Acceptance Criteria

- All 4 prompts registered and return non-empty prompt content
- `review_recent_training` content references `get_training_block_context` and
  `get_progress` tool names
- Prompt handler tests assert content is non-empty and role is `"user"`

---

## 14. Out of Scope

- Any write / mutation / action capability (stays in the cycling-coach app).
- Generic SQL or free-form query tool.
- Re-implementing report/plan/progress generation in the MCP process.
- Direct SQLite access from the MCP server (the HTTP proxy design makes this
  unnecessary and avoids WAL concurrency complexity).
- A local mTLS bridge binary for Option-B deployment (operational artifact;
  added later if needed).
- FIT timeseries endpoint on the app (`/api/mcp/v1/workouts/{id}/timeseries`)
  and the corresponding `get_workout_timeseries` tool full implementation —
  deferred to WP6 follow-up once the simpler tools ship.
