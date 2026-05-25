#!/usr/bin/env bash
# scripts/dev/start-dev-stack.sh — main launcher.
#
# Flips NPM upstreams to the laptop, spawns a `coach-dev` screen session
# with app/mcp/wyze windows, schedules a remote watchdog as a fallback,
# and auto-reverts NPM on detach / exit.
#
# Usage: ./scripts/dev/start-dev-stack.sh [--no-flip] [--no-mcp] [--no-wyze]
#                            [--ip <addr>] [--max-runtime <duration>]
#
# Reads .env.dev at the repo root.

set -euo pipefail

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
cd "$REPO_ROOT"

FLIP=1
RUN_MCP=1
RUN_WYZE=1
IP_OVERRIDE=""
MAX_RUNTIME="2 hours"

usage() { sed -n '1,12p' "$0"; }

while [[ $# -gt 0 ]]; do
  case "$1" in
    --no-flip)     FLIP=0 ;;
    --no-mcp)      RUN_MCP=0 ;;
    --no-wyze)     RUN_WYZE=0 ;;
    --ip)          IP_OVERRIDE="${2:?}"; shift ;;
    --max-runtime) MAX_RUNTIME="${2:?}"; shift ;;
    -h|--help)     usage; exit 0 ;;
    *) echo "start-dev-stack.sh: unknown arg: $1" >&2; usage; exit 2 ;;
  esac
  shift
done

if [[ ! -f .env.dev ]]; then
  echo "start-dev-stack.sh: missing .env.dev — copy .env.dev.example and fill it in" >&2
  exit 2
fi
set -a
# shellcheck disable=SC1091
source .env.dev
set +a

log() { echo "[start-dev-stack.sh] $*"; }

# ─── detect laptop IP ────────────────────────────────────────────────────
detect_ip() {
  if [[ -n "$IP_OVERRIDE" ]]; then
    echo "$IP_OVERRIDE"
    return
  fi
  : "${LAPTOP_SUBNETS:?LAPTOP_SUBNETS not set in .env.dev (e.g. \"192.168.1. 10.8.0.\")}"
  local addrs
  addrs="$(ifconfig 2>/dev/null | awk '/inet / && $2 != "127.0.0.1" {print $2}')"
  local prefix a
  for prefix in $LAPTOP_SUBNETS; do
    for a in $addrs; do
      [[ "$a" == "$prefix"* ]] && { echo "$a"; return; }
    done
  done
  echo "start-dev-stack.sh: no interface IP matches LAPTOP_SUBNETS ($LAPTOP_SUBNETS)" >&2
  echo "       available: $(echo $addrs)" >&2
  exit 2
}

LAPTOP_IP="$(detect_ip)"
log "laptop IP: $LAPTOP_IP"

mkdir -p tmp
ROLLBACK_FILE="tmp/coach-dev.rollback.json"
AT_JOB=""

# ─── flip NPM (and push rollback + schedule watchdog) ────────────────────
if (( FLIP )); then
  log "flipping NPM upstreams to $LAPTOP_IP"
  ROLLBACK_FILE="$ROLLBACK_FILE" \
    "$REPO_ROOT/scripts/dev/npm-flip.sh" laptop "$LAPTOP_IP"

  if [[ -n "${NPM_SSH_HOST:-}" ]]; then
    SSH_TARGET="${NPM_SSH_USER:+$NPM_SSH_USER@}$NPM_SSH_HOST"
    REMOTE_ROLLBACK="${NPM_REMOTE_ROLLBACK_PATH:-/var/lib/coach-dev/rollback.json}"

    # If NPM_DOCKER_CONTAINER is set, run all remote commands inside that
    # container via `docker exec` after the SSH hop. Lets the watchdog
    # live inside the NPM container (with its own `at`, `atd`, `jq`, `curl`).
    NPM_CONT="${NPM_DOCKER_CONTAINER:-}"

    if [[ -n "$NPM_CONT" ]]; then
      log "uploading rollback to $SSH_TARGET:[$NPM_CONT]:$REMOTE_ROLLBACK"
      ssh "$SSH_TARGET" "docker exec -i '$NPM_CONT' tee '$REMOTE_ROLLBACK' >/dev/null" < "$ROLLBACK_FILE"

      log "scheduling watchdog inside $NPM_CONT (max-runtime: $MAX_RUNTIME)"
      AT_OUTPUT="$(ssh "$SSH_TARGET" \
        "docker exec -i '$NPM_CONT' bash -lc 'echo /usr/local/bin/coach-dev-flip-prod | at now + $MAX_RUNTIME'" 2>&1)" || true
    else
      log "uploading rollback to $SSH_TARGET:$REMOTE_ROLLBACK"
      ssh "$SSH_TARGET" "cat > '$REMOTE_ROLLBACK'" < "$ROLLBACK_FILE"

      log "scheduling watchdog (max-runtime: $MAX_RUNTIME)"
      AT_OUTPUT="$(ssh "$SSH_TARGET" \
        "echo /usr/local/bin/coach-dev-flip-prod | at now + $MAX_RUNTIME" 2>&1)" || true
    fi
    AT_JOB="$(echo "$AT_OUTPUT" | awk '/^job/ {print $2}' | head -1)"
    log "watchdog at-job: ${AT_JOB:-(unknown — check atq on $NPM_SSH_HOST${NPM_CONT:+ inside $NPM_CONT})}"
  else
    log "NPM_SSH_HOST not set — skipping remote watchdog (you have NO crash safety)"
  fi
