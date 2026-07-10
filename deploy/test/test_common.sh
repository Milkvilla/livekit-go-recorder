#!/usr/bin/env bash
# Unit tests for deploy/lib/common.sh pure helpers.
set -uo pipefail
HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
. "$HERE/assert.sh"
. "$HERE/../lib/common.sh"

# gen_api_key: "API" + 16 lowercase hex
key="$(gen_api_key)"
assert_contains "$key" "API" "key has API prefix"
[ "${#key}" -eq 19 ] && echo "ok: key length 19" || { echo "FAIL: key length ${#key}"; exit 1; }

# gen_api_secret: 40 alphanumeric chars
sec="$(gen_api_secret)"
[ "${#sec}" -eq 40 ] && echo "ok: secret length 40" || { echo "FAIL: secret length ${#sec}"; exit 1; }

# render_template replaces {{VAR}} from env and leaves no tokens
tmp="$(mktemp -d)"
printf 'host: {{RTC_DOMAIN}}\nkey: {{API_KEY}}\nopt: {{DONE_WEBHOOK_URL}}\n' > "$tmp/in.tmpl"
RTC_DOMAIN="rtc.example.com" API_KEY="APIabc" DONE_WEBHOOK_URL="" \
  render_template "$tmp/in.tmpl" "$tmp/out"
out="$(cat "$tmp/out")"
assert_contains "$out" "host: rtc.example.com" "render domain"
assert_contains "$out" "key: APIabc" "render key"
assert_contains "$out" "opt: " "render empty optional"
assert_not_contains "$out" "{{" "no tokens left"

# discover_livekit_key parses the first entry under keys:
cat > "$tmp/lk.yaml" <<'YAML'
port: 7880
keys:
  APIexamplekey01: sup3rs3cr3tvalue

webhook:
  api_key: APIexamplekey01
YAML
read -r dk ds < <(discover_livekit_key "$tmp/lk.yaml")
assert_eq "$dk" "APIexamplekey01" "discover key name"
assert_eq "$ds" "sup3rs3cr3tvalue" "discover key secret"

# --- real templates render with no leftover tokens ---
ROOT="$(cd "$HERE/../.." && pwd)"
export RTC_DOMAIN="rtc.example.com" API_KEY="APIxxxx" API_SECRET="secretzz" \
  MAIN_WEBHOOK_URL="https://api.example.com/hook" OUTPUT_DIR="/var/lib/livekit-recorder" \
  ROOM_PREFIXES="room-,adhoc-" REC_AUTH_TOKEN="" DONE_WEBHOOK_URL="" RETENTION_DAYS="14"
for t in deploy/livekit/livekit.yaml.tmpl deploy/livekit/Caddyfile.tmpl \
         deploy/recorder/recorder.env.tmpl deploy/recorder/livekit-rec-cleanup.service.tmpl \
         deploy/recorder/livekit-recorder.service.tmpl; do
  render_template "$ROOT/$t" "$tmp/$(basename "$t" .tmpl)"
  assert_not_contains "$(cat "$tmp/$(basename "$t" .tmpl)")" "{{" "no tokens in $t"
done
lk="$(cat "$tmp/livekit.yaml")"
assert_contains "$lk" "APIxxxx: secretzz" "livekit keys block"
assert_contains "$lk" "api_key: APIxxxx" "livekit webhook api_key matches"
assert_contains "$lk" "https://api.example.com/hook" "livekit main webhook url"
assert_contains "$lk" "http://127.0.0.1:5040/webhook" "livekit recorder webhook url"
assert_contains "$(cat "$tmp/Caddyfile")" "rtc.example.com {" "caddy host"
assert_contains "$(cat "$tmp/Caddyfile")" "handle /recordings/* {" "caddy /recordings route present"
assert_contains "$(cat "$tmp/Caddyfile")" "reverse_proxy 127.0.0.1:5040" "caddy /recordings -> recorder :5040"
assert_contains "$(cat "$tmp/Caddyfile")" "reverse_proxy 127.0.0.1:7880" "caddy default -> livekit :7880"
env_out="$(cat "$tmp/recorder.env")"
assert_contains "$env_out" "LIVEKIT_URL=wss://rtc.example.com" "recorder url"
assert_contains "$env_out" "REC_OUTPUT_DIR=/var/lib/livekit-recorder" "recorder output dir"
assert_contains "$(cat "$tmp/livekit-rec-cleanup.service")" "-mtime +14" "cleanup retention days"
assert_contains "$(cat "$tmp/livekit-recorder.service")" "ReadWritePaths=/var/lib/livekit-recorder" "recorder unit ReadWritePaths matches output dir"

echo "ALL test_common PASS"
