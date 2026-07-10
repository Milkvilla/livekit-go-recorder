#!/usr/bin/env bash
# install.sh — one-liner bootstrap for the LiveKit recorder stack.
#
#   curl -fsSL https://raw.githubusercontent.com/milkvilla/livekit-go-recorder/main/install.sh | sudo bash
#
# Fetches the repo and hands off to deploy/bootstrap.sh (which prompts via
# /dev/tty). Must run as root — the one-liner pipes into `sudo bash`.
set -uo pipefail

REPO="${MV_REPO:-milkvilla/livekit-go-recorder}"
BRANCH="${MV_BRANCH:-main}"
DEST="${MV_DEST:-/opt/livekit-go-recorder}"

if [ "$(id -u)" -ne 0 ] && [ "${MV_DRY_RUN:-0}" != "1" ]; then
  echo "error: run as root — pipe into 'sudo bash' (curl -fsSL ... | sudo bash)" >&2
  exit 1
fi

if [ "${MV_SKIP_CLONE:-0}" = "1" ]; then
  DEST="${MV_LOCAL_REPO:-$DEST}"
  echo "==> MV_SKIP_CLONE set; using existing checkout at $DEST"
else
  if ! command -v git >/dev/null 2>&1; then
    echo "==> installing git"
    apt-get update && apt-get install -y git ca-certificates curl
  fi
  if [ -d "$DEST/.git" ]; then
    echo "==> updating $DEST ($REPO@$BRANCH)"
    git -C "$DEST" fetch --depth 1 origin "$BRANCH" \
      || { echo "error: git update of $DEST failed" >&2; exit 1; }
    git -C "$DEST" checkout -q "$BRANCH" \
      || { echo "error: git update of $DEST failed" >&2; exit 1; }
    git -C "$DEST" reset --hard -q "origin/$BRANCH" \
      || { echo "error: git update of $DEST failed" >&2; exit 1; }
  else
    echo "==> cloning $REPO@$BRANCH to $DEST"
    rm -rf "$DEST"
    git clone --depth 1 --branch "$BRANCH" "https://github.com/$REPO.git" "$DEST" \
      || { echo "error: git clone of $REPO failed" >&2; exit 1; }
  fi
fi

exec bash "$DEST/deploy/bootstrap.sh" "$@"
