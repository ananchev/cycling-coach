# Dev Helpers — Design (not yet implemented)

Forward-looking spec captured before the build starts. Decisions under
"Locked decisions" are settled — only revisit them with evidence from the
build that they were wrong.

## Goal

Run a full local stack (cycling-coach app + MCP server + Wyze sidecar)
against `testdata/` fixtures with **the same URLs prod uses**, by flipping
Nginx Proxy Manager's upstream from the prod server to the developer's
laptop and back. Integration-test the same flows claude.ai exercises in
prod without re-registering connectors or standing up separate hostnames.

## Locked decisions

| # | Decision | Why |
|--|--|--|
| 1 | **In-place NPM flip**, not a persistent dev hostname | Same URLs as prod → same claude.ai connector, same OAuth callbacks, no parallel hostname plumbing. Risk of "forgot to flip back" is mitigated by gates 4 + 5 below. |
| 2 | **Direct IP** to laptop — LAN at home, VPN subnet remote | No Tailscale/tunnel needed; the user's existing VPN already covers the off-network case. Script auto-detects the laptop's IP against `LAPTOP_SUBNETS` prefixes in `.env.dev`. |
| 3 | **Wahoo skipped locally** | `WAHOO_*` left empty in `.env.dev`. Stray webhook traffic during the flip window is rejected (secret mismatch → 401). `testdata/cycling.db` already has historical workouts so the data plane is read-only. |
| 4 | **MCP exercised full-chain via NPM** | claude.ai → `mcp.tonio.cc` → NPM (flipped) → laptop:8091 → laptop:8080. Tests OAuth, DCR, tool calls end-to-end. mTLS is skipped between MCP server and app (no client cert in `.env.dev`); app's `MCP_API_KEY` is empty locally. |
| 5 | **`screen` with named windows** as the process supervisor | `coach-dev` session with windows `app`, `mcp`, `wyze`. Foreground-attached so the EXIT/INT trap stays alive and the auto-revert fires on detach or session end. Preinstalled on macOS, zero new dep. |
| 6 | **Auto-revert with belt-and-suspenders** | Local trap (Ctrl-C, EXIT) + remote scheduled flip-back on NPM host via `at` as a fallback for "laptop crashed mid-session". |
| 7 | **Scripts checked into git under `scripts/dev/`**; only `.env.dev` is ignored | Reusable across machines; secrets isolated. `scripts/dev/` is outside the existing `run*.sh` ignore pattern so it's tracked by default. |

## File layout

```
scripts/dev/
  README.md          – how to set up + use (committed)
  up.sh              – main launcher; flips NPM, spawns screen, schedules watchdog (committed)
  npm-flip.sh        – callable standalone; reads/writes NPM proxy-host upstreams (committed)
  watchdog.sh        – installed on NPM host once, fired remotely via at (committed)

.env.dev.example     – template at repo root (committed)
.env.dev             – actual secrets + LAPTOP_SUBNETS + proxy IDs (gitignored)
.gitignore           – add `.env.dev` alongside existing `.env`

mcp-server/
  run-server.sh      – existing; secrets migrated to .env.dev, file slimmed or deleted
```

## What each script does

### `scripts/dev/up.sh`

Single launcher, blocking. Argument shape:

```
./scripts/dev/up.sh [--flip-npm laptop|prod] [--no-mcp] [--no-wyze] [--max-runtime DURATION]
```

Flow:

1. `set -a; source .env.dev; set +a` — pulls every variable into the env
   without exporting credentials to shell history.
2. **Detect laptop IP**: scan `ifconfig` / `ipconfig getifaddr en0…enN`
   for the first interface IP that starts with any prefix in
   `LAPTOP_SUBNETS` (space-separated). Bail with a clear error if none
   match. Override with `--ip <addr>`.
3. **Flip NPM** (if `--flip-npm laptop`): call `npm-flip.sh laptop $IP`
   for both `NPM_COACH_PROXY_ID` and `NPM_MCP_PROXY_ID`. Save each
   proxy host's prior `forward_host` to `tmp/coach-dev.rollback.json`
   so the script doesn't need a hard-coded prod IP.
4. **Schedule remote watchdog** (if `--max-runtime` given or default 2h):
   SSH into `NPM_SSH_HOST` and `echo '/usr/local/bin/coach-dev-flip-prod' | at now + 2 hours`.
   Save the job ID returned by `at` so the trap can cancel it on clean
   exit (`atrm`).
5. **Spawn screen session** `coach-dev` with three windows:
   - `app`  →  `go run ./cmd/server`
   - `mcp`  →  `cd mcp-server && go run ./cmd/server`
   - `wyze` →  `cd wyze_sidecar && python app.py`
   Each gets the per-process env from `.env.dev` (different subsets).
