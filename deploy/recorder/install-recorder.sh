#!/usr/bin/env bash
# install-recorder.sh — install the livekit-recorder: binary (release-first,
# build fallback) + ffmpeg + rendered env + unit + optional retention timer.
#   Required env: MV_RTC_DOMAIN, API_KEY, API_SECRET
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$HERE/../.." && pwd)"
# shellcheck source=../lib/common.sh
. "$REPO_ROOT/deploy/lib/common.sh"

need_root
require_env MV_RTC_DOMAIN API_KEY API_SECRET

BIN_DST="/usr/local/bin/livekit-recorder"
CONF_DIR="/etc/livekit"
ENV_DST="$CONF_DIR/recorder.env"
GO_VERSION="1.26.0"
REPO="${MV_REPO:-milkvilla/livekit-go-recorder}"

# Template token names.
export RTC_DOMAIN="$MV_RTC_DOMAIN" OUTPUT_DIR="${MV_OUTPUT_DIR:-/var/lib/livekit-recorder}"
export ROOM_PREFIXES="${MV_ROOM_PREFIXES:-room-,adhoc-}" REC_AUTH_TOKEN="${MV_REC_AUTH_TOKEN:-}"
export DONE_WEBHOOK_URL="${MV_DONE_WEBHOOK_URL:-}" RETENTION_DAYS="${MV_RETENTION_DAYS:-14}"

detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64) echo amd64;; aarch64|arm64) echo arm64;; *) echo "";;
  esac
}

release_asset_url() {  # $1=arch — prints URL or empty
  curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" 2>/dev/null \
    | grep -o "\"browser_download_url\"[^\"]*\"[^\"]*livekit-recorder_linux_$1[^\"]*\"" \
    | sed 's/.*"\(https[^"]*\)"$/\1/' | head -1
}

ensure_go() {
  local need_major=1 need_minor=26 v major minor arch tb gobin=""
  # Reuse a go on PATH, or a previously-installed /usr/local/go (which an earlier
  # run may have left in place without adding it to the system PATH).
  if command -v go >/dev/null 2>&1; then
    gobin=go
  elif [ -x /usr/local/go/bin/go ]; then
    gobin=/usr/local/go/bin/go
    export PATH="/usr/local/go/bin:$PATH"
  fi
  if [ -n "$gobin" ]; then
    v="$("$gobin" version 2>/dev/null | grep -oE 'go[0-9]+\.[0-9]+' | head -1 | sed 's/^go//')"
    major="${v%%.*}"; minor="${v#*.}"
    if [ -n "$major" ] && [ -n "$minor" ] && \
       { [ "$major" -gt "$need_major" ] || { [ "$major" -eq "$need_major" ] && [ "$minor" -ge "$need_minor" ]; }; }; then
      return 0
    fi
    log "existing go ${v:-unknown} is older than ${need_major}.${need_minor}; installing pinned Go ${GO_VERSION}"
  fi
  arch="$(detect_arch)"; [ -n "$arch" ] || die "unsupported arch for Go build"
  tb="go${GO_VERSION}.linux-${arch}.tar.gz"
  log "installing Go ${GO_VERSION} to /usr/local/go"
  curl -fsSL "https://go.dev/dl/${tb}" -o "/tmp/${tb}"
  rm -rf /usr/local/go && tar -C /usr/local -xzf "/tmp/${tb}"
  rm -f "/tmp/${tb}"   # clean up the downloaded tarball
  export PATH="/usr/local/go/bin:$PATH"
}

install_binary() {
  local arch url=""
  arch="$(detect_arch)"
  [ -n "$arch" ] && url="$(release_asset_url "$arch")"
  if [ -n "$url" ]; then
    log "downloading release binary: $url"
    if curl -fsSL "$url" -o "$BIN_DST"; then chmod +x "$BIN_DST"; return 0; fi
    warn "release download failed; building from source"
  else
    log "no release asset for arch; building from source"
  fi
  ensure_go
  # cloud-init runs with no $HOME, so Go can't default GOPATH / the module cache
  # ("neither GOMODCACHE nor GOPATH is set") — set them explicitly before build.
  export HOME="${HOME:-/root}"
  export GOPATH="${GOPATH:-$HOME/go}"
  export GOCACHE="${GOCACHE:-$HOME/.cache/go-build}"
  ( cd "$REPO_ROOT" && go build -trimpath -o "$BIN_DST" ./cmd/recorder )
}

log "installing recorder binary"
install_binary
[ -x "$BIN_DST" ] || die "recorder binary was not produced at $BIN_DST"
log "installed $BIN_DST"

log "installing ffmpeg (ffmpeg + ffprobe + libopus)"
if command -v ffmpeg >/dev/null 2>&1 && command -v ffprobe >/dev/null 2>&1; then
  log "ffmpeg + ffprobe already present"
else
  apt-get update && apt-get install -y ffmpeg
fi
ffmpeg -version  >/dev/null 2>&1 || die "ffmpeg not runnable after install"
ffprobe -version >/dev/null 2>&1 || die "ffprobe not runnable after install"

log "creating dirs + rendering $ENV_DST"
mkdir -p "$CONF_DIR" "$OUTPUT_DIR"
if [ -f "$ENV_DST" ] && [ "${MV_FORCE_ENV:-0}" != "1" ]; then
  log "$ENV_DST exists; leaving it (set MV_FORCE_ENV=1 to overwrite)"
else
  render_template "$REPO_ROOT/deploy/recorder/recorder.env.tmpl" "$ENV_DST"
  chmod 600 "$ENV_DST"
fi

log "installing systemd unit"
# Render (not copy): ReadWritePaths must match REC_OUTPUT_DIR or the sandbox
# fails to start (226/NAMESPACE) when OUTPUT_DIR isn't the default.
render_template "$REPO_ROOT/deploy/recorder/livekit-recorder.service.tmpl" /etc/systemd/system/livekit-recorder.service
systemctl daemon-reload
systemctl enable livekit-recorder.service

# Retention timer (install iff retention > 0; else remove any existing).
if [ "${RETENTION_DAYS}" -gt 0 ] 2>/dev/null; then
  log "installing retention timer ($RETENTION_DAYS days)"
  render_template "$REPO_ROOT/deploy/recorder/livekit-rec-cleanup.service.tmpl" \
    /etc/systemd/system/livekit-rec-cleanup.service
  cp "$REPO_ROOT/deploy/recorder/livekit-rec-cleanup.timer" \
    /etc/systemd/system/livekit-rec-cleanup.timer
  systemctl daemon-reload
  systemctl enable --now livekit-rec-cleanup.timer
else
  log "retention disabled; removing any cleanup timer"
  systemctl disable --now livekit-rec-cleanup.timer 2>/dev/null || true
  rm -f /etc/systemd/system/livekit-rec-cleanup.service /etc/systemd/system/livekit-rec-cleanup.timer
  systemctl daemon-reload || true
fi

log "starting recorder"
systemctl restart livekit-recorder.service || warn "recorder failed to start; journalctl -u livekit-recorder -e"
sleep 1
curl -fsS --max-time 5 http://127.0.0.1:5040/health && echo || warn "recorder health check did not respond"
log "recorder installed"
