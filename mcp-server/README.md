# cycling-coach MCP server

Chat with your real cycling data from [claude.ai](https://claude.ai), Claude
Desktop, or Claude Code. This is a read-only
[Model Context Protocol](https://modelcontextprotocol.io) server that grounds
Claude in your workouts, ride metrics, zones, training reports, progress KPIs,
notes, body metrics, and athlete profile — so coaching answers come from your
numbers, not generic advice.

It's the **conversation loop** half of cycling-coach (the app README explains
the other half). Reachable from anywhere over the internet; secured with
OAuth 2.1.

> **Status:** Fully implemented (WP0–WP9) — 10 real tools, 4 prompts, hardened
> OAuth 2.1, RFC 9728 discovery. The only remaining action is the one-time
> operator-side claude.ai connect; see [`DEPLOYMENT.md`](DEPLOYMENT.md) →
> "Manual step". Internals: [`ARCHITECTURE.md`](ARCHITECTURE.md) §6.

---

## What you can ask

Once connected, talk to Claude in plain language — it pulls the right data for you:

- *"How is my aerobic efficiency trending over the last 8 weeks?"*
- *"Given my current shape, how should I pace a long outdoor climb?"*
- *"Was last week's block consistent with the plan? What should change?"*
- *"What gearing makes sense for my goals and terrain?"*
- *"Explain physiologically what happened in Saturday's ride."*

## What it can see

Ten read-only tools back those conversations:

| Tool | What it gives Claude |
|------|----------------------|
| `get_athlete_profile` | The athlete profile markdown — primary grounding for climb, equipment, and fitness-level advice |
| `get_zone_config` | FTP, HR max, and all HR/power zone bounds — used before any zone interpretation |
| `get_training_block_context` | A full assembled coaching view of a training period (same grounding the report generator uses); `current=true` = the in-progress block |
| `get_progress` | KPIs vs the equal-length prior period (aerobic efficiency, TSS, TRIMP, IF, completion, weight), weekly load series, saved AI narrative |
| `list_workouts` | Compact workout list for a date range with key metrics |
| `get_workout` | Full single-workout detail: aggregates, power/HR zone %, cadence bands, zone timeline, linked notes |
| `list_notes` | Notes (ride RPE, general, body metrics) filtered by date, type, workout, or text |
| `get_body_metrics` | Weight, body fat, muscle, water, BMR for a period with first-to-last deltas |
| `list_reports` | Report/plan metadata list |
| `get_report` | Full summary + narrative markdown for one report or plan |

All date-scoped tools accept optional `from` / `to` / `last_days`. Input schemas
are defined in [`internal/server.go`](internal/server.go).

### Prompt-mutation tools (opt-in, off by default)

When `MCP_PROMPT_WRITES_ENABLED=true` three additional tools are registered.
Each protected by defence-in-depth gates so an accidental write is hard to
trigger: the toggle must be on **and** the app must allow the filename **and**
the body must satisfy the loader's anti-drift checks. The flow is two-step —
preview always runs before update so you see the diff in chat first.

| Tool | What it does |
|------|--------------|
| `preview_prompt_change` | Read-only. Returns the currently-active body, the proposed body, validation errors (if any), and a single-use confirm token bound to `(filename, sha256(new_body))`. Token TTL is `MCP_PROMPT_PREVIEW_TTL` (5 min default). |
| `update_prompt` | Destructive. Validates the confirm token (filename + body hash must still match), proxies the write to the app. The previous override is preserved as a timestamped backup and one line is appended to `prompts.history.jsonl`. |
| `reset_prompt` | Destructive. Removes the live override file (restoring the baked-in default). The current body is preserved as a timestamped backup; the audit log records the reset. No confirm token — the backup chain is the safety net. |

`update_prompt` and `reset_prompt` declare `destructiveHint: true` so the
client surfaces them in chat as write operations the operator can reject. The
write endpoints on the app are independently gated by
`MCP_PROMPT_WRITES_ENABLED` + `MCP_WRITABLE_PROMPTS`; if either is missing
on the app the tool call returns the app's reason ("writes are disabled" /
"filename not in writable allowlist") without persisting anything.

