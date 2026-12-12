# CLAUDE.md — Project Instructions for Claude Code

## Ground Rule

The current Go implementation is authoritative. If this file, `README.md`, `ARCHITECTURE.md`, `MCP_SERVER_SPEC.md`, the `docs/` folder, or any per-module README disagrees with the code, follow the code.

The repository contains three deployable units, each with its own code-authoritative scope:

- the **cycling-coach app** (root Go module `cycling-coach`)
- the **MCP server** (`mcp-server/` — a separate Go module, shares no packages with the app)
- the **Wyze sidecar** (`wyze_sidecar/` — a small Python service)

## What This Project Is

A personal cycling training assistant that currently:

1. Connects to Wahoo through OAuth2
2. Ingests workouts through webhook and manual/scheduled sync
3. Downloads FIT files when available
4. Computes ride metrics from FIT files
5. Accepts subjective notes and body metrics through Telegram
6. Imports Wyze body metrics through a Python sidecar
7. Generates report/plan periods with Claude
8. Stores rendered HTML in SQLite and optionally delivers summaries to Telegram
9. Exposes a read-only `/api/mcp/v1/*` JSON API, consumed by a separate MCP server that lets Claude (claude.ai / Desktop / Code) hold data-grounded coaching conversations

## Current Stack

### cycling-coach app (root module)

- Language: Go 1.24 in `go.mod`
- HTTP: `github.com/go-chi/chi/v5`
- Database: SQLite via `github.com/mattn/go-sqlite3`
- OAuth2: `golang.org/x/oauth2`
- FIT parsing: `github.com/muktihari/fit`
- Scheduling: `github.com/robfig/cron/v3`
- Telegram: `github.com/go-telegram-bot-api/telegram-bot-api/v5`
- Logging: `log/slog`
- Claude API: raw `net/http`

### MCP server (`mcp-server/` module)

- Language: Go 1.25 in `mcp-server/go.mod`
- MCP SDK: `github.com/modelcontextprotocol/go-sdk`
- Transport: Streamable HTTP (no stdio)
- Embedded OAuth 2.1 authorization server (raw `net/http`, HMAC-SHA256 JWT)
- No SQLite, no FIT parsing — thin stateless proxy to the app's `/api/mcp/v1/*`

### Wyze sidecar (`wyze_sidecar/`)

- Language: Python 3.12, stdlib `http.server` (no framework)
- `wyze-sdk` for scale access

## Current Layout

### Repository top level

```text
cmd/ internal/ config/   the cycling-coach app (root Go module)
mcp-server/               MCP server — separate Go module
wyze_sidecar/             Wyze body-metrics sidecar — Python
docs/                     api.md (HTTP API) + mcp-api.md (/api/mcp/v1/* reference)
testdata/                 sample FIT file (app-level)
ARCHITECTURE.md README.md CLAUDE.md MCP_SERVER_SPEC.md
```

### cycling-coach app

```text
cmd/server/          main entrypoint
internal/config/     environment loading
internal/wahoo/      OAuth, API client, sync, webhook models/handler
internal/telegram/   bot and outbound sender
internal/fit/        FIT parsing
internal/analysis/   metric computation and FIT processing pipeline
internal/reporting/  prompt assembly, Claude calls, rendering, delivery, profile evolution, profile patching, progress interpretation
internal/scheduler/  cron wiring
internal/storage/    SQLite migrations and CRUD helpers
internal/wyze/       Wyze sidecar client and importer
internal/web/        router, handlers, middleware, admin UI, SSE log stream, mcp.go (read-only /api/mcp/v1/* API)
config/              seed athlete profile
testdata/            sample FIT file
```

### MCP server (`mcp-server/`)

```text
cmd/server/          MCP server entrypoint
cmd/smoketest/       end-to-end trust-chain diagnostic (23 checks)
internal/            config, appclient (mTLS proxy), oauth, ratelimit, server (tools/prompts), shape
contract/api.md      frozen /api/mcp/v1/* integration contract
testdata/            mTLS cert fixtures (git-ignored)
```

## Current Runtime Wiring

`cmd/server/main.go` wires:

- config load
- slog tee handler + SSE log broadcaster
- SQLite open + migrations
- athlete profile bootstrap
- FIT files directory creation
- Wahoo auth handler, client, syncer, webhook handler
- athlete config seeding
- FIT processor
- Claude provider and report orchestrator
- optional Telegram delivery service and inbound Telegram bot
- optional cron scheduler
- HTTP router, including the read-only `/api/mcp/v1/*` routes (`mountMCPRoutes`, Bearer-gated by `MCP_API_KEY`)

The MCP server is a separate process with its own entrypoint (`mcp-server/cmd/server/main.go`); it is not wired by the app's `main.go`.

## Current Config Surface

### Core env vars

