#!/usr/bin/env bash
# scripts/dev/npm-flip.sh — flip Nginx Proxy Manager upstreams between
# the prod server and the developer's laptop, in place.
#
# Usage:
#   npm-flip.sh [--dry-run] laptop <ip>   save current upstream(s) and flip to <ip>
#   npm-flip.sh [--dry-run] prod          restore from rollback file
#   npm-flip.sh [--dry-run] status        print current upstream(s)
#
# Env (typically sourced from .env.dev):
#   NPM_BASE_URL          e.g. http://npm-host.local:81
#   NPM_IDENTITY          NPM admin email
#   NPM_SECRET            NPM admin password
#   NPM_COACH_PROXY_ID    numeric proxy host id for coach.tonio.cc
#   NPM_MCP_PROXY_ID      numeric proxy host id for mcp-coach.tonio.cc
#   ROLLBACK_FILE         optional, default: tmp/coach-dev.rollback.json

set -euo pipefail

ROLLBACK_FILE="${ROLLBACK_FILE:-tmp/coach-dev.rollback.json}"
DRY_RUN=0

if [[ "${1:-}" == "--dry-run" ]]; then
  DRY_RUN=1
  shift
fi

die() { echo "npm-flip: $*" >&2; exit 2; }

require() {
  for v in "$@"; do
    [[ -n "${!v:-}" ]] || die "missing env: $v"
  done
}

get_token() {
  require NPM_BASE_URL NPM_IDENTITY NPM_SECRET
  if (( DRY_RUN )); then
    echo "DRY-RUN-TOKEN"
    return
  fi
  curl -fsS -X POST "$NPM_BASE_URL/api/tokens" \
    -H 'Content-Type: application/json' \
    -d "$(jq -n --arg i "$NPM_IDENTITY" --arg s "$NPM_SECRET" '{identity:$i, secret:$s}')" \
    | jq -r .token
}

read_proxy() {
  local token="$1" id="$2"
  if (( DRY_RUN )); then
    jq -n --arg id "$id" \
      '{id:($id|tonumber), domain_names:["dryrun.example"], forward_scheme:"http",
        forward_host:"prod-host.example", forward_port:8080,
        certificate_id:0, ssl_forced:true, hsts_enabled:false, hsts_subdomains:false,
        http2_support:true, block_exploits:true, caching_enabled:false,
        allow_websocket_upgrade:true, access_list_id:0, advanced_config:"",
        meta:{}, locations:[]}'
    return
  fi
  curl -fsS "$NPM_BASE_URL/api/nginx/proxy-hosts/$id" \
    -H "Authorization: Bearer $token"
}

# Strip the GET payload down to NPM's writable PUT fields.
writable_only() {
  jq '{domain_names, forward_scheme, forward_host, forward_port,
       certificate_id, ssl_forced, hsts_enabled, hsts_subdomains,
       http2_support, block_exploits, caching_enabled,
       allow_websocket_upgrade, access_list_id, advanced_config,
       meta, locations}'
}

put_proxy() {
  local token="$1" id="$2" body="$3"
  if (( DRY_RUN )); then
    echo "DRY-RUN: PUT /api/nginx/proxy-hosts/$id forward_host=$(echo "$body" | jq -r .forward_host)"
    return
  fi
  curl -fsS -X PUT "$NPM_BASE_URL/api/nginx/proxy-hosts/$id" \
    -H "Authorization: Bearer $token" \
    -H 'Content-Type: application/json' \
    -d "$body" >/dev/null
}

cmd_status() {
  local token id cur
  token="$(get_token)"
  require NPM_COACH_PROXY_ID NPM_MCP_PROXY_ID
  for id in "$NPM_COACH_PROXY_ID" "$NPM_MCP_PROXY_ID"; do
    cur="$(read_proxy "$token" "$id")"
    echo "$cur" | jq -r '
      "proxy \(.id) [\(.domain_names|join(","))] → \(.forward_scheme)://\(.forward_host):\(.forward_port)",
      (.locations[]? | "  loc \(.path) → \(.forward_scheme)://\(.forward_host):\(.forward_port)")
    '
  done
}

