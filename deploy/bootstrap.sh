#!/usr/bin/env bash
# bootstrap.sh — interactive orchestrator: collect -> generate -> render ->
# install. Reads prompts from /dev/tty (works behind the curl|bash one-liner).
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$HERE/.." && pwd)"
# shellcheck source=lib/common.sh
. "$REPO_ROOT/deploy/lib/common.sh"

need_root

# 1. collect configuration (env override > prompt > default)
prompt MV_RTC_DOMAIN       "RTC domain (e.g. rtc.example.com)" ""
prompt MV_MAIN_WEBHOOK_URL "Main app webhook URL" ""
prompt MV_DONE_WEBHOOK_URL "Recording-ready webhook URL (blank to skip)" ""
prompt MV_OUTPUT_DIR       "Recordings storage dir" "/var/lib/livekit-recorder"
prompt MV_RETENTION_DAYS   "Delete recordings after N days (0 = keep forever)" "14"
prompt MV_ROOM_PREFIXES    "Auto-record room prefixes" "room-,adhoc-"
prompt MV_REC_AUTH_TOKEN   "Recorder control-API token (blank = open on localhost)" ""
require_env MV_RTC_DOMAIN MV_MAIN_WEBHOOK_URL

# 2. DNS preflight (warn, don't block; skipped under dry-run — offline preview)
if [ "${MV_DRY_RUN:-0}" != "1" ] && ! dns_points_here "$MV_RTC_DOMAIN"; then
  warn "$MV_RTC_DOMAIN does not resolve to this box's public IP ($(public_ip)); Caddy TLS will fail until DNS is set."
  confirm_continue
fi

# 3. fresh vs existing (LK_CONF path overridable for hermetic tests)
LK_CONF="${MV_LK_CONF:-/etc/livekit/livekit.yaml}"
MODE=fresh; [ -f "$LK_CONF" ] && MODE=existing
log "install mode: $MODE"

# 4. key/secret: generate (fresh) or preserve (existing)
if [ "$MODE" = existing ]; then
  read -r API_KEY API_SECRET < <(discover_livekit_key "$LK_CONF")
  [ -n "${API_KEY:-}" ] && [ -n "${API_SECRET:-}" ] || die "could not read existing key from $LK_CONF"
  log "preserving existing API key $API_KEY"
else
  # Fresh box: pin a caller-provided key/secret (e.g. re-provisioning a droplet
  # with the same identity so the main app needs no change), else generate.
  if [ -n "${MV_API_KEY:-}${MV_API_SECRET:-}" ] && { [ -z "${MV_API_KEY:-}" ] || [ -z "${MV_API_SECRET:-}" ]; }; then
    die "MV_API_KEY and MV_API_SECRET must be provided together (or neither)"
  fi
  API_KEY="${MV_API_KEY:-$(gen_api_key)}"
  API_SECRET="${MV_API_SECRET:-$(gen_api_secret)}"
  if [ -n "${MV_API_KEY:-}" ]; then log "using provided API key $API_KEY"; else log "generated new API key $API_KEY"; fi
fi
# Export the pair + the template token names the install scripts render from.
export API_KEY API_SECRET
export RTC_DOMAIN="$MV_RTC_DOMAIN" MAIN_WEBHOOK_URL="$MV_MAIN_WEBHOOK_URL"
export OUTPUT_DIR="$MV_OUTPUT_DIR" ROOM_PREFIXES="$MV_ROOM_PREFIXES"
export REC_AUTH_TOKEN="$MV_REC_AUTH_TOKEN" DONE_WEBHOOK_URL="$MV_DONE_WEBHOOK_URL"
export RETENTION_DAYS="$MV_RETENTION_DAYS"

# 5. dry-run: render everything to a temp dir, print, exit — no system changes
if [ "${MV_DRY_RUN:-0}" = "1" ]; then
  d="$(mktemp -d)"
  render_template "$REPO_ROOT/deploy/livekit/livekit.yaml.tmpl" "$d/livekit.yaml"
  render_template "$REPO_ROOT/deploy/livekit/Caddyfile.tmpl" "$d/Caddyfile"
  render_template "$REPO_ROOT/deploy/recorder/recorder.env.tmpl" "$d/recorder.env"
  render_template "$REPO_ROOT/deploy/recorder/livekit-rec-cleanup.service.tmpl" "$d/livekit-rec-cleanup.service"
  log "DRY RUN — rendered configs to $d"
  log "would run: $([ "$MODE" = fresh ] && echo install-livekit.sh || echo harden-existing.sh), then install-recorder.sh"
  for f in "$d"/*; do echo "----- $f -----"; cat "$f"; done
  exit 0
fi

# 5b. ensure swap on a low-memory box, before the on-box Go build
ensure_swap

# 6. install
if [ "$MODE" = fresh ]; then
  bash "$REPO_ROOT/deploy/livekit/install-livekit.sh" || die "livekit install failed"
else
  bash "$REPO_ROOT/deploy/livekit/harden-existing.sh" || die "livekit harden failed"
fi
bash "$REPO_ROOT/deploy/recorder/install-recorder.sh" || die "recorder install failed"

# 7. summary + stored credentials
CRED="/etc/livekit/CREDENTIALS.txt"
{
  echo "LIVEKIT_URL=wss://$MV_RTC_DOMAIN"
  echo "LIVEKIT_API_KEY=$API_KEY"
  echo "LIVEKIT_API_SECRET=$API_SECRET"
} > "$CRED"
chmod 600 "$CRED"

cat <<EOF

================ LiveKit recorder install complete ================
RTC URL (wss):     wss://$MV_RTC_DOMAIN
API key:           $API_KEY
API secret:        $API_SECRET

Paste into the main app .env:
  LIVEKIT_URL=wss://$MV_RTC_DOMAIN
  LIVEKIT_API_KEY=$API_KEY
  LIVEKIT_API_SECRET=$API_SECRET

Recordings:        $MV_OUTPUT_DIR   (retention: ${MV_RETENTION_DAYS} days)
Recorder health:   curl -s http://127.0.0.1:5040/health
Saved to:          $CRED (chmod 600)
===================================================================
EOF