- `WAHOO_CLIENT_ID`
- `WAHOO_CLIENT_SECRET`
- `WAHOO_REDIRECT_URI`
- `WAHOO_WEBHOOK_SECRET`
- `TELEGRAM_BOT_TOKEN`
- `TELEGRAM_CHAT_ID`
- `ANTHROPIC_API_KEY`
- `ANTHROPIC_MODEL` (defaults to `claude-sonnet-4-20250514`)
- `ANTHROPIC_MODEL_REPORT` — optional per-capability override for the weekly report Claude call
- `ANTHROPIC_MODEL_PLAN` — optional per-capability override for the weekly plan Claude call
- `ANTHROPIC_MODEL_PROGRESS` — optional per-capability override for the progress interpretation call
- `ANTHROPIC_MODEL_PROFILE_EVOLVE` — optional per-capability override for the profile evolution call
- `ANTHROPIC_MODEL_PROFILE_PATCH` — optional per-capability override for the per-block profile patch call
- `PROMPTS_PATH` (defaults to `/data/prompts`) — directory scanned for prompt template overrides (see "Current Prompt Templating" below)
- `SERVER_ADDR`
- `BASE_URL`
- `DATABASE_PATH`
- `FIT_FILES_PATH`
- `ATHLETE_PROFILE_PATH`
- `APP_ENV` — free-form environment label rendered as an amber banner across every admin tab when not `prod` (default). `scripts/dev/start-dev-stack.sh` sets it to `dev hosted from <hostname>` via `.env.dev` so a flipped-NPM local session is visually distinct from a real prod tab at the same URL.
- `MCP_API_KEY` — when non-empty, every `/api/mcp/v1/*` request must carry `Authorization: Bearer <MCP_API_KEY>`; empty disables the check (local dev). Defence-in-depth behind Cloudflare mTLS.
- `MCP_PROMPT_WRITES_ENABLED` — when `true`, the two prompt-mutation endpoints under `/api/mcp/v1/prompts/{filename}` are exposed. Default `false` (writes return 403).
- `MCP_WRITABLE_PROMPTS` — comma-separated allowlist of override filenames the write endpoints accept. Empty/unset means **no writes are accepted** even with `MCP_PROMPT_WRITES_ENABLED=true` (fail closed). The single literal value `all` is a convenience sentinel that opens every registered template.
- `MCP_PLAN_WRITES_ENABLED` — when `true`, the two plan-mutation endpoints under `/api/mcp/v1/plans/current` (`PUT`, `PATCH /end`) are exposed. Default `false` (writes return 403). `GET /api/mcp/v1/plans/current` is always available regardless — pure read.
- `MCP_CLOSE_BLOCK_ENABLED` — when `true`, the three agent-driven close-block write endpoints under `/api/mcp/v1/block` (`PUT /report`, `PUT /profile`, `PUT /plan`) are exposed. Default `false` (writes return 403). `GET /api/mcp/v1/block/close-context` is always available regardless — pure read. This is the agent-authored counterpart to the admin-UI close-block (`Orchestrator.GenerateCloseBlock`): the MCP agent supplies the content instead of a server-side Claude call.
- `WYZE_SIDECAR_URL`
- `WYZE_EMAIL`
- `WYZE_PASSWORD`
- `WYZE_KEY_ID`
- `WYZE_API_KEY`
- `WYZE_TOTP_KEY`

### MCP server env vars

The MCP server is a separate module with its own configuration. The full list and a ready template live in `mcp-server/.env.example`; behaviour is documented in `mcp-server/README.md`. Key point: `mcp-server`'s `MCP_APP_API_KEY` must equal the app's `MCP_API_KEY`.

### Scheduler env vars

- `CRON_SYNC`
- `CRON_FIT_PROCESSING`
- `CRON_WEEKLY_REPORT`
- `CRON_WYZE_SCALE_SYNC`

Important: scheduled jobs are disabled unless their corresponding cron env var is set.

Also note: the scheduler always registers one fixed daily housekeeping job in code at `23:50 Europe/Amsterdam` to create a manual placeholder workout for days with no recorded training.

## Current Wahoo Payload Handling

The code intentionally distinguishes between the Wahoo polling payload and the Wahoo webhook payload.

- polling/API shape:
  - top-level workout fields such as `id`, `starts`, and `workout_type_id`
  - nested `workout_summary`
- webhook shape:
  - top-level `event_type` and `webhook_token`
  - nested `workout_summary.workout.id`
  - nested `workout_summary.workout.starts`
  - nested `workout_summary.workout.workout_type_id`
  - FIT URL at `workout_summary.file.url`

The webhook handler converts Wahoo's documented nested webhook payload into the shared internal `APIWorkout` shape before ingestion so sync and webhook continue to share the same insert/download path.

## Athlete Profile

The canonical athlete profile is a markdown file at `ATHLETE_PROFILE_PATH`, defaulting to `/data/athlete-profile.md`.

Current implementation details:

- on first startup, `config/athlete-profile.default.md` is copied into place if the runtime file does not exist
- Claude receives the raw markdown as the system prompt for report and plan generation
- Telegram `/profile` returns the current file
- Telegram `/profile set` replaces the file after downloading the attached markdown
- `/api/profile/evolve` uses recent reports to rewrite the markdown via Claude
- on every block close, a lightweight patch updates three structured sections (recent-weeks table, milestone statuses, last-updated date) without a full rewrite
- both the patcher and evolver validate that all 8 protected section headings survive every write
- patch failure is non-fatal — logged as a warning, plan generation continues
- the patch step only runs when the provider is a `*ClaudeProvider` (skipped with stub providers in tests)
- the profile is backed up with a timestamp suffix before every patch or evolution write

Important limitation: the code does not currently parse the markdown back into `athlete_config`. Numeric training values used by analysis come from `athlete_config`, which is seeded in `cmd/server/main.go`.

## Current Report / Plan Generation Flow

