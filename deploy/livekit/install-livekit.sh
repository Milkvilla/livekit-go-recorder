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

# 3. render config
log "rendering $LK_CONF and $CADDYFILE"
render_template "$REPO_ROOT/deploy/livekit/livekit.yaml.tmpl" "$LK_CONF"
chmod 600 "$LK_CONF"
render_template "$REPO_ROOT/deploy/livekit/Caddyfile.tmpl" "$CADDYFILE"

# 4. service user + unit
id -u livekit >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin livekit || true
chown livekit:livekit "$LK_CONF" 2>/dev/null || true
cp "$REPO_ROOT/deploy/livekit/livekit.service" /etc/systemd/system/livekit.service
systemctl daemon-reload
systemctl enable livekit.service
systemctl restart caddy || warn "caddy restart failed — check DNS/cert"
systemctl restart livekit.service

# 5. firewall
if command -v ufw >/dev/null 2>&1; then
  log "opening firewall 443/tcp 7881/tcp 7882/udp"
  ufw allow 443/tcp  || true
  ufw allow 7881/tcp || true
  ufw allow 7882/udp || true
else
  warn "ufw not found; open 443/tcp, 7881/tcp, 7882/udp manually"
fi

log "livekit + caddy installed and active"
