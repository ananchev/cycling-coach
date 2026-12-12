# cycling-coach

**Your personal AI cycling coach that actually closes the loop.**

Most training apps show you charts and leave you to figure out what they mean.
cycling-coach does the coaching: it watches your rides, listens to how you felt,
tracks your body, and — when you close a training block — Claude writes you a
real coach's report and your next plan, grounded in your *actual* data and your
long-term goals.

And now you can just **talk to it from [claude.ai](https://claude.ai)**: "How's
my form trending?", "How should I pace Saturday's climb?", "Was last week on
plan?" — answered from your real numbers.

> This is my first vibe-coded app. The implementation was still reviewed
> carefully for architecture, code patterns, and runtime behavior — but it
> started from that workflow and keeps that spirit. When docs and code differ,
> the code is the source of truth.

---

## What you get

- 🚴 **Hands-off ride ingestion** — connect Wahoo once; rides flow in by webhook and sync, FIT files download automatically
- 📊 **Real metrics, computed for you** — NP, IF, TSS, TRIMP, HR drift, decoupling, power/HR zone distribution, cadence bands — per ride, no spreadsheets
- 📝 **Context that matters** — drop a note or a weight from Telegram in seconds: "legs cooked", "travel day", "felt amazing"
- 🧠 **A coach with memory** — a living athlete profile carries your goals, constraints, zones, and history into every analysis
- 📈 **Block reports + next plans, written by Claude** — close a block and get a finished-block review *and* your next 7-day plan in one step
- ⚖️ **Body trends without manual entry** — Wyze scale data imported and de-duplicated automatically
- 💬 **Conversational access from Claude** — an MCP server lets claude.ai, Claude Desktop, or Claude Code reason over everything above

---

## How it works: two loops

cycling-coach runs on two complementary loops. The **coaching loop** changes
your training; the **conversation loop** deepens your understanding. They share
the same athlete profile, so an insight from one feeds the other.

### Loop 1 · Coaching — structured, produces your plan

A closed training-block cycle. Each block's review feeds the next block's plan,
so you never generate isolated, context-free reports.

```mermaid
flowchart LR
    P([Athlete Profile]) --> E[Execute the block]
    E --> D[Workouts · Notes · Body metrics]
    D --> R[Block Report · Claude]
    R --> N[Next Plan · Claude]
    N --> E
    R -. refreshes .-> P
```

1. **Maintain your profile** — goals, constraints, zones, philosophy, current phase. The coach's long-term memory.
2. **Execute the block** — just ride; workouts arrive from Wahoo on their own.
3. **Explain real life** — add notes and body metrics so Claude knows *why* a session went the way it did.
4. **Close the block** — Claude reviews compliance, workout quality, fatigue signals, and trends.
5. **Get the next plan** — built from that fresh review plus any clarifications ("travelling Tuesday, keep Wednesday short").

Closing a block **automatically patches** the profile (rolling recent-weeks
table, milestone statuses, last-updated date) so the next plan always has fresh
context. You can also trigger a full **profile evolution** that rewrites the
long-term narrative from recent reports.

### Loop 2 · Conversation — on demand, produces understanding

Open-ended chat from [claude.ai](https://claude.ai), Claude Desktop, or Claude
Code, grounded in your real history through the MCP server. No artifacts, no
ceremony — ask whenever you're curious.

```mermaid
flowchart LR
    Q[You ask Claude] --> M[MCP server]
    M --> G[Your real data<br/>rides · metrics · reports · profile]
    G --> A[Grounded answer]
    A --> Q
```

- *"How is my aerobic efficiency trending over the last 8 weeks?"*
- *"Given my current shape, how should I pace a long outdoor climb?"*
- *"Was last week's block consistent with the plan? What should change?"*
- *"What gearing makes sense for my goals and terrain?"*
- *"Explain physiologically what happened in Saturday's ride."*

The MCP server exposes **10 read-only tools** (workouts, ride detail, zone
config, block context, progress KPIs, notes, body metrics, reports, athlete
profile) and **4 prompt templates**, authenticated with OAuth 2.1 so it's safe
to reach from anywhere. An answer here often surfaces something worth a profile
edit or a note — which the coaching loop then bakes into your next report and
plan. That's how the two loops feed each other.

→ Capabilities, setup, and deployment: **[`mcp-server/README.md`](mcp-server/README.md)**

---

## How you actually use it

### 1. Connect Wahoo once

Open `/wahoo/authorize`, complete the OAuth flow. Done — rides now arrive
automatically by webhook and sync.

### 2. Live in the admin UI

`/admin` is mission control: review workouts and processing state, trigger sync
/ FIT processing, close blocks, send reports to Telegram, review progress KPIs,
edit or evolve the profile, and watch logs stream live.

### 3. Keep daily context current

From Telegram: `/ride <text>`, `/note <text>`, `/weight <kg>`, `/bodyfat <pct>`,
`/muscle <kg>`, `/profile`, `/profile set`. Entries auto-link to your most
recent workout. No workout by 23:50 local? A placeholder day is created so the
timeline stays complete (and is reconciled away if a real ride shows up later).

Rides from third-party apps (e.g. Rouvy) reach Wahoo's API without data or a FIT
file. Send the exported `.fit` to the bot (optionally captioned `/fit <wahoo_id>`)
to attach and analyse it.

### 4. Close blocks, get coached

Hit **Close Block & Generate Next Plan**. The app generates the finished-block
report, patches your profile, and produces the next 7-day plan — one click,
runs in the background, results in a few minutes (watch the Logs tab). Review
the rendered HTML; optionally send the summary to Telegram.

### 5. Chat with your data (optional)

Connect the MCP server to claude.ai, Claude Desktop, or Claude Code and just
talk — *"how's my form?"*, *"pace this climb for me"*, *"was last week on
plan?"* — answered from your real numbers, no UI required. This is the
conversation loop in practice: a quick question instead of a full block close.
One-time setup and the OAuth connect flow are in
**[`mcp-server/README.md`](mcp-server/README.md)**.

---

## What it tracks

| Source | What comes in | How |
|--------|---------------|-----|
| **Wahoo** | Workouts + FIT files | OAuth, webhook, scheduled sync |
| **FIT files** | Per-ride metrics & zone timelines | Local parsing + analysis pipeline |
| **Telegram** | Ride RPE, notes, body metrics | Inbound bot commands |
| **Wyze scale** | Weight, body fat, muscle, water, BMR | Python sidecar — see [`wyze_sidecar/README.md`](wyze_sidecar/README.md) |
| **You** | Goals, constraints, coaching guidance | The markdown athlete profile |

---

## Quick start

```bash
cp .env.example .env        # fill in Wahoo + Anthropic at minimum
docker compose up -d
```

On first startup the database is created and migrated, the FIT directory is
made, the default athlete profile is installed, and athlete config defaults are
seeded. Then:

```text
1. Open http://localhost:8080/wahoo/authorize  → complete Wahoo auth
2. Open http://localhost:8080/admin            → start coaching
```

`docker compose up -d` brings up four services: the app, the Wyze sidecar, and
the MCP server. Each is independently optional via configuration.

---

## Configuration

Copy `.env.example` to `.env` and fill in what you need. The minimum for useful
operation is **Wahoo** (ingestion) and **Anthropic** (`ANTHROPIC_API_KEY`, for
reports and plans). Telegram and Wyze are optional and disable themselves
cleanly when unconfigured. The scheduler is dormant unless its `CRON_*`
variables are set (one fixed 23:50 placeholder-workout job always runs).

The MCP server has its own config — see
[`mcp-server/.env.example`](mcp-server/.env.example) and
[`mcp-server/README.md`](mcp-server/README.md).

**Tuning the coach's prompts and model.** Every Claude call has a baked-in default prompt. Drop a same-named `.md` file under `PROMPTS_PATH` (default `/data/prompts`) to override it — the file is re-read on every Claude call, so edits apply on the next request with no reload step. The **Prompts** admin tab lists every template and shows whether each one is the default or an override. The Anthropic model is `ANTHROPIC_MODEL` globally, with optional per-capability overrides (`ANTHROPIC_MODEL_REPORT`, `_PLAN`, `_PROGRESS`, `_PROFILE_EVOLVE`, `_PROFILE_PATCH`). Details: [`CLAUDE.md`](CLAUDE.md) → "Current Prompt Templating".

→ Full variable list: **[`.env.example`](.env.example)** · behavior and runtime
wiring: **[`ARCHITECTURE.md`](ARCHITECTURE.md)**

---

## Going deeper

This README is the user's-eye view. The technical detail lives in focused,
cross-linked docs:

| Document | What's inside |
|----------|---------------|
| [`ARCHITECTURE.md`](ARCHITECTURE.md) | Implementation-aligned architecture: packages, startup wiring, data model, scheduler, runtime features |
| [`docs/api.md`](docs/api.md) | Full HTTP route table + curl examples |
| [`docs/mcp-api.md`](docs/mcp-api.md) | The `/api/mcp/v1/*` read-only endpoints the MCP server consumes |
| [`mcp-server/README.md`](mcp-server/README.md) | MCP server — what you can ask, tool/prompt catalog, configuration, deployment |
| [`mcp-server/ARCHITECTURE.md`](mcp-server/ARCHITECTURE.md) | MCP server internals — topology, thin-proxy design, security model, request flow |
| [`mcp-server/DEPLOYMENT.md`](mcp-server/DEPLOYMENT.md) | Deploy the MCP server + connect it to Claude (reverse proxy, discovery, troubleshooting) |
| [`mcp-server/cmd/smoketest/README.md`](mcp-server/cmd/smoketest/README.md) | End-to-end trust-chain smoke test (22 checks) |
| [`wyze_sidecar/README.md`](wyze_sidecar/README.md) | Wyze body-metrics sidecar — API, config, why it exists |
| [`CLAUDE.md`](CLAUDE.md) | Repo conventions and guidance for working in this codebase |

---

## Development

```bash
make dev      # run locally
make test     # go test ./...
make lint
make build
make run
```

Report HTML is rendered by inline Go in
[`internal/reporting/renderer.go`](internal/reporting/renderer.go) and stored in
SQLite. Schema and migrations live in
[`internal/storage/db.go`](internal/storage/db.go).