6. **Register trap**: `trap cleanup INT TERM EXIT`. `cleanup`:
   a. `screen -S coach-dev -X quit` (kill all processes)
   b. `npm-flip.sh prod` for both proxies (reads `tmp/coach-dev.rollback.json`)
   c. SSH + `atrm $JOB_ID` to cancel the scheduled watchdog
   d. Delete `tmp/coach-dev.rollback.json`
7. **Block in foreground**: `screen -r coach-dev`. Returns on detach
   (Ctrl-A d) or when all windows exit. The trap fires.

### `scripts/dev/npm-flip.sh`

Standalone, callable from `up.sh` or directly. Three modes:

```
npm-flip.sh laptop <ip>            # save current upstream, flip both to <ip>
npm-flip.sh prod                   # restore from tmp/coach-dev.rollback.json
npm-flip.sh status                 # print current upstream for each managed proxy
```

NPM API calls (all hit `$NPM_BASE_URL` from `.env.dev`):

```
# Get bearer token
POST /api/tokens
  { "identity": "$NPM_IDENTITY", "secret": "$NPM_SECRET" }
→ { "token": "<jwt>", "expires": "<iso>" }

# Read proxy host config
GET /api/nginx/proxy-hosts/$id
→ { ..., "forward_host": "...", "forward_port": ..., "forward_scheme": "...", ... }

# Update upstream
PUT /api/nginx/proxy-hosts/$id
  (full body with forward_host swapped)
→ updated proxy host
```

Saves the prior `forward_host` for each managed proxy ID into one JSON file
so the prod IP isn't hardcoded — survives prod-server IP changes.

Implementation: pure `bash` + `curl` + `jq`. No Go dep needed; the NPM
surface area is three calls.

### `scripts/dev/watchdog.sh` (installed on NPM host)

One-time install on the NPM host: `scp scripts/dev/watchdog.sh
npm-host:/usr/local/bin/coach-dev-flip-prod && chmod +x …`.

The installed script reads `/etc/coach-dev/npm.env` (NPM creds + the two
managed proxy IDs + a rollback JSON path) and:

1. POSTs `/api/tokens` to mint a JWT
2. For each managed proxy ID: PUTs the proxy host back to the saved
   `forward_host` (read from the rollback JSON path)
3. Logs to syslog (`logger -t coach-dev-watchdog "auto-reverted"`) so the
   user can see in `journalctl` that it fired

`up.sh` triggers it via `at now + <runtime>` over SSH; the trap cancels
the queued job with `atrm` on clean exit. The watchdog therefore only
fires when `up.sh` failed to cancel it — which is exactly the "laptop
crashed / network dropped / user closed the lid for the night" case.

## `.env.dev` shape

Committed template at the repo root: `.env.dev.example`. Actual
`.env.dev` is gitignored.

```sh
# ── Laptop reachability ──────────────────────────────────────────────
# Space-separated IPv4 prefixes; up.sh picks the first matching interface IP.
LAPTOP_SUBNETS="192.168.1. 10.8.0."

# ── NPM API ──────────────────────────────────────────────────────────
NPM_BASE_URL=http://npm-host.local:81
NPM_IDENTITY=admin@example.com
NPM_SECRET=...
NPM_COACH_PROXY_ID=12
NPM_MCP_PROXY_ID=13
NPM_SSH_HOST=npm-host.local           # for at-based watchdog scheduling
NPM_SSH_USER=ops

# ── Local cycling-coach app ──────────────────────────────────────────
# Wahoo skipped locally (gate #3) — leave all three blank.
WAHOO_CLIENT_ID=
WAHOO_CLIENT_SECRET=
WAHOO_WEBHOOK_SECRET=

WYZE_SIDECAR_URL=http://localhost:5001
TELEGRAM_BOT_TOKEN=
TELEGRAM_CHAT_ID=

ANTHROPIC_API_KEY=...                 # same key as prod is fine
ANTHROPIC_MODEL=claude-sonnet-4-20250514

SERVER_ADDR=:8080
BASE_URL=https://coach.tonio.cc
DATABASE_PATH=./testdata/cycling.db
FIT_FILES_PATH=./testdata/fit_files/
ATHLETE_PROFILE_PATH=./testdata/athlete-profile.md
PROMPTS_PATH=./testdata/prompts

MCP_API_KEY=                          # empty locally → MCP server reaches app without Bearer
MCP_PROMPT_WRITES_ENABLED=true        # exercise write flows in integration tests
MCP_WRITABLE_PROMPTS=all
MCP_PLAN_WRITES_ENABLED=true

# ── Local MCP server ─────────────────────────────────────────────────
MCP_APP_BASE_URL=http://localhost:8080
MCP_APP_CLIENT_CERT=                  # no mTLS locally
MCP_APP_CLIENT_KEY=
MCP_APP_API_KEY=                      # matches MCP_API_KEY above (empty)
MCP_OAUTH_USER=anton
MCP_OAUTH_PASSWORD=...
MCP_OAUTH_SIGNING_KEY=...             # MUST match the value the prod connector was registered against
MCP_OAUTH_ALLOWED_REDIRECTS=https://claude.ai/api/mcp/auth_callback
MCP_HTTP_ADDR=:8091
MCP_PUBLIC_URL=https://mcp.tonio.cc   # the prod URL — same one claude.ai resolves
MCP_PROMPT_WRITES_ENABLED=true
MCP_PLAN_WRITES_ENABLED=true

# ── Wyze sidecar ─────────────────────────────────────────────────────
WYZE_EMAIL=
WYZE_PASSWORD=
WYZE_KEY_ID=
WYZE_API_KEY=
WYZE_TOTP_KEY=
```

