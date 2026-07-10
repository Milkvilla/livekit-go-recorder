# Shared helpers for the LiveKit recorder install scripts. Source, don't exec.
# shellcheck shell=bash

log()  { printf '==> %s\n' "$*"; }
warn() { printf 'warn: %s\n' "$*" >&2; }
err()  { printf 'error: %s\n' "$*" >&2; }
die()  { err "$*"; exit 1; }

# need_root: require EUID 0, except in dry-run (so tests run unprivileged).
need_root() {
  [ "${MV_DRY_RUN:-0}" = "1" ] && return 0
  [ "$(id -u)" -eq 0 ] || die "must run as root (use sudo)"
}

# gen_api_key: LiveKit-style "API" + 16 hex chars.
gen_api_key() {
  printf 'API%s' "$(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \n')"
}

# gen_api_secret: 40 alphanumeric chars.
gen_api_secret() {
  head -c 48 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 40
}

# require_env VAR...: die if any named var is empty/unset.
require_env() {
  local v missing=0
  for v in "$@"; do
    if [ -z "${!v:-}" ]; then err "required config not set: $v"; missing=1; fi
  done
  [ "$missing" -eq 0 ] || die "missing required configuration"
}

# render_template SRC DST: write SRC to DST replacing every {{VAR}} with the
# value of env var VAR (empty if unset). Loops until no {{...}} token remains.
render_template() {
  local src="$1" dst="$2" body token var val
  [ -f "$src" ] || die "template not found: $src"
  body="$(cat "$src")"
  while [[ "$body" =~ \{\{([A-Z0-9_]+)\}\} ]]; do
    token="${BASH_REMATCH[0]}"
    var="${BASH_REMATCH[1]}"
    val="${!var:-}"
    body="${body//"$token"/$val}"
  done
  printf '%s\n' "$body" > "$dst"
}

# prompt VAR "Label" "default": env override wins; non-interactive uses default;
# else read from /dev/tty. Always exports VAR.
prompt() {
  local var="$1" label="$2" default="${3:-}" reply
  if [ -n "${!var:-}" ]; then export "${var?}"; return 0; fi
  if [ "${MV_NONINTERACTIVE:-0}" = "1" ]; then
    printf -v "$var" '%s' "$default"; export "${var?}"; return 0
  fi
  if [ -n "$default" ]; then
    read -r -p "$label [$default]: " reply </dev/tty || reply=""
    reply="${reply:-$default}"
  else
    read -r -p "$label: " reply </dev/tty || reply=""
  fi
  printf -v "$var" '%s' "$reply"; export "${var?}"
}

# public_ip: best-effort external IPv4 of this box (empty on failure).
public_ip() {
  curl -fsS --max-time 5 https://api.ipify.org 2>/dev/null \
    || curl -fsS --max-time 5 https://ifconfig.me 2>/dev/null \
    || true
}

# dns_points_here DOMAIN: success iff DOMAIN A-record equals our public IP.
dns_points_here() {
  local domain="$1" myip resolved
  myip="$(public_ip)"
  [ -n "$myip" ] || return 1
  resolved="$(getent hosts "$domain" 2>/dev/null | awk '{print $1; exit}')"
  [ -n "$resolved" ] && [ "$resolved" = "$myip" ]
}

# confirm_continue: y/N gate (auto-yes when non-interactive).
confirm_continue() {
  [ "${MV_NONINTERACTIVE:-0}" = "1" ] && return 0
  local reply
  read -r -p "Continue anyway? [y/N]: " reply </dev/tty || reply=""
  case "$reply" in y|Y|yes|YES) return 0;; *) die "aborted";; esac
}

# discover_livekit_key FILE: print "NAME SECRET" of the first entry under keys:.
discover_livekit_key() {
  awk '
    /^keys:/ { inkeys=1; next }
    inkeys && /^[^[:space:]]/ { inkeys=0 }
    inkeys && /^[[:space:]]+[A-Za-z0-9_]+:[[:space:]]*[^[:space:]]/ {
      line=$0
      sub(/^[[:space:]]+/, "", line)
      name=line; sub(/:.*/, "", name)
      val=line; sub(/^[^:]+:[[:space:]]*/, "", val); sub(/[[:space:]]+$/, "", val)
      print name, val; exit
    }
  ' "$1"
}

# ensure_swap: on a low-memory box with little/no swap, create a swapfile so the
# on-box Go build doesn't OOM. Idempotent. Skip with MV_SWAP_SIZE=0 (or "off").
ensure_swap() {
  local size="${MV_SWAP_SIZE:-2G}"
  case "$size" in 0 | off | OFF | no) return 0 ;; esac
  swapon --show 2>/dev/null | grep -q '/swapfile' && return 0
  local ram_mb swap_mb
  ram_mb="$(free -m | awk '/^Mem:/{print $2}')"
  swap_mb="$(free -m | awk '/^Swap:/{print $2}')"
  [ "${swap_mb:-0}" -ge 1024 ] && return 0 # already has real swap
  [ "${ram_mb:-9999}" -gt 2048 ] && return 0 # big box, doesn't need it
  log "creating ${size} swapfile (low-memory box, no swap)"
  if ! fallocate -l "$size" /swapfile 2>/dev/null; then
    warn "fallocate failed; skipping swap"
    rm -f /swapfile
    return 0
  fi
  chmod 600 /swapfile
  mkswap /swapfile >/dev/null 2>&1
  if ! swapon /swapfile; then
    warn "swapon failed; skipping swap"
    return 0
  fi
  grep -q '/swapfile' /etc/fstab || echo '/swapfile none swap sw 0 0' >>/etc/fstab
}

# setup_firewall: allow SSH (robustly, to avoid lockout) + the media ports, then
# enable ufw. No-op if ufw is absent or MV_SKIP_UFW=1. Detects non-default SSH
# ports from sshd_config so enabling the firewall never strands the operator.
setup_firewall() {
  if [ "${MV_SKIP_UFW:-0}" = "1" ]; then
    log "MV_SKIP_UFW=1; leaving the firewall untouched"
    return 0
  fi
  if ! command -v ufw >/dev/null 2>&1; then
    warn "ufw not present; open SSH + 443/tcp, 7881/tcp, 7882/udp manually"
    return 0
  fi
  # SSH first — OpenSSH profile (22) plus any explicit Port in sshd_config.
  ufw allow OpenSSH >/dev/null 2>&1 || ufw allow 22/tcp || true
  local p
  while read -r p; do
    [ -n "$p" ] && { ufw allow "${p}/tcp" || true; }
  done < <(grep -oiE '^[[:space:]]*Port[[:space:]]+[0-9]+' /etc/ssh/sshd_config 2>/dev/null | grep -oE '[0-9]+')
  ufw allow 443/tcp || true
  ufw allow 7881/tcp || true
  ufw allow 7882/udp || true
  ufw --force enable
  log "firewall: SSH + 443/tcp + 7881/tcp + 7882/udp allowed, ufw enabled"
}