# Build the "flipped to laptop" version of a proxy: top-level forward_host
# AND every location's forward_host point at the laptop. NPM matches per-
# location rules before falling through to the default, so flipping only
# the default leaks any /admin-like override straight back at prod.
flip_to_laptop_ip() {
  local writable="$1" ip="$2"
  echo "$writable" | jq --arg ip "$ip" '
    .forward_host = $ip
    | .locations = ((.locations // []) | map(.forward_host = $ip))
  '
}

cmd_laptop() {
  local ip="${1:-}"
  [[ -n "$ip" ]] || die "usage: npm-flip.sh laptop <ip>"

  local token coach mcp coach_w mcp_w body
  token="$(get_token)"
  require NPM_COACH_PROXY_ID NPM_MCP_PROXY_ID

  coach="$(read_proxy "$token" "$NPM_COACH_PROXY_ID")"
  mcp="$(read_proxy "$token" "$NPM_MCP_PROXY_ID")"

  # Save the FULL writable proxy state pre-flip — restore is a wholesale
  # PUT-back of the saved object, so any custom advanced_config or
  # per-location overrides round-trip safely.
  coach_w="$(echo "$coach" | writable_only)"
  mcp_w="$(echo "$mcp" | writable_only)"

  mkdir -p "$(dirname "$ROLLBACK_FILE")"
  jq -n \
    --arg coach_id "$NPM_COACH_PROXY_ID" \
    --arg mcp_id   "$NPM_MCP_PROXY_ID" \
    --argjson coach "$coach_w" \
    --argjson mcp   "$mcp_w" \
    '{($coach_id): $coach, ($mcp_id): $mcp}' \
    > "$ROLLBACK_FILE"
  echo "npm-flip: saved rollback → $ROLLBACK_FILE"

  body="$(flip_to_laptop_ip "$coach_w" "$ip")"
  put_proxy "$token" "$NPM_COACH_PROXY_ID" "$body"
  echo "npm-flip: proxy $NPM_COACH_PROXY_ID + $(echo "$coach_w" | jq '.locations|length') locations → $ip"

  body="$(flip_to_laptop_ip "$mcp_w" "$ip")"
  put_proxy "$token" "$NPM_MCP_PROXY_ID" "$body"
  echo "npm-flip: proxy $NPM_MCP_PROXY_ID + $(echo "$mcp_w" | jq '.locations|length') locations → $ip"
}

cmd_prod() {
  [[ -f "$ROLLBACK_FILE" ]] || die "no rollback at $ROLLBACK_FILE — pass --ip and re-flip manually if needed"
  local token id saved
  token="$(get_token)"
  require NPM_COACH_PROXY_ID NPM_MCP_PROXY_ID

  local cur body
  for id in "$NPM_COACH_PROXY_ID" "$NPM_MCP_PROXY_ID"; do
    saved="$(jq -c --arg id "$id" '.[$id] // empty' "$ROLLBACK_FILE")"
    if [[ -z "$saved" || "$saved" == "null" ]]; then
      echo "npm-flip: no rollback entry for proxy $id; skipping" >&2
      continue
    fi
    # Backward compat: pre-2026-05-25 rollback stored just the original
    # forward_host as a JSON string per proxy. Detect that and fall back
    # to per-attribute restore (location overrides NOT touched in that path
    # — they were never flipped by the old script either).
    if [[ "$(echo "$saved" | jq -r 'type')" == "string" ]]; then
      cur="$(read_proxy "$token" "$id")"
      body="$(echo "$cur" | writable_only | jq --arg h "$(echo "$saved" | jq -r .)" '.forward_host = $h')"
      put_proxy "$token" "$id" "$body"
      echo "npm-flip: proxy $id → $(echo "$saved" | jq -r .) (restored, legacy rollback format)"
    else
      put_proxy "$token" "$id" "$saved"
      echo "npm-flip: proxy $id → $(echo "$saved" | jq -r .forward_host) (restored, incl. $(echo "$saved" | jq '.locations|length') locations)"
    fi
  done

  if (( ! DRY_RUN )); then
    rm -f "$ROLLBACK_FILE"
  fi
}

case "${1:-}" in
  laptop) shift; cmd_laptop "${1:-}" ;;
  prod)   shift; cmd_prod ;;
  status) shift; cmd_status ;;
  -h|--help|"") sed -n '1,18p' "$0"; exit 0 ;;
  *) die "unknown command: $1" ;;
esac