- both `Orchestrator.GenerateCloseBlock` and the scheduled weekly cron path generate a weekly_report first, then the next weekly_plan
- plan generation is fed continuity context: up to the 3 most recent weekly_report narratives are loaded via `Orchestrator.LoadPrecedingReports` and passed to `Generate` as `precedingReports`
- preceding reports are rendered into the plan prompt (oldest first, with the just-finished period marked `(just ended)`) so Claude extends recent recommendations rather than restarting progression
- the report-side `Generate` call always passes `nil` for `precedingReports`; only plan generation uses this context
- a missing/empty list is non-fatal — generation proceeds without continuity context and the failure is logged as a warning
- the HTTP close-block endpoint runs asynchronously: `POST /api/report/close-block` validates inputs synchronously via `Orchestrator.ResolveCloseBlockWindow`, then dispatches the report+patch+plan chain to a background goroutine and returns `202 Accepted` immediately so reverse-proxy timeouts (e.g. Cloudflare's ~100s ceiling) cannot abort the work mid-chain
- the background goroutine uses a detached `context.Background()` with a 15-minute timeout so client disconnect does not cancel the in-flight Anthropic call
- a single-flight guard returns `409 Conflict` when a close-block run is already in progress; progress and final result are logged via slog and visible in the live Logs tab

## Current Prompt Templating

Five Claude capabilities each own one or two templates with baked-in default bodies. An override file with the matching name under `PROMPTS_PATH` (default `/data/prompts`) replaces the default body for that slot. **The loader is stateless** — every Claude prompt build (and every visit to the admin **Prompts** tab) reads the override directory fresh, so edits to a file under `PROMPTS_PATH` are picked up on the very next call. No reload step.

| Capability        | Slot   | Filename                  | Variables (pre-rendered by Go) |
|-------------------|--------|---------------------------|--------------------------------|
| `report`          | user   | `report_user.md`          | `period_from`, `period_to`, `period_calendar`, `rides_block`, `body_metrics_block`, `notes_block`, `prior_plan_block`, `output_format_block` |
| `plan`            | user   | `plan_user.md`            | `period_from`, `period_to`, `period_calendar`, `rides_block`, `body_metrics_block`, `notes_block`, `preceding_reports_block`, `user_prompt_block`, `output_format_block` |
| `progress`        | system | `progress_system.md`      | — |
| `progress`        | user   | `progress_user.md`        | `athlete_profile`, `kpi_data` |
| `profile_evolve`  | user   | `profile_evolve_user.md`  | `n`, `current_profile`, `reports_section` |
| `profile_patch`   | user   | `profile_patch_user.md`   | `current_profile`, `report_narrative`, `week_ending`, `total_tss`, `key_session`, `avg_drift` |

Substitution is simple `{{var}}` (whitespace inside the braces is tolerated). There are no loops or conditionals — each variable resolves to a fully-rendered string produced by Go (so a missing block becomes `""`, not an empty `{% for %}`). Unknown variables are left as the literal `{{name}}` so typos remain visible in the persisted prompt.

The athlete profile remains the **system prompt** for report/plan calls and is overridable separately via `ATHLETE_PROFILE_PATH` (see "Athlete Profile" above) — it is not part of the prompt-template loader.

Anthropic model per capability is configurable via env vars: `ANTHROPIC_MODEL` is the global default; `ANTHROPIC_MODEL_{REPORT,PLAN,PROGRESS,PROFILE_EVOLVE,PROFILE_PATCH}` override per capability when set. The admin Prompts tab surfaces the effective model alongside each template.

`testdata/prompts/` (git-ignored) holds dump-of-defaults starter copies — useful as a base for editing overrides locally.

**Mutating prompts via MCP.** The MCP server can expose a two-step write flow when both gates are set:

- `MCP_PROMPT_WRITES_ENABLED=true` on the MCP server registers three additional tools: `preview_prompt_change`, `update_prompt`, `reset_prompt`. Without this flag, claude.ai's connector never sees them.
- `MCP_PROMPT_WRITES_ENABLED=true` + `MCP_WRITABLE_PROMPTS=…` on the app exposes `PUT/DELETE /api/mcp/v1/prompts/{filename}`. `MCP_WRITABLE_PROMPTS` is a comma list of override filenames; the literal value `all` opens every template.

Defence-in-depth gates that fire on every write:

1. MCP server only registers the tools when its own toggle is on.
2. App rejects with 403 when its toggle is off, *and* when the filename isn't in the allowlist (empty allowlist = fail closed).
3. `preview_prompt_change` returns a single-use token bound to `(filename, sha256(new_body))`; `update_prompt` requires it. A stale plan can't substitute different content between preview and write.
4. The loader's `ValidateOverrideBody` runs on every write: length floor (≥ 200 chars), every declared `{{var}}` must appear, unknown `{{var}}` rejected, required markers (set for `report_user` and `plan_user` — the long templates) must appear. Same checks run client-side during preview for fast feedback.
5. Every write/reset auto-creates a timestamped backup sibling and appends a JSON line to `<PROMPTS_PATH>/prompts.history.jsonl` (timestamp, filename, sha256 old + new, backup path, action).
6. `update_prompt` and `reset_prompt` declare `destructiveHint: true` so claude.ai surfaces them in chat as write operations the user can reject before they execute.

## Current Plan-Edit Via MCP

The MCP server can also edit the **current open plan** (latest `weekly_plan` whose period has no matching `weekly_report` yet) from interactive chat — separate flow from `Orchestrator.GenerateCloseBlock`, which still owns plan *origination*. Four tools:

- `get_plan_edit_context` (read-only, always available) — bundles current plan + last report narrative + rides done so far + athlete profile markdown + canonical plan-generation instructions in one call. Calling model writes its draft against the same context a fresh app-generation would have.
- `preview_plan_update` (read-only) — returns current vs proposed diff + grounding bundle + a single-use confirm token (`PLT_` prefix, same TTL as prompt tokens). Token is bound to `(kind=plan, target="current", sha256(summary+narrative+week_end))`.
- `update_current_plan` (destructive) — requires the confirm token AND a non-empty `change_rationale` field. Snapshots the previous plan state to `plan_revisions` (lazy v1+v2 on first MCP edit) before mutating the live `reports` row and re-rendering HTML. `system_prompt` (the athlete profile at original-generation time) is preserved — content edits don't refresh it; for a fresh profile go through close-block.
- `extend_current_plan_end` (destructive) — metadata-only. Extend-only; rejects any `new_week_end` at or before the current one. No confirm token (single-date change, fully reversible via `plan_revisions`).

Defence-in-depth gates parallel the prompt-write design:

1. MCP server registers `preview_plan_update`, `update_current_plan`, `extend_current_plan_end` only when its own `MCP_PLAN_WRITES_ENABLED=true`. `get_plan_edit_context` registers unconditionally.
2. App rejects `PUT`/`PATCH /api/mcp/v1/plans/current*` with 403 unless its own `MCP_PLAN_WRITES_ENABLED=true`.
3. Confirm token binds `(plan, "current", sha256(canonical body))` so a stale model can't substitute different content between preview and write.
4. Always-on server-side validators (length floors, per-day ISO date anchors in the narrative, extend-only week_end within 14 days of week_start) run before persistence.
5. Cross-flow replay rejected: a prompt-write token can't be used as a plan-write token (and vice versa) because the store's `take()` enforces `kind` match.

Schema: append-only `plan_revisions(plan_id, version, summary_text, narrative_text, full_html, system_prompt, user_prompt, week_end, source, source_note, created_at)`. `source` is one of `app_generate` | `mcp_update_content` | `mcp_extend_end`. The schema supports a future `rollback_current_plan(version)` tool — not in scope today.

## Current Agent-Driven Close-Block Via MCP

The MCP server can close a whole training period from interactive chat with the **MCP-connected agent as the author** — it reasons over the block and writes the report, a patched athlete profile, and the next plan. This is distinct from `Orchestrator.GenerateCloseBlock` (the admin-UI `POST /api/report/close-block` flow), which asks a *server-side* Claude to generate that content. That server-side flow is unchanged and still owns the admin path. The MCP path makes **no Anthropic call**: the agent supplies the content; the app only validates, renders (`RenderHTML`), and persists (`UpsertReport`). Because there's no multi-minute Claude call, the writes are synchronous — none of the 202/async/runner machinery the admin close-block uses applies here.

The window logic is shared: `reporting.ResolveCloseBlockWindow(db, blockEnd, initialBlockStart)` is a provider-free package func (the `Orchestrator` method delegates to it) — block start is the day after the latest `weekly_report`, with a one-time `initial_block_start` bootstrap when none exists. Seven tools:

- `get_close_block_context` (read-only, always available) — inferred window + `bootstrap_required` + overwrite warnings (`report_exists`/`plan_exists`) + assembled block grounding (`BuildPrompt`) + up-to-3 recent report narratives for continuity + athlete profile markdown, in one call.
- `preview_block_report` / `submit_block_report` — write the closed-block `weekly_report`. Report content follows the same convention an app-generated report does (the convention lives in the report prompt's `output_format_block`, which the context tool surfaces verbatim): the **summary** is a compact Telegram-style blurb (non-empty, ≤ 5 lines, plain text) and the **narrative** is full markdown coaching analysis (≥ 300 chars). The persisted row carries the current profile as `system_prompt` and an `[mcp:submit_block_report …]` marker as `user_prompt`.
- `preview_profile_update` / `update_athlete_profile` — overwrite the athlete profile with agent-authored markdown, reusing the same 8-protected-section + ≥500-char validation as `EvolveProfile` and the same timestamped backup. No structured audit store — the file backup is the recovery path.
- `preview_next_plan` / `create_next_plan` — create the next `weekly_plan` for an explicit window. Distinct from `update_current_plan`, which edits an *already-open* plan; here there is no open plan yet (the just-closed report now matches the prior plan). Plan content gets the full validators: length floors plus per-day ISO date anchors across `[week_start, week_end]` and a ≤14-day forward window.

Defence-in-depth gates parallel the plan-write design:

1. MCP server registers the six preview/write tools only when its own `MCP_CLOSE_BLOCK_ENABLED=true`. `get_close_block_context` registers unconditionally.
2. App rejects `PUT /api/mcp/v1/block/{report,profile,plan}` with 403 unless its own `MCP_CLOSE_BLOCK_ENABLED=true`. `GET /api/mcp/v1/block/close-context` is always available.
3. Each preview mints a single-use confirm token (`CBT_` prefix, shared store/TTL) bound to `(kind=close_block, target, sha256(content))` where target is `"report"` / `"profile"` / `"plan"` — so a stale agent can't substitute different content between preview and write.
4. Always-on server-side validators (in `internal/reporting/agent_close.go` and `profile_writer.go`) re-run on every write; each write requires a non-empty `change_rationale`.
5. Cross-flow replay rejected: a prompt- or plan-write token can't be used as a close-block token (and vice versa) because the store's `take()` enforces `kind` match.

Note on overwrite: `UpsertReport` keys on `(type, week_start)`, so a submit *can* overwrite an existing row, but never silently. Each write defaults to **refuse** (`409 Conflict`, message instructs to pass `overwrite=true`) when a report/plan already exists for the target window; the agent must obtain the athlete's explicit confirmation and re-submit with `overwrite=true`. The close-context warnings (`report_exists`/`plan_exists`) surface the collision up front. In practice the guard fires mainly on the **plan** path — the agent supplies an explicit `week_start` that can collide — whereas the report window is inferred (day after the latest report) and naturally lands on a fresh window.

## Current Telegram Behavior

Implemented inbound commands:

- `/help`
- `/start`
- `/ride`
- `/note`
- `/weight`
- `/bodyfat`
- `/muscle`
- `/profile`
- `/profile set`
- `/fit` (usage) — and sending a `.fit` document (bare, or captioned `/fit <wahoo_id> [force]`) attaches it to a workout

FIT upload exists because third-party apps (e.g. Rouvy) sync to Wahoo but Wahoo's API withholds their summary and FIT file, leaving a header-only `workouts` row. The athlete downloads the FIT from the app and sends it to the bot (`internal/telegram/fit_upload.go`): validated with `internal/fit`, matched to the workout by start time (±15 min, placeholders excluded, rows without a FIT preferred) or by explicit `wahoo_id`, saved as `<FIT_FILES_PATH>/<wahoo_id>.fit`, NULL summary columns filled from the FIT session (API values never overwritten), then processed immediately. No match creates a `manual` workout `fit-upload-<start>` and reconciles the day placeholder. An already-attached FIT is refused unless the caption ends in `force`. Documents carry text in `Caption`, so the bot parses captions itself (this also makes `/profile set` with an attached `.md` work).

Not implemented despite older docs:

- `/status`
- `/week`
- `/plan`

## Current HTTP Surface

Implemented routes:

- `/health`
- `/admin`
- `/wahoo/authorize`
- `/wahoo/callback`
- `/wahoo/webhook`
- `/reports/{id}`
- `/plans/{id}`
- `/api/sync`
- `/api/wyze/sync`
- `/api/process`
- `/api/workout/reset-fit`
- `/api/workout/ignore`
- `/api/report`
- `/api/report/close-block`
- `/api/report/send`
- `/api/report/{id}`
- `/api/report/{id}/prompts`
- `/api/profile/evolve`
- `GET /api/prompts` — returns every registered prompt template (capability, kind, source: default|override, override path, effective model, declared variables, body). Templates are read from disk on every request, so override-file edits are picked up immediately — there is no reload endpoint.
- `/api/progress`
- `/api/progress/interpret`
- `/api/body-metrics`
- `/api/wyze/conflicts`
- `/api/wyze/records`
- `/api/workouts/{id}/data`
- `/api/workouts/{id}/timeseries.csv`
- `POST /api/notes`
- `/api/notes`
- `/api/notes/{id}`
- `/api/wyze/records/{id}`
- `/api/wyze/conflicts/{id}`
- `/api/logs/stream`

Read-only MCP API (registered by `mountMCPRoutes`, all `GET`, Bearer-gated by `MCP_API_KEY`):

- `/api/mcp/v1/profile`
- `/api/mcp/v1/zone-config`
- `/api/mcp/v1/workouts`
- `/api/mcp/v1/workouts/{id}`
- `/api/mcp/v1/block-context`
- `/api/mcp/v1/progress`
- `/api/mcp/v1/notes`
- `/api/mcp/v1/body-metrics`
- `/api/mcp/v1/reports`
- `/api/mcp/v1/reports/{id}`

Prompt-mutation MCP API (registered by the same `mountMCPRoutes`, Bearer-gated by `MCP_API_KEY`, additionally gated by `MCP_PROMPT_WRITES_ENABLED` + `MCP_WRITABLE_PROMPTS`):

- `PUT /api/mcp/v1/prompts/{filename}` — body `{"body": "..."}`. Runs the loader's validator (length floor, required vars present, no unknown vars, required markers for the long templates). Backs the previous override up to `<file>.YYYY-MM-DDTHH-MM.md` before writing. Appends one JSON line to `prompts.history.jsonl` in the same directory.
- `DELETE /api/mcp/v1/prompts/{filename}` — removes the live override, restoring the baked-in default. Same backup + audit-log pattern. Returns 404 when no override exists.

Plan-mutation MCP API (Bearer-gated by `MCP_API_KEY`; `GET` always available, `PUT`/`PATCH` gated by `MCP_PLAN_WRITES_ENABLED`):

- `GET /api/mcp/v1/plans/current` — returns the current open plan (latest `weekly_plan` with no matching `weekly_report`) plus the grounding bundle the calling model conforms its edits to: athlete profile markdown, canonical plan-generation instructions, last weekly_report narrative, rides done so far in this window. 404 when no open plan exists.
- `PUT /api/mcp/v1/plans/current` — body `{"summary", "narrative", "new_week_end"?, "change_rationale", "user_prompt"?, "source_note"?}`. Snapshots the prior plan state to `plan_revisions` (lazy v1+v2 on the first MCP edit), re-renders `full_html`, updates the reports row. Always runs the always-on validators (summary ≤ 1000 chars, narrative ≥ 300 chars, narrative must contain every ISO date in `[week_start, week_end]`, optional `new_week_end` is extend-only and within 14 days of `week_start`).
- `PATCH /api/mcp/v1/plans/current/end` — body `{"new_week_end", "source_note"?}`. Metadata-only extension; extend-only (rejects shrinking — that's the close-block flow). Snapshots before update.

Agent-driven close-block MCP API (Bearer-gated by `MCP_API_KEY`; `GET` always available, `PUT`s gated by `MCP_CLOSE_BLOCK_ENABLED`). Agent-authored — no server-side Claude call (contrast `POST /api/report/close-block`):

- `GET /api/mcp/v1/block/close-context` — optional query `block_end`, `initial_block_start`. Returns the inferred block window, `bootstrap_required`, `report_exists`/`plan_exists` overwrite warnings, `suggested_plan_window`, the assembled block grounding (`BuildPrompt`), up-to-3 recent report narratives, and the athlete profile markdown.
- `PUT /api/mcp/v1/block/report` — body `{"block_end", "initial_block_start"?, "summary", "narrative", "change_rationale", "user_prompt"?, "source_note"?, "overwrite"?}`. Resolves the window via `ResolveCloseBlockWindow`, validates the report convention (summary ≤ 5 lines, narrative ≥ 300), renders + upserts a `weekly_report`. Window-inference errors and content failures return 400; an existing report for the window without `overwrite=true` returns 409.
- `PUT /api/mcp/v1/block/plan` — body `{"week_start", "week_end", "summary", "narrative", "change_rationale", "user_prompt"?, "source_note"?, "overwrite"?}`. Validates length floors + per-day ISO date anchors + ≤14-day forward window, renders + upserts a `weekly_plan`. An existing plan for `week_start` without `overwrite=true` returns 409.
- `PUT /api/mcp/v1/block/profile` — body `{"markdown", "change_rationale"}`. Validates 8 protected sections + ≥500 chars, backs up the prior profile, overwrites. Returns `{"backup_path", "applied_at"}`.

Not implemented despite older docs:

- `GET /api/profile`
- `POST /api/profile`
- `POST /api/profile/reload`

## Current Rendering Path

The active report/plan rendering path is [`internal/reporting/renderer.go`](/Users/ananchev/Development/cycling-coach/internal/reporting/renderer.go), which builds HTML from an inline template and stores it in `reports.full_html`.

Current user-facing wording intentionally uses `Training Report`, `Training Plan`, and explicit period ranges rather than assuming a fixed calendar week, even though the internal enum values remain `weekly_report` and `weekly_plan`.

Separate from report rendering, the admin UI also exposes modal-only workout views built from [`internal/reporting/ride_view.go`](/Users/ananchev/Development/cycling-coach/internal/reporting/ride_view.go):

- a fixed-width summary row preview
- a per-ride zone-detail preview including power zones, HR zones, cadence distribution, power timeline, and HR timeline

These are admin display helpers only; they do not change the Claude prompt formatting in `internal/reporting/assembler.go`.

## Current Admin Behavior

- workouts are shown primarily by external `wahoo_id`, not internal SQLite row id
- body metrics support backend date filtering
- the admin UI includes a dedicated `Wyze Sync` tab
- the Wyze tab shows mixed manual + Wyze body-metric rows with duplicate-aware delete actions
- body-metrics charts suppress manual rows that duplicate same-day Wyze imports
- the primary report/plan workflow in the UI is `Close Block & Generate Next Plan`
- the close-block workflow infers block start from the day after the latest saved report, with a one-time manual bootstrap start when no prior report exists
- notes can be created from the admin UI as well as edited/deleted there
- workouts expose a FIT time-series CSV download when a FIT file exists
- a placeholder manual workout may appear for a day with no recorded workout; if a real workout arrives later for that day, the placeholder is reconciled away and its notes are moved
- the Reports & Plans table groups artifacts by period: each row pairs the plan and the report sharing the same `week_start` side-by-side (`week_end` may differ when execution extended past the planned 7-day window — the row's displayed end is taken from the report when present, since the report reflects the actual block), with `—` shown when one side hasn't been generated yet; saved system/user prompts are exposed through icons in each cell
- the Progress page exposes KPI snapshots, selected-vs-prior comparison, and a single saved AI interpretation with saved prompts
- the Claude per-ride workout detail currently includes:
  - average cadence in the summary row
  - cadence distribution bands `<70`, `70-85`, `85-100`, `100+`; empty bands are omitted from the rendered line rather than printed as `0%`
  - both power and HR zone timelines when the processed FIT data supports them
  - a `Session structure` block for structured rides (see below)

## Current Ride-Structure Analysis

`analysis.buildWorkStructure` resolves a ride into `warmup` / `work` / `recovery` / `cooldown` blocks, persisted as JSON in `ride_metrics.work_segments` and rendered as the `Session structure` block for Claude and the admin UI.

Key property: **blocks are cut at the ride's own power steps, not at timer pauses.** Segmentation runs over a 30 s centred rolling mean of power (`smoothSeries`, shared with `ComputeZoneTimeline` so both renderings agree on where the steps are), groups samples into runs of roughly constant power, merges runs shorter than 60 s, and then marks a run as `work` when it reaches `workFloorFrac` (0.85) of the ride's peak sustained level. Classification is deliberately **relative, not zone-based** — ERG targets often sit within a few watts of a zone edge, so absolute zones would split identical reps and could read a lead-in as work.

Second key property: **a ride is only labelled when it was actually structured.** `segmentFlatness` measures the duration-weighted coefficient of variation of raw power *inside* each segment. Held targets sit almost still; terrain-driven riding never does, even where its rolling mean happens to plateau. Above `structureMaxCV` (0.15) the segmenter is judged to be slicing a continuum, so no segments are emitted — labelling them `warmup`/`work`/`recovery` would invent a session plan the rider never rode — and drift falls back to the classic whole-ride split. Any timer breaks are still reported, since those are real. Measured across the ride archive the two populations do not overlap (indoor 0.004–0.073, outdoor 0.307–0.651), and note that **Variability Index cannot do this job** — indoor reaches 1.161 while outdoor drops to 1.051.

Consequences worth knowing:

- an indoor ERG session ridden without ever stopping the timer still resolves into its reps; the previous pause-only splitting could not see them
- a `recovery` is an easy stretch *ridden between* efforts (pedalling continues) — distinct from a `pause`, where the timer stopped
- only timer stops ≥ `structureMinPauseSec` (60 s) count as breaks. Shorter blips are ignored, so they neither split a rep nor fragment the zone timelines
- headline `hr_drift_pct` / `decoupling_pct` cover the **work efforts only** — warm-up, recoveries and cool-down are excluded, so the figure is not inflated by the HR step between intensities
- `rep_to_rep_drift` is emitted **only when the first and last work blocks were ridden at comparable power**. Across different intensities the HR difference is an intensity step, not drift, so it is omitted rather than mislabelled
- each block carries `avg_cadence`, which surfaces within-session cadence fade that a whole-ride mean hides
- consecutive non-work blocks of the same kind are merged, so a warm-up ridden as a ramp reads as one warm-up rather than three. Work blocks are never merged — consecutive ones are distinct reps
- structure is persisted only when a ride has something a steady ride wouldn't: ≥ 2 work blocks, or ≥ 1 significant pause. Steady rides store `""` and the headline drift equals the plain whole-effort split
- a variable-power ride with a break stores a **pauses-only** structure: `pauses` populated, `segments` empty. The renderer emits just the break lines for it, and the breaks still splice into the zone timelines
- `reporting.isSteadyRide` excludes rides with **≥ 2 work blocks** from the weekly average drift (not merely rides carrying a structure — a pauses-only structure must not disqualify an unstructured ride, whose drift is exactly what that average wants)

## Current Wyze Behavior

- the main Go app talks to a local Python sidecar instead of the Wyze SDK directly
- the sidecar exposes:
  - `GET /health`
  - `POST /v1/scale-records/query`
- imported Wyze rows are stored in `athlete_notes`
- Wyze idempotency is tracked in `wyze_scale_imports`
- explicit manual-vs-Wyze conflicts are tracked in `wyze_scale_conflicts`
- the admin records table also infers same-day duplicates when split manual rows match a Wyze row, even if no explicit conflict row exists
- the Claude prompt includes structured body metrics for the selected report/plan period:
  - weight
  - body fat
  - muscle mass
  - body water
  - BMR

## Current MCP Integration

Both parts fully implemented (WP0–WP10): the app-side `/api/mcp/v1/*` API, and the MCP server's 10 tools + 4 prompts + hardened OAuth + RFC 9728 discovery + deployment. The live claude.ai connect has been completed against the production deployment (`https://mcp-coach.tonio.cc`); WP10 captures the fixes that bring-up surfaced (CORS + RFC 7591 DCR `redirect_uris` echo). The operator procedure remains in `mcp-server/DEPLOYMENT.md` → "Manual step".

### App side — implemented

- `internal/web/mcp.go` implements all 10 read-only `/api/mcp/v1/*` handlers plus the `mcpBearerAuth` middleware
- `mcpBearerAuth(key)` enforces a static `Authorization: Bearer <key>` when `MCP_API_KEY` is non-empty; empty key = no-op pass-through (local dev)
- the frozen request/response contract is `mcp-server/contract/api.md`; app-side reference is `docs/mcp-api.md`
- DTOs intentionally never select excluded fields: `wahoo_tokens`, `wyze_scale_imports.raw_payload_json`, `reports.system_prompt`, `reports.user_prompt`, `reports.full_html`, any credential/env value
- coverage in `internal/web/mcp_test.go`

### MCP server side — tools and prompts done

- `mcp-server/` is a thin stateless proxy: MCP tool call → `AppClient.Get` → app `/api/mcp/v1/*` → JSON forwarded verbatim as a text result → streamed back
- two security perimeters: OAuth 2.1 (clients → MCP server) and mTLS + Bearer (MCP server → app via Cloudflare edge)
- **WP5 complete**: OAuth hardening — Authorization Code + PKCE only (no HTTP password grant), DCR stub (fixed `client_id`, but echoes the client's `redirect_uris` per RFC 7591 §3.2.1 — see WP10), redirect-URI allowlist (loopback always allowed), per-IP rate limit + failed-password lockout, explicit `alg=HS256` JWT assertion, configurable token TTL
- **WP6 complete**: the 10 tool handlers live in `mcp-server/internal/tools.go` (registered via `addTool` in `server.go`); each builds the app path + query from typed input and proxies through `AppClient.Get`. `get_workout` resolves `wahoo_id`→internal id via the list endpoint; `get_workout`/`get_report` enforce exactly-one-form input. No reshaping — the frozen contract owns the JSON shapes. Coverage in `mcp-server/internal/tools_test.go`
- **WP7 complete**: the 4 prompt handlers live in `mcp-server/internal/prompts.go` (registered in `server.go`). Each returns one `Role:"user"` message that frames the task from its arguments and instructs the model to call its WP6 grounding tools first. Prompt rendering performs no app calls — stays thin/stateless, can't fail on app downtime. Coverage in `mcp-server/internal/prompts_test.go`
- **WP8 complete**: `Dockerfile` + compose `mcp-server` service; RFC 9728 protected-resource metadata (`GET /.well-known/oauth-protected-resource`) and the `WWW-Authenticate: …, resource_metadata="…"` pointer on 401 in `RequireBearer` — the MCP-spec-mandated discovery chain claude.ai follows (closed the §5.3 connectivity blocker). Operator/connector guide in `mcp-server/DEPLOYMENT.md`; smoke test §3 gained a protected-resource check (23 total after WP10). `aud`/`resource` + refresh tokens remain intentionally out (locked §5.3.6/§5.3.4)
- **WP9 complete**: all docs reconciled to the shipped code (spec marked implemented; root + `mcp-server` README/ARCHITECTURE aligned; the manual claude.ai live-connect step documented in `mcp-server/DEPLOYMENT.md`)
- **WP10 complete** (production bring-up fixes, found connecting the live claude.ai connector): (1) `internal/cors.go` — a `CORS` middleware wrapping the whole mux (`internal.CORS(mux)` in `cmd/server/main.go`), answering `OPTIONS` preflight with 204 *before* `RequireBearer` and exposing `WWW-Authenticate`; without it claude.ai's browser fetch is blocked and the connector "can't reach" the server though non-browser clients work. (2) `internal/oauth.go` `Register` now parses the request and echoes `redirect_uris`/`client_name`/`scope` (RFC 7591 §3.2.1) — claude.ai aborts before `/oauth/authorize` if its callback is not confirmed. Smoke test gained a CORS-preflight check and the DCR check now asserts the `redirect_uris` echo. Coverage: `internal/cors_test.go`, extended `internal/oauth_test.go`. The remaining four bring-up issues were deployment config, not code (Cloudflare 2-level-subdomain TLS, NPM upstream IP, and the Ansible-omitted env vars `MCP_PUBLIC_URL` / `MCP_OAUTH_ALLOWED_REDIRECTS` / `MCP_APP_CLIENT_CERT`+`KEY` / `MCP_APP_API_KEY`)
- **Manual, not automatable**: the live claude.ai connect — deploy behind `mcp.<domain>`, set `MCP_OAUTH_ALLOWED_REDIRECTS=https://claude.ai/api/mcp/auth_callback` and `MCP_PUBLIC_URL` to the public origin, run the smoke test against it, then add the custom connector. Watch-item: if a Claude client rejects the connector for advertising no `refresh_token` grant, revisit §5.3.4. Full procedure: `mcp-server/DEPLOYMENT.md` → "Manual step"
- authoritative work-package tracker: `MCP_SERVER_SPEC.md` §13; architecture summary: `mcp-server/ARCHITECTURE.md`
- when changing the contract, both `mcp-server/contract/api.md` and the app-side handlers in `internal/web/mcp.go` must move together, and the `/api/mcp/v1/` version prefix must bump on any breaking change

## Conventions

- Use standard Go formatting
- Wrap errors with context
- Use structured logging with `slog`
- No global application state
- Keep dependencies injected through constructors/struct fields
- Use `context.Context` for external and long-running operations
- Prefer tests alongside the implementation
- Use `database/sql` directly

## Testing

Relevant current coverage exists for:

- Wahoo client, sync, and webhook flows
- FIT parsing
- analysis metrics and processor behavior
- storage CRUD and migrations
- Claude provider and report assembly/orchestration
- profile patching (section finding, patch application, week metrics computation)
- Telegram sender and RPE parsing
- SSE log stream
- read-only MCP API handlers and Bearer auth (`internal/web/mcp_test.go`)

Run (cycling-coach app):

```bash
go test ./...
```

The MCP server is a separate module with its own suite (OAuth token/PKCE/Bearer/alg/rate-limit, AppClient mTLS + error mapping, module-boundary guard):

```bash
cd mcp-server && go test ./...
```

For full-stack local integration testing against `testdata/` while keeping the production hostnames (`coach.tonio.cc`, `mcp.tonio.cc`) — so claude.ai's existing connector exercises the local code — see `scripts/dev/README.md`. The launcher temporarily flips Nginx Proxy Manager's `forward_host` to the laptop, runs app + MCP + Wyze under a named `screen` session, and auto-reverts NPM on detach / exit (plus a remote `at`-scheduled watchdog as a crash-safety fallback). Settings live in `.env.dev` (gitignored) — see `.env.dev.example` for the shape.

## Cleanup Guidance

When cleaning up docs or dead assets:

- align docs to the current implementation
- do not revive outdated design assumptions in docs
- explicitly label inactive assets and stale plans as inactive
- remove dead files only in focused cleanup changes, not mixed with behavior work

Documentation map (keep these in sync with code, code wins):

- `README.md` — user-facing app overview (the two loops); links out, does not duplicate detail
- `ARCHITECTURE.md` — implementation-aligned app architecture
- `docs/api.md` — full HTTP route table + curl examples
- `docs/mcp-api.md` — app-side `/api/mcp/v1/*` endpoint reference
- `mcp-server/README.md` — MCP server capabilities, config, deployment
- `mcp-server/ARCHITECTURE.md` — MCP server internals (topology, proxy design, security)
- `mcp-server/DEPLOYMENT.md` — deploy, reverse proxy, Claude discovery handshake, connector setup
- `mcp-server/contract/api.md` — frozen `/api/mcp/v1/*` integration contract
- `mcp-server/cmd/smoketest/README.md` — end-to-end trust-chain smoke test
- `MCP_SERVER_SPEC.md` — MCP design spec + work-package tracker
- `wyze_sidecar/README.md` — sidecar API, config, rationale
- `scripts/dev/README.md` — local integration-testing launcher (NPM flip + screen session); deploy notes for the NPM-host watchdog live in `scripts/dev/watchdog-deploy.md`

When a section grows long or technical, prefer extracting it to the matching doc above and cross-linking, rather than expanding the user-facing README.
