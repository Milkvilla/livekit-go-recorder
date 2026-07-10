#!/usr/bin/env bash
# livekit-tls-bootstrap — wait until DNS points at this box, then swap in the
# real Caddy config so the cert issues on the FIRST (and only) ACME attempt.
#
# Why: Let's Encrypt rate-limits *failed* validations (5 per hostname per hour).
# Attempting issuance before the A record points here would burn that budget and
# then block issuance for up to an hour even after DNS is fixed. So we serve a
# placeholder until DNS resolves to this box, then enable the real config.
#
# Self-contained on purpose: it runs from /usr/local/bin after install and must
# not depend on the repo (which may be gone). Installed + started by
# install-livekit.sh only when DNS wasn't already pointing here.
set -uo pipefail

DOMAIN="$(cat /etc/livekit/rtc_domain 2>/dev/null || true)"
REAL="/etc/livekit/Caddyfile.real"
CADDYFILE="/etc/caddy/Caddyfile"

log() { printf '==> tls-bootstrap: %s\n' "$*"; }

[ -n "$DOMAIN" ] || { echo "tls-bootstrap: /etc/livekit/rtc_domain missing" >&2; exit 1; }
[ -f "$REAL" ] || { echo "tls-bootstrap: $REAL missing" >&2; exit 1; }

# public_ip: this box's public IPv4 — cloud metadata first (fast, local), then
# public reflectors as a provider-agnostic fallback.
public_ip() {
  curl -fsS --max-time 5 http://169.254.169.254/metadata/v1/interfaces/public/0/ipv4/address 2>/dev/null ||
    curl -fsS --max-time 5 https://api.ipify.org 2>/dev/null ||
    curl -fsS --max-time 5 https://ifconfig.me 2>/dev/null ||
    true
}

# dns_here: success iff DOMAIN's A record equals this box's public IP.
dns_here() {
  local myip resolved
  myip="$(public_ip)"
  [ -n "$myip" ] || return 1
  resolved="$(getent hosts "$DOMAIN" 2>/dev/null | awk '{print $1; exit}')"
  [ -n "$resolved" ] && [ "$resolved" = "$myip" ]
}

delay=30
max=600
while :; do
  if dns_here; then
    log "$DOMAIN now resolves to this box — enabling TLS"
    cp "$REAL" "$CADDYFILE"
    systemctl reload caddy 2>/dev/null || systemctl restart caddy
    # Confirm a publicly-valid cert actually issues (curl verifies the chain;
    # it fails while Caddy still serves its internal cert, so we keep polling).
    i=0
    while [ "$i" -lt 30 ]; do
      if curl -sS -o /dev/null --max-time 10 "https://$DOMAIN/" 2>/dev/null; then
        log "TLS certificate obtained for $DOMAIN"
        exit 0
      fi
      sleep 10
      i=$((i + 1))
    done
    log "Caddy reloaded; certificate should issue shortly"
    exit 0
  fi
  log "$DOMAIN does not resolve to this box yet — retrying in ${delay}s"
  sleep "$delay"
  delay=$((delay * 2))
  [ "$delay" -gt "$max" ] && delay="$max"
done
