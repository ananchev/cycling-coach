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
    echo "$cur" | jq -r '"proxy \(.id) [\(.domain_names|join(","))] → \(.forward_scheme)://\(.forward_host):\(.forward_port)"'
  done
}

cmd_laptop() {
  local ip="${1:-}"
  [[ -n "$ip" ]] || die "usage: npm-flip.sh laptop <ip>"

  local token coach mcp body
  token="$(get_token)"
  require NPM_COACH_PROXY_ID NPM_MCP_PROXY_ID

  coach="$(read_proxy "$token" "$NPM_COACH_PROXY_ID")"
  mcp="$(read_proxy "$token" "$NPM_MCP_PROXY_ID")"

  mkdir -p "$(dirname "$ROLLBACK_FILE")"
  jq -n \
    --arg coach_id "$NPM_COACH_PROXY_ID" \
    --arg mcp_id   "$NPM_MCP_PROXY_ID" \
    --argjson coach "$coach" \
    --argjson mcp   "$mcp" \
    '{($coach_id): $coach.forward_host, ($mcp_id): $mcp.forward_host}' \
    > "$ROLLBACK_FILE"
  echo "npm-flip: saved rollback → $ROLLBACK_FILE"

  body="$(echo "$coach" | writable_only | jq --arg ip "$ip" '.forward_host = $ip')"
  put_proxy "$token" "$NPM_COACH_PROXY_ID" "$body"
  echo "npm-flip: proxy $NPM_COACH_PROXY_ID → $ip"

  body="$(echo "$mcp" | writable_only | jq --arg ip "$ip" '.forward_host = $ip')"
  put_proxy "$token" "$NPM_MCP_PROXY_ID" "$body"
  echo "npm-flip: proxy $NPM_MCP_PROXY_ID → $ip"
}

cmd_prod() {
  [[ -f "$ROLLBACK_FILE" ]] || die "no rollback at $ROLLBACK_FILE — pass --ip and re-flip manually if needed"
  local token id orig cur body
  token="$(get_token)"
  require NPM_COACH_PROXY_ID NPM_MCP_PROXY_ID

  for id in "$NPM_COACH_PROXY_ID" "$NPM_MCP_PROXY_ID"; do
    orig="$(jq -r --arg id "$id" '.[$id] // empty' "$ROLLBACK_FILE")"
    if [[ -z "$orig" ]]; then
      echo "npm-flip: no rollback entry for proxy $id; skipping" >&2
      continue
    fi
    cur="$(read_proxy "$token" "$id")"
    body="$(echo "$cur" | writable_only | jq --arg h "$orig" '.forward_host = $h')"
    put_proxy "$token" "$id" "$body"
    echo "npm-flip: proxy $id → $orig (restored)"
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