### Plan-mutation tools (opt-in for writes; read tool always available)

`get_plan_edit_context` is registered unconditionally — the calling model
can inspect the current plan's context even when writes are off. When
`MCP_PLAN_WRITES_ENABLED=true` three additional tools are registered. Same
defence-in-depth pattern as the prompt-mutation flow: token-bound preview,
required `change_rationale`, app-side validators run before persistence.

| Tool | What it does |
|------|--------------|
| `get_plan_edit_context` | Read-only. Returns the current open plan plus the grounding bundle (athlete profile, canonical plan-generation instructions, last weekly_report narrative, rides done so far this period). Single call replaces a chain of 3-4 read tools. |
| `preview_plan_update` | Read-only. Returns current vs proposed diff, the grounding bundle, validation errors if any, and a single-use confirm token (`PLT_` prefix, `MCP_PROMPT_PREVIEW_TTL`). Token binds `(plan, "current", sha256(summary + narrative + week_end))`. |
| `update_current_plan` | Destructive. Validates the token, requires a non-empty `change_rationale`, proxies the write to the app. App snapshots the previous plan state to `plan_revisions` before mutating the live `reports` row. |
| `extend_current_plan_end` | Destructive. Metadata-only extension of `week_end`. Extend-only — rejects any value at or before the current `week_end`. No confirm token: backup chain in `plan_revisions` is the safety net. |

### Close-block tools (opt-in for writes; read tool always available)

This is the **agent-driven** counterpart to the admin-UI close-block. The
admin flow (`POST /api/report/close-block`) asks a *server-side* Claude to write
the report and plan; these tools instead let the **MCP-connected agent author**
the content itself — the report, a patched athlete profile, and the next plan —
and the app only validates, renders, and persists. No Anthropic call happens in
this path.

`get_close_block_context` is registered unconditionally. When
`MCP_CLOSE_BLOCK_ENABLED=true` six more tools register: a
preview→confirm-token→write pair for each of report, profile, and plan. Same
defence-in-depth as the other write flows.

| Tool | What it does |
|------|--------------|
| `get_close_block_context` | Read-only. Returns the inferred block window (and whether a bootstrap `initial_block_start` is required), overwrite warnings, the assembled block grounding, the up-to-3 most recent report narratives, and the athlete profile. Call first, reason over it, then author the three writes. |
| `preview_block_report` / `submit_block_report` | Write the closed-block `weekly_report`. Preview validates summary (≤ 5 lines, Telegram-style) + narrative and mints a `CBT_` token bound to `(close_block, "report", sha256(block_end + initial + content))`; submit requires the token + `change_rationale`. Submitting over an existing report returns 409 unless `overwrite=true` (set only after the athlete confirms). |
| `preview_profile_update` / `update_athlete_profile` | Patch the athlete profile. Preview validates the 8 protected sections + length; update writes (app re-validates and backs up the prior profile). Token target `"profile"`. |
| `preview_next_plan` / `create_next_plan` | Create the next `weekly_plan` for an explicit window (distinct from `update_current_plan`, which edits an already-open plan). Preview validates content + per-day date anchors + a ≤14-day window. Token target `"plan"`. Creating over an existing plan for that `week_start` returns 409 unless `overwrite=true` (set only after the athlete confirms). |

Token-store note: prompt, plan, and close-block flows share one in-memory store,
with a `kind` field that prevents cross-flow replay. A token minted in one flow
can't commit a write in another — the store's `take()` enforces the match.

## Prompt templates

Four guided starting points for common conversations:

| Prompt | Arguments | Use it for |
|--------|-----------|------------|
| `review-recent-training` | `last_days` (optional) | A block review: what went well, what deviated, risks ahead |
| `plan-outdoor-ride` | `terrain`, `duration_min` (req); `date`, `notes` (opt) | Pacing, fuelling, and climb strategy for an upcoming ride |
| `equipment-advice` | `topic` (req) | Gear advice grounded in your profile, goals, and terrain |
| `explain-workout` | `workout_ref` (req) | The physiology and coaching intent behind one workout |