fi

# ─── cleanup trap ────────────────────────────────────────────────────────
cleanup() {
  local ec=$?
  echo
  log "cleanup…"
  screen -S coach-dev -X quit 2>/dev/null || true

  # `screen -X quit` kills the window's bash shell, but the `go run` it
  # spawned builds + execs the server as a *child* — that grandchild
  # outlives the screen window and keeps :8088 / :8091 bound. Reap them
  # explicitly so the next `start-dev-stack.sh` invocation doesn't trip over a stale
  # listener.
  pkill -f 'coach-dev-server|coach-dev-mcp' 2>/dev/null || true
  pkill -f 'wyze_sidecar/app\.py' 2>/dev/null || true

  if (( FLIP )); then
    log "reverting NPM"
    ROLLBACK_FILE="$ROLLBACK_FILE" \
      "$REPO_ROOT/scripts/dev/npm-flip.sh" prod || log "WARN: revert failed — run 'npm-flip.sh prod' manually"

    if [[ -n "$AT_JOB" && -n "${NPM_SSH_HOST:-}" ]]; then
      SSH_TARGET="${NPM_SSH_USER:+$NPM_SSH_USER@}$NPM_SSH_HOST"
      if [[ -n "${NPM_DOCKER_CONTAINER:-}" ]]; then
        ATRM_CMD="docker exec '$NPM_DOCKER_CONTAINER' atrm $AT_JOB"
      else
        ATRM_CMD="atrm $AT_JOB"
      fi
      if ssh "$SSH_TARGET" "$ATRM_CMD" 2>/dev/null; then
        log "watchdog at-job $AT_JOB cancelled"
      else
        log "watchdog at-job $AT_JOB not cancelled (likely already fired or expired); NPM is already at prod state"
      fi
    fi
  fi
  exit "$ec"
}
trap cleanup INT TERM HUP EXIT

# ─── spawn screen session ────────────────────────────────────────────────
screen -S coach-dev -X quit 2>/dev/null || true

# Banner string surfaced on the admin UI top bar. We use the laptop's
# hostname rather than its IP so privacy extensions (Brave Shields,
# uBlock, etc.) don't strip the element as a WebRTC-leak countermeasure.
# Overrides any APP_ENV value in .env.dev.
BANNER_ENV="${APP_ENV:-dev} hosted from $(hostname -s)"

screen -dmS coach-dev -t app bash -c "
  cd '$REPO_ROOT'
  set -a; source .env.dev; set +a
  export APP_ENV='$BANNER_ENV'
  echo '[app] building cycling-coach (fresh binary every run)…'
  go build -o /tmp/coach-dev-server ./cmd/server || { echo 'BUILD FAILED'; exec bash; }
  echo '[app] starting cycling-coach with APP_ENV=$BANNER_ENV'
  exec /tmp/coach-dev-server
"

if (( RUN_MCP )); then
  screen -S coach-dev -X screen -t mcp bash -c "
    cd '$REPO_ROOT/mcp-server'
    set -a; source '$REPO_ROOT/.env.dev'; set +a
    export APP_ENV='$BANNER_ENV'
    echo '[mcp] building MCP server (fresh binary every run)…'
    go build -o /tmp/coach-dev-mcp ./cmd/server || { echo 'BUILD FAILED'; exec bash; }
    echo '[mcp] starting MCP server'
    exec /tmp/coach-dev-mcp
  "
fi

if (( RUN_WYZE )); then
  screen -S coach-dev -X screen -t wyze bash -c "
    cd '$REPO_ROOT/wyze_sidecar'
    set -a; source '$REPO_ROOT/.env.dev'; set +a
    echo '[wyze] starting Wyze sidecar…'
    exec python3 app.py
  "
fi

log "screen session 'coach-dev' running. Ctrl-A 0/1/2 to switch; Ctrl-A d to detach."
log "attach with: screen -r coach-dev"
log
log "On detach, NPM auto-reverts and the watchdog at-job is cancelled."
sleep 0.5
screen -r coach-dev || true
# Trap fires on EXIT after this point.
