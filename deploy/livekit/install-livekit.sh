#!/usr/bin/env bash
# install-livekit.sh — install/refresh a lightweight single-node LiveKit SFU +
# Caddy from templated config. Env-driven; normally invoked by bootstrap.sh.
#   Required env: MV_RTC_DOMAIN, API_KEY, API_SECRET, MV_MAIN_WEBHOOK_URL
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$HERE/../.." && pwd)"
# shellcheck source=../lib/common.sh
. "$REPO_ROOT/deploy/lib/common.sh"

need_root
require_env MV_RTC_DOMAIN API_KEY API_SECRET MV_MAIN_WEBHOOK_URL

CONF_DIR="/etc/livekit"
LK_CONF="$CONF_DIR/livekit.yaml"
CADDYFILE="/etc/caddy/Caddyfile"
mkdir -p "$CONF_DIR" /etc/caddy

# Template token names (render_template reads these from the environment).
export RTC_DOMAIN="$MV_RTC_DOMAIN" MAIN_WEBHOOK_URL="$MV_MAIN_WEBHOOK_URL"

# 1. livekit-server (official installer → /usr/local/bin/livekit-server)
if command -v livekit-server >/dev/null 2>&1; then
  log "livekit-server already installed"
else
  log "installing livekit-server"
  curl -sSL https://get.livekit.io | bash
fi

# 2. Caddy
if command -v caddy >/dev/null 2>&1; then
  log "caddy already installed"
else
  log "installing caddy"
  apt-get install -y debian-keyring debian-archive-keyring apt-transport-https curl
  curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' \
    | gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
  curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' \
    | tee /etc/apt/sources.list.d/caddy-stable.list >/dev/null
  apt-get update
  apt-get install -y caddy
fi

# 3. render livekit config
log "rendering $LK_CONF"
render_template "$REPO_ROOT/deploy/livekit/livekit.yaml.tmpl" "$LK_CONF"
chmod 600 "$LK_CONF"

# 3b. Caddy — gate TLS issuance on DNS so we never burn Let's Encrypt's
# failed-validation limit while the A record still points elsewhere. If DNS
# already resolves to this box, issue now; otherwise serve a placeholder and let
# livekit-tls-bootstrap swap in the real config the instant DNS points here.
render_template "$REPO_ROOT/deploy/livekit/Caddyfile.tmpl" "$CONF_DIR/Caddyfile.real"
printf '%s\n' "$MV_RTC_DOMAIN" >"$CONF_DIR/rtc_domain"
install -m 755 "$REPO_ROOT/deploy/livekit/tls-bootstrap.sh" /usr/local/bin/livekit-tls-bootstrap
cp "$REPO_ROOT/deploy/livekit/livekit-tls-bootstrap.service" /etc/systemd/system/livekit-tls-bootstrap.service
DEFER_TLS=0
if dns_points_here "$MV_RTC_DOMAIN"; then
  log "DNS for $MV_RTC_DOMAIN points here — Caddy will issue the cert now"
  cp "$CONF_DIR/Caddyfile.real" "$CADDYFILE"
else
  warn "DNS for $MV_RTC_DOMAIN does not point here yet — deferring TLS to livekit-tls-bootstrap"
  printf '# TLS deferred until DNS points here (livekit-tls-bootstrap.service)\n:80 {\n\trespond "provisioning" 200\n}\n' >"$CADDYFILE"
  DEFER_TLS=1
fi

# 4. service user + units
id -u livekit >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin livekit || true
chown livekit:livekit "$LK_CONF" 2>/dev/null || true
cp "$REPO_ROOT/deploy/livekit/livekit.service" /etc/systemd/system/livekit.service
systemctl daemon-reload
systemctl enable livekit.service
systemctl restart caddy || warn "caddy restart failed — check config"
systemctl restart livekit.service

# 4b. TLS bootstrap — run it if we deferred issuance; else ensure it's off.
if [ "$DEFER_TLS" = "1" ]; then
  systemctl enable --now livekit-tls-bootstrap.service || warn "could not start livekit-tls-bootstrap"
else
  systemctl disable livekit-tls-bootstrap.service >/dev/null 2>&1 || true
fi

# 5. firewall (allow SSH + media ports, then enable ufw)
setup_firewall

log "livekit + caddy installed and active"