## How it's secured

Reachable from the open internet, so access is gated by OAuth 2.1
(Authorization Code + PKCE) — claude.ai registers via DCR, you approve once, and
the issued token is short-lived. The server's own connection to the
cycling-coach app is independently protected by mTLS + a Bearer key.

Full security model and request flow: [`ARCHITECTURE.md`](ARCHITECTURE.md) §4.

---

## Configuration

All settings are environment variables. `MCP_APP_BASE_URL` is the only required
one. A ready-to-edit template lives in [`.env.example`](.env.example).

### MCP server process

| Variable | Default | Description |
|----------|---------|-------------|
| `MCP_APP_BASE_URL` | *(required)* | Base URL of the cycling-coach app, e.g. `https://cycling-coach.example.com` |
| `MCP_HTTP_ADDR` | `:8091` | Listen address for the HTTP listener |
| `MCP_PUBLIC_URL` | `http://localhost:8091` | Publicly reachable URL — used as the OAuth issuer in metadata |
| `MCP_DEFAULT_WINDOW_DAYS` | `28` | Default lookback window when a tool gets no date range |
| `MCP_MAX_ROWS` | `200` | Hard row cap on list tool results |
| `MCP_BLOCK_CONTEXT_MAX_CHARS` | `60000` | Character cap on `get_training_block_context` markdown |
| `MCP_PROMPT_WRITES_ENABLED` | `false` | Registers `preview_prompt_change`, `update_prompt`, and `reset_prompt`. When false the tools are not registered at all (claude.ai can't even toggle them on). |
| `MCP_PROMPT_PREVIEW_TTL` | `5m` | How long a preview confirm token stays valid. Shared between prompt and plan flows (same in-memory store, distinguished by `kind`). |
| `MCP_PLAN_WRITES_ENABLED` | `false` | Registers `preview_plan_update`, `update_current_plan`, and `extend_current_plan_end`. `get_plan_edit_context` is registered unconditionally. |
| `MCP_CLOSE_BLOCK_ENABLED` | `false` | Registers the six agent-driven close-block write tools (`preview/submit_block_report`, `preview_profile_update`/`update_athlete_profile`, `preview_next_plan`/`create_next_plan`). `get_close_block_context` is registered unconditionally. The app must also set `MCP_CLOSE_BLOCK_ENABLED=true`. |

### App connectivity (production)

| Variable | Default | Description |
|----------|---------|-------------|
| `MCP_APP_API_KEY` | *(empty)* | Bearer token sent to the app. Must match `MCP_API_KEY` on the cycling-coach app. Empty = no header sent. |
| `MCP_APP_CLIENT_CERT` | *(empty)* | Path to the mTLS client certificate PEM |
| `MCP_APP_CLIENT_KEY` | *(empty)* | Path to the mTLS client private key PEM |

When both cert paths are set the client presents the certificate on every TLS
handshake. Either empty → a plain HTTPS client (local dev). In Docker, point
these at the `mcp-certs` volume (e.g. `/app/certs/client.crt`). Locally,
`testdata/` is `.gitignore`d for `*.crt`/`*.key`/`*.pem`.

### OAuth (MCP client authentication)

| Variable | Default | Description |
|----------|---------|-------------|
| `MCP_OAUTH_USER` | *(empty)* | OAuth username accepted by the server |
| `MCP_OAUTH_PASSWORD` | *(empty)* | OAuth password accepted by the server |
| `MCP_OAUTH_SIGNING_KEY` | *(empty)* | HMAC-SHA256 JWT signing key (random 32+ byte string). **Empty = OAuth disabled, MCP endpoint open — local dev only.** |
| `MCP_OAUTH_TOKEN_TTL` | `1h` | Access-token lifetime (Go duration, e.g. `1h`, `30m`) |
| `MCP_OAUTH_ALLOWED_REDIRECTS` | *(empty)* | Comma-separated exact HTTPS redirect URIs. Loopback always allowed. Example: `https://claude.ai/api/mcp/auth_callback` |

---

## Deployment

> Full deployment guide — reverse-proxy config, the Claude discovery handshake,
> step-by-step connector setup, pre-flight verification, and troubleshooting —
> is in **[`DEPLOYMENT.md`](DEPLOYMENT.md)**. This section is the quick path.

### Docker (recommended)

Ships as a separate container; the service is already defined in the root
[`../docker-compose.yml`](../docker-compose.yml).

```sh
docker compose up -d mcp-server          # from the repository root
```

The `mcp-certs` named volume holds the mTLS client cert + key. Populate it once
— Docker persists it across restarts:

```sh
docker run --rm -v mcp-certs:/certs -v /path/to/local/certs:/src alpine \
  sh -c "cp /src/client.crt /src/client.key /certs/"
```

Create `mcp-server/.env` from [`.env.example`](.env.example). For production:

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

`run-server.sh` is a working template. With a locally running app and no mTLS:

```sh
MCP_APP_BASE_URL=http://localhost:8080 \
MCP_HTTP_ADDR=:8091 \
MCP_PUBLIC_URL=http://localhost:8091 \
  go run ./cmd/server/
```

With `MCP_OAUTH_SIGNING_KEY` unset, any MCP client connects without auth.

### Connecting Claude

Point a custom connector at `MCP_PUBLIC_URL`; Claude registers via DCR,
discovers the authorization server, and runs the PKCE consent flow. The exact
hosted callback (`https://claude.ai/api/mcp/auth_callback`) must be in
`MCP_OAUTH_ALLOWED_REDIRECTS`; Claude Code uses an auto-allowed loopback.

This is a **one-time manual operator step** (a real claude.ai account + a
public origin are required, so it cannot be automated or tested in code). The
exact procedure, discovery sequence, and troubleshooting are in
**[`DEPLOYMENT.md`](DEPLOYMENT.md)** → "Manual step".

---

## Development

```sh
cd mcp-server
go test ./...
```

Coverage: OAuth server (token issuance, PKCE flow, Bearer validation, alg
assertion, rate limiting), AppClient (mTLS, Bearer header, error mapping), and
the module-boundary guard.

### Smoke test

A diagnostic binary exercises the full trust chain against a running server
(app connectivity → OAuth in-process → MCP server end-to-end):

```sh
MCP_APP_BASE_URL=https://cycling-coach.example.com \
MCP_APP_API_KEY=<key> \
MCP_OAUTH_USER=<user> \
MCP_OAUTH_PASSWORD=<pass> \
MCP_OAUTH_SIGNING_KEY=<key> \
MCP_SERVER_URL=http://localhost:8091 \
  go run ./cmd/smoketest/
```

Full reference — all 23 checks and failure-mode examples:
[`cmd/smoketest/README.md`](cmd/smoketest/README.md).

---

## Related docs

| Document | Content |
|----------|---------|
| [`DEPLOYMENT.md`](DEPLOYMENT.md) | Deploy, reverse proxy, the Claude discovery handshake, connector setup, verification, troubleshooting |
| [`ARCHITECTURE.md`](ARCHITECTURE.md) | Topology, thin-proxy design, security model, request flow, WP status |
| [`cmd/smoketest/README.md`](cmd/smoketest/README.md) | End-to-end trust-chain smoke test (23 checks) |
| [`contract/api.md`](contract/api.md) | Frozen integration contract — all 10 endpoint shapes, fixtures |
| [`../docs/mcp-api.md`](../docs/mcp-api.md) | App-side `/api/mcp/v1/*` endpoint reference |
| [`../README.md`](../README.md) | Main cycling-coach app overview (the coaching loop) |
| [`../MCP_SERVER_SPEC.md`](../MCP_SERVER_SPEC.md) | Full design specification + work-package tracker |