Note the deliberate detail in gate 4: `MCP_PUBLIC_URL` and
`MCP_OAUTH_SIGNING_KEY` match the prod values so claude.ai's existing
connector accepts tokens issued by the local MCP server. This is the
load-bearing trick that makes the in-place flip work end-to-end.

## `.gitignore` adjustment

Add one line:

```
.env.dev
```

The existing `run*.sh` blanket stays — `scripts/dev/` is a different path
and isn't covered.

## Cleanup of existing files

`mcp-server/run-server.sh` currently inlines `MCP_APP_API_KEY`,
`MCP_OAUTH_USER`, `MCP_OAUTH_PASSWORD`, and `MCP_OAUTH_SIGNING_KEY` in
plaintext. Two acceptable end states:

- **Delete it** in favour of `scripts/dev/up.sh --no-app --no-wyze` (only
  spawns the `mcp` window). Adds an option to up.sh.
- **Slim it** to a one-liner: `set -a; source ../.env.dev; set +a; go run
  ./cmd/server/`. Keeps the affordance of "I just want the MCP server
  with one command".

Pick whichever fits muscle memory better; both work.

## Prerequisites the operator must have ready

- NPM admin credentials with API access enabled (default: yes; check
  `Settings → Default Site` is configured)
- SSH access to the NPM host with passwordless auth (so the at-job
  scheduling doesn't prompt)
- `at` available on the NPM host (`apt install at` on Debian/Ubuntu;
  `atd` running)
- `jq` available on the laptop (used by `npm-flip.sh` for JSON munging)
- `screen` available on the laptop (preinstalled on macOS)

## Build checklist (when ready)

1. Add `scripts/dev/.gitkeep` and `scripts/dev/README.md` so the folder
   lands in git first; commit.
2. Add `.env.dev.example` at repo root; add `.env.dev` to `.gitignore`.
3. Implement `scripts/dev/npm-flip.sh` (token → read → save rollback →
   PUT) with the three modes laptop/prod/status. Verify by hand against
   the real NPM before wiring it into `up.sh`.
4. Implement `scripts/dev/watchdog.sh` for installation on the NPM host;
   document the one-time `scp` + chmod step in the README.
5. Implement `scripts/dev/up.sh` — env load, IP detect, npm-flip, screen
   spawn, watchdog schedule, trap-based cleanup.
6. Migrate `mcp-server/run-server.sh` secrets to `.env.dev`; either delete
   or slim the file.
7. Manual integration test:
   - `./scripts/dev/up.sh --flip-npm laptop` from home (LAN IP path)
   - claude.ai chat: verify a read tool (`list_workouts`) and a write
     tool (`update_prompt`) both fire end-to-end
   - Ctrl-A d to detach → confirm npm-flip prod fired in the script output
   - Repeat from a VPN-connected location
   - Crash test: kill `up.sh` with `kill -9`; wait `<max-runtime>`;
     confirm the NPM host watchdog fired (check syslog)
8. Update `CLAUDE.md`'s "Current Config Surface" with the new env
   variables and a brief mention of the dev workflow.
9. When the work lands, delete this file (build-plan, not long-lived
   design doc — same convention as the recently-removed
   `docs/plans/mcp-plan-update.md`).

## Out of scope (for later, if useful)

- Persistent dev hostname (the option you rejected at Q1). The structure
  here doesn't preclude adding it later — `npm-flip.sh` already
  parameterizes over proxy IDs, so a second pair of dev-hostname IDs
  would be a config change, not a code change.
- Auto-reachability watchdog: a daemon on the NPM host that pings the
  laptop every 30s and flips back after N consecutive misses. The
  at-based time watchdog handles the "I forgot" case; the reachability
  variant handles "laptop went silent unexpectedly" which is rarer.
- IDE integration (VSCode tasks, JetBrains run configurations) — easy to
  add once the shell layer is stable.
