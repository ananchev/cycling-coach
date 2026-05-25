# scripts/dev — local integration testing

Run a full local stack (cycling-coach app + MCP server + Wyze sidecar) against
`testdata/` while pointing the **production hostnames** (`coach.tonio.cc`,
`mcp-coach.tonio.cc`) at the developer's laptop, so claude.ai's existing connector
exercises the local code end-to-end.

Mechanism: temporarily flip Nginx Proxy Manager's `forward_host` for the two
proxy hosts to the laptop's LAN/VPN IP, run the three processes under a named
`screen` session, and auto-revert NPM when the session ends. A scheduled
watchdog on the NPM host (fired via `at`) flips back unconditionally after
`--max-runtime` as a fallback for laptop crash / lid close / network drop.

The full design is in `docs/plans/dev-helpers.md` (locked decisions, defence
gates, file responsibilities).

## Prerequisites

- macOS or Linux laptop with `bash`, `curl`, `jq`, `screen`, `ssh`
- NPM admin user with API access; passwordless SSH to the NPM host
- `at` available on the NPM host (`apt install at`; service `atd` enabled)
- One-time install of `watchdog.sh` on the NPM host — see
  [`watchdog-deploy.md`](./watchdog-deploy.md). The NPM container is managed
  by a separate Ansible codebase, so this README hands you the artefact and
  config shape; the actual deploy lands in that repo.

## First-time setup

```sh
cp .env.dev.example .env.dev
$EDITOR .env.dev    # fill in NPM creds, proxy IDs, OAuth signing key, …
```

The load-bearing detail in `.env.dev`: `MCP_PUBLIC_URL` and
`MCP_OAUTH_SIGNING_KEY` **must match the production values**. claude.ai's
connector is registered against `mcp-coach.tonio.cc` and signed tokens with the
prod signing key; the local MCP server has to issue tokens the same connector
accepts, or the OAuth handshake reopens and you waste a session.

## Usage

```sh
# Default: flip NPM, spawn all three windows, schedule 2h watchdog
./scripts/dev/start-dev-stack.sh

# Subset (e.g. only MCP + app, skip wyze sidecar)
./scripts/dev/start-dev-stack.sh --no-wyze

# Different watchdog ceiling
./scripts/dev/start-dev-stack.sh --max-runtime "30 minutes"

# Run locally without touching NPM (testing process wiring only)
./scripts/dev/start-dev-stack.sh --no-flip

# Force a specific laptop IP (overrides LAPTOP_SUBNETS detection)
./scripts/dev/start-dev-stack.sh --ip 10.8.0.42
```

After the session attaches:

- `Ctrl-A 0/1/2` to switch between `app`, `mcp`, `wyze` windows
- `Ctrl-A d` to detach → `start-dev-stack.sh` returns → NPM auto-reverts, watchdog cancelled
- `screen -r coach-dev` to re-attach from another terminal

## Manual flip / inspection

`npm-flip.sh` is callable standalone. Useful for recovery if a session was
killed `-9` and the watchdog hasn't fired yet:

```sh
./scripts/dev/npm-flip.sh status          # what does NPM currently point at?
./scripts/dev/npm-flip.sh prod            # restore from tmp/coach-dev.rollback.json
./scripts/dev/npm-flip.sh laptop 10.8.0.42
./scripts/dev/npm-flip.sh --dry-run laptop 10.8.0.42   # print actions only
```

## Files

| File | Purpose |
|--|--|
| `start-dev-stack.sh` | Main launcher: env, IP detect, NPM flip, screen, watchdog, trap |
| `npm-flip.sh` | Standalone NPM upstream CLI (laptop / prod / status) |
| `watchdog.sh` | Runs on NPM host; reverts NPM via `at`-scheduled trigger |
| `watchdog-deploy.md` | How to install `watchdog.sh` on the NPM host |
