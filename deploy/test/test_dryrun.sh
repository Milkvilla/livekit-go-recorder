#!/usr/bin/env bash
# Offline end-to-end dry-run: no root, no network (DNS preflight is skipped
# under MV_DRY_RUN), no system mutation.
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
. "$HERE/assert.sh"

out="$(
  MV_DRY_RUN=1 MV_NONINTERACTIVE=1 MV_LK_CONF="$(mktemp -u)" \
  MV_RTC_DOMAIN="rtc.example.com" \
  MV_MAIN_WEBHOOK_URL="https://api.example.com/api/meetings/webhook" \
  MV_DONE_WEBHOOK_URL="" MV_OUTPUT_DIR="/var/lib/livekit-recorder" \
  MV_RETENTION_DAYS="14" MV_ROOM_PREFIXES="room-,adhoc-" MV_REC_AUTH_TOKEN="" \
  bash "$ROOT/deploy/bootstrap.sh" 2>&1
)"

assert_contains "$out" "install mode: fresh" "detects fresh on this test box"
assert_contains "$out" "DRY RUN" "dry-run banner"
assert_contains "$out" "api_key: API" "rendered webhook api_key"
assert_contains "$out" "wss://rtc.example.com" "rendered recorder url"
assert_contains "$out" "rtc.example.com {" "rendered caddy host"
assert_contains "$out" "mtime +14" "rendered cleanup retention"
assert_not_contains "$out" "{{" "no unrendered tokens"

# Stage-1 install.sh, offline, pointing at this working tree, dry-run.
out2="$(
  MV_DRY_RUN=1 MV_NONINTERACTIVE=1 MV_SKIP_CLONE=1 MV_LOCAL_REPO="$ROOT" \
  MV_RTC_DOMAIN="rtc.example.com" \
  MV_MAIN_WEBHOOK_URL="https://api.example.com/api/meetings/webhook" \
  bash "$ROOT/install.sh" 2>&1
)"
assert_contains "$out2" "using existing checkout" "stage-1 skip-clone path"
assert_contains "$out2" "DRY RUN" "stage-1 hands off to bootstrap"
assert_contains "$out2" "wss://rtc.example.com" "stage-1 renders through bootstrap"

# Fresh box with a pinned key/secret (MV_API_KEY/MV_API_SECRET) — for a drop-in
# re-provision. The rendered livekit.yaml must use the provided pair verbatim.
out3="$(
  MV_DRY_RUN=1 MV_NONINTERACTIVE=1 MV_LK_CONF="$(mktemp -u)" \
  MV_API_KEY="APIpinned01" MV_API_SECRET="pinnedsecretvalue" \
  MV_RTC_DOMAIN="rtc.example.com" \
  MV_MAIN_WEBHOOK_URL="https://api.example.com/api/meetings/webhook" \
  bash "$ROOT/deploy/bootstrap.sh" 2>&1
)"
assert_contains "$out3" "using provided API key APIpinned01" "pin: honors MV_API_KEY"
assert_contains "$out3" "APIpinned01: pinnedsecretvalue" "pin: keys block uses provided pair"
assert_contains "$out3" "api_key: APIpinned01" "pin: webhook api_key matches"
assert_not_contains "$out3" "generated new API key" "pin: does not generate"

# Mismatched pin (only key, no secret) must be rejected.
out4="$(
  MV_DRY_RUN=1 MV_NONINTERACTIVE=1 MV_LK_CONF="$(mktemp -u)" \
  MV_API_KEY="APIonly" \
  MV_RTC_DOMAIN="rtc.example.com" \
  MV_MAIN_WEBHOOK_URL="https://api.example.com/api/meetings/webhook" \
  bash "$ROOT/deploy/bootstrap.sh" 2>&1 || true
)"
assert_contains "$out4" "must be provided together" "pin: rejects key without secret"

echo "ALL test_dryrun PASS"
