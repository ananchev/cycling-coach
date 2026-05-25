#!/usr/bin/env bash
# scripts/dev/watchdog.sh — auto-revert NPM proxy upstreams to production.
#
# Installed once on the NPM host as /usr/local/bin/coach-dev-flip-prod
# (see watchdog-deploy.md). `up.sh` schedules a one-shot invocation via
# `at` on every dev session start; if the dev session exits cleanly the
# at-job is cancelled (atrm). If the laptop crashes / loses network / is
# closed, the at-job fires and reverts NPM unconditionally.
#
# Reads /etc/coach-dev/npm.env on the NPM host. Logs to syslog under
# tag "coach-dev-watchdog" — inspect via `journalctl -t coach-dev-watchdog`.
#
# Usage:
#   coach-dev-flip-prod              run the revert
#   coach-dev-flip-prod --dry-run    print actions, do not call NPM
#
# Optional override:
#   ENV_FILE=/path/to/npm.env coach-dev-flip-prod

set -euo pipefail

ENV_FILE="${ENV_FILE:-/etc/coach-dev/npm.env}"
LOG_TAG="coach-dev-watchdog"
DRY_RUN=0

if [[ "${1:-}" == "--dry-run" ]]; then
  DRY_RUN=1
fi

LOG_FILE="${LOG_FILE:-/var/log/coach-dev-watchdog.log}"

log() {
  local ts msg
  ts="$(date -u +%FT%TZ)"
  msg="$ts [$LOG_TAG] $*"
  if (( DRY_RUN )); then
    echo "$msg"
    return
  fi
  # Always append to a file (cheap, durable). Some container images
  # ship `logger` without a syslog daemon, so journalctl is empty and
  # the file is the only evidence the watchdog actually fired.
  echo "$msg" >> "$LOG_FILE" 2>/dev/null || true
  command -v logger >/dev/null 2>&1 && logger -t "$LOG_TAG" "$*" || true
}

if [[ ! -r "$ENV_FILE" ]]; then
  log "missing $ENV_FILE — cannot revert"
  exit 1
fi

set -a
# shellcheck disable=SC1090
source "$ENV_FILE"
set +a

: "${NPM_BASE_URL:?NPM_BASE_URL not set in $ENV_FILE}"
: "${NPM_IDENTITY:?NPM_IDENTITY not set in $ENV_FILE}"
: "${NPM_SECRET:?NPM_SECRET not set in $ENV_FILE}"
: "${NPM_COACH_PROXY_ID:?NPM_COACH_PROXY_ID not set in $ENV_FILE}"
: "${NPM_MCP_PROXY_ID:?NPM_MCP_PROXY_ID not set in $ENV_FILE}"
: "${ROLLBACK_FILE:?ROLLBACK_FILE not set in $ENV_FILE}"

if [[ ! -r "$ROLLBACK_FILE" ]]; then
  log "no rollback file at $ROLLBACK_FILE — nothing to revert"
  exit 0
fi

if (( DRY_RUN )); then
  TOKEN="DRY-RUN-TOKEN"
else
  TOKEN="$(curl -fsS -X POST "$NPM_BASE_URL/api/tokens" \
    -H 'Content-Type: application/json' \
    -d "$(jq -n --arg i "$NPM_IDENTITY" --arg s "$NPM_SECRET" '{identity:$i, secret:$s}')" \
    | jq -r .token)"
fi

writable_only() {
  jq '{domain_names, forward_scheme, forward_host, forward_port,
       certificate_id, ssl_forced, hsts_enabled, hsts_subdomains,
       http2_support, block_exploits, caching_enabled,
       allow_websocket_upgrade, access_list_id, advanced_config,
       meta, locations}'
}

revert() {
  local id="$1"
  local orig cur body
  orig="$(jq -r --arg id "$id" '.[$id] // empty' "$ROLLBACK_FILE")"
  if [[ -z "$orig" ]]; then
    log "no rollback entry for proxy $id; skipping"
    return
  fi

  if (( DRY_RUN )); then
    cur='{"domain_names":["dry.example"],"forward_scheme":"http","forward_host":"laptop","forward_port":8080,"certificate_id":0,"ssl_forced":true,"hsts_enabled":false,"hsts_subdomains":false,"http2_support":true,"block_exploits":true,"caching_enabled":false,"allow_websocket_upgrade":true,"access_list_id":0,"advanced_config":"","meta":{},"locations":[]}'
  else
    cur="$(curl -fsS "$NPM_BASE_URL/api/nginx/proxy-hosts/$id" \
      -H "Authorization: Bearer $TOKEN")"
  fi
  body="$(echo "$cur" | writable_only | jq --arg h "$orig" '.forward_host = $h')"

  if (( DRY_RUN )); then
    log "DRY-RUN: would PUT proxy $id → $orig"
  else
    curl -fsS -X PUT "$NPM_BASE_URL/api/nginx/proxy-hosts/$id" \
      -H "Authorization: Bearer $TOKEN" \
      -H 'Content-Type: application/json' \
      -d "$body" >/dev/null
    log "reverted proxy $id → $orig"
  fi
}

revert "$NPM_COACH_PROXY_ID"
revert "$NPM_MCP_PROXY_ID"

if (( ! DRY_RUN )); then
  rm -f "$ROLLBACK_FILE"
fi
log "watchdog complete"
