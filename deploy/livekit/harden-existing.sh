#!/usr/bin/env bash
# harden-existing.sh — apply the templated livekit.yaml + hardened unit to an
# ALREADY-RUNNING box, preserving its API key/secret. Backup + auto-rollback.
#   Required env: MV_RTC_DOMAIN, MV_MAIN_WEBHOOK_URL
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$HERE/../.." && pwd)"
# shellcheck source=../lib/common.sh
. "$REPO_ROOT/deploy/lib/common.sh"

need_root
require_env MV_RTC_DOMAIN MV_MAIN_WEBHOOK_URL

LK_CONF="/etc/livekit/livekit.yaml"
UNIT="/etc/systemd/system/livekit.service"
REPO_UNIT="$REPO_ROOT/deploy/livekit/livekit.service"
TS="$(date +%Y%m%d-%H%M%S)"

[ -f "$LK_CONF" ] || die "no existing $LK_CONF — use install-livekit.sh for a fresh box"
[ -f "$REPO_UNIT" ] || die "missing repo unit: $REPO_UNIT"

# Preserve the existing key/secret (discover the name; never hardcoded).
if [ -z "${API_KEY:-}" ] || [ -z "${API_SECRET:-}" ]; then
  read -r API_KEY API_SECRET < <(discover_livekit_key "$LK_CONF")
fi
[ -n "${API_KEY:-}" ] && [ -n "${API_SECRET:-}" ] || die "could not read existing key from $LK_CONF"
log "preserving existing API key $API_KEY (secret not shown)"
export API_KEY API_SECRET RTC_DOMAIN="$MV_RTC_DOMAIN" MAIN_WEBHOOK_URL="$MV_MAIN_WEBHOOK_URL"

# Back up live config + unit.
BK_CONF="$LK_CONF.bak.$TS"; cp -a "$LK_CONF" "$BK_CONF" || die "backup failed"
log "backed up $LK_CONF -> $BK_CONF"
BK_UNIT=""
if [ -f "$UNIT" ]; then BK_UNIT="$UNIT.bak.$TS"; cp -a "$UNIT" "$BK_UNIT" || die "unit backup failed"; log "backed up unit -> $BK_UNIT"; fi

# Render the new config (with the preserved key) to a temp file, sanity-check.
NEW_CONF="$(mktemp)"
render_template "$REPO_ROOT/deploy/livekit/livekit.yaml.tmpl" "$NEW_CONF"
grep -q "^  ${API_KEY}: " "$NEW_CONF" || { rm -f "$NEW_CONF"; die "key injection sanity check failed"; }

# Open the new UDP mux port BEFORE restart.
FW_ADDED=0
if command -v ufw >/dev/null 2>&1; then
  log "opening 7882/udp"; ufw allow 7882/udp && FW_ADDED=1
fi

rollback() {
  err "rolling back"
  cp -a "$BK_CONF" "$LK_CONF" || err "restore config failed"
  [ -n "$BK_UNIT" ] && { cp -a "$BK_UNIT" "$UNIT" || err "restore unit failed"; }
  systemctl daemon-reload
  systemctl restart livekit.service || err "rollback restart failed"
  [ "$FW_ADDED" -eq 1 ] && command -v ufw >/dev/null 2>&1 && ufw delete allow 7882/udp || true
}

id -u livekit >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin livekit || true
install -m 600 "$NEW_CONF" "$LK_CONF"; rm -f "$NEW_CONF"
chown livekit:livekit "$LK_CONF" 2>/dev/null || true
cp -a "$REPO_UNIT" "$UNIT"
log "installed new config + unit"

systemctl daemon-reload
if ! systemctl restart livekit.service; then err "restart failed"; rollback; exit 1; fi
sleep 2
if ! systemctl is-active --quiet livekit.service; then err "not active after restart"; rollback; exit 1; fi
log "livekit active on new config"

# Success: retire the old wide UDP range if present.
log "retiring old wide UDP range 50000:50200/udp (if present)"
command -v ufw >/dev/null 2>&1 && ufw delete allow 50000:50200/udp 2>/dev/null || true
log "harden done. backups: $BK_CONF${BK_UNIT:+ and $BK_UNIT}"
