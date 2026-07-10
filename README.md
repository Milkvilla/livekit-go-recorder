# livekit-go-recorder

A lightweight, **audio-only** meeting recorder for [LiveKit](https://livekit.io).
It runs on the same media droplet as `livekit-server`, joins each meeting as a
**hidden, subscribe-only participant**, and writes **each participant's raw Opus
audio to its own `.ogg` file** — no transcoding. A separate Node worker later
pulls those files for VAD + Gemini transcription; that pipeline is out of scope
for this repo.

This repo also ships a lightweight **LiveKit install kit** (`deploy/livekit/`)
for a single-node SFU tuned for a 1 vCPU / 1 GB box.

---

## Architecture

```
  browsers (managers)
        │  WebRTC (Opus audio)
        ▼
  ┌──────────────────────── media droplet (1 vCPU / 1 GB) ────────────────────┐
  │                                                                            │
  │   Caddy :443 ──TLS──▶ livekit-server :7880  (SFU, single node, no Redis)   │
  │                              │                                             │
  │                              │ webhook: room_started / participant_joined  │
  │                              │          / room_finished   (HTTP POST)      │
  │                              ▼                                             │
  │                     livekit-recorder :5040                                 │
  │                       • joins room as hidden, subscribe-only participant   │
  │                       • per-track reorder buffer ──▶ oggwriter             │
  │                       • writes /var/lib/livekit-recorder/<meetingId>/<identity>.ogg │
  │                       • writes manifest.json on finalize                   │
  │                                                                            │
  └────────────────────────────────────┬───────────────────────────────────────┘
                                        │  (files on local disk + optional
                                        │   done-webhook POST of manifest.json)
                                        ▼
                              Node worker  ──▶  VAD + Gemini
```

The recorder is fully autonomous: LiveKit webhooks start and stop recordings.
The participant identity that the main app sets on each attendee (the manager
id) becomes the OGG filename, so every file is already labelled by speaker.

---

## How recording is triggered

LiveKit posts webhooks to every URL in its `webhook.urls` config. Add the
recorder as a **second** entry so both the main API and the recorder receive
events:

```yaml
# in livekit.yaml
webhook:
  api_key: APIexamplekey01                        # signs the webhook JWT
  urls:
    - https://api.example.com/webhook  # your main app
    - http://127.0.0.1:5040/webhook                  # this recorder (same box)
```

The **second** `webhook.urls` entry is what makes the recorder autonomous —
without it the recorder never hears about meetings. Both the main API and the
recorder receive every event.

On receipt the recorder:

| Event | Action |
|---|---|
| `room_started`, `participant_joined` | If the room name matches a configured prefix, **start** recording (idempotent). |
| `room_finished` | **Stop + finalize** the recording. |

Every webhook is signature-verified using the LiveKit API key/secret (the
same key/secret pair the SFU signs with). Unverified posts are rejected `401`.

A local **empty-timeout** (default 30s) is a faster safety net: when the last
real participant leaves, the recorder finalizes without waiting for the SFU's
own `room.empty_timeout`.

---

## Configuration

All via environment variables (the systemd unit loads them from
`/etc/livekit/recorder.env`). The [one-liner installer](#deploy--one-command)
renders this file for you from `deploy/recorder/recorder.env.tmpl`; edit it by
hand afterwards if you need to change a value outside the prompted set.

| Var | Required | Default | Meaning |
|---|---|---|---|
| `LIVEKIT_URL` | yes | — | SFU websocket URL, e.g. `wss://rtc.example.com` |
| `LIVEKIT_API_KEY` | yes | — | LiveKit API key (also verifies webhooks) |
| `LIVEKIT_API_SECRET` | yes | — | LiveKit API secret |
| `REC_OUTPUT_DIR` | no | `/var/lib/livekit-recorder` | Root dir for `<meetingId>/<identity>.ogg` + manifest |
| `REC_HTTP_ADDR` | no | `127.0.0.1:5040` | Listen address for webhook + control API |
| `REC_ROOM_PREFIXES` | no | `room-,adhoc-` | Room-name prefixes that auto-record; also strips to the meeting id |
| `REC_ROOM_EMPTY_TIMEOUT` | no | `30s` | Stop this long after the last real participant leaves |
| `REC_JITTER_PACKETS` | no | `50` | Reorder-buffer window in packets (~20ms each) |
| `REC_AUTH_TOKEN` | no | _(unset)_ | If set, required as `X-Rec-Auth` on `/record` and `/stop` |
| `REC_DONE_WEBHOOK_URL` | no | _(unset)_ | If set, the FINAL manifest is POSTed here as `recording.ready` after ffmpeg completes |
| `FFMPEG_BIN` | no | `ffmpeg` | ffmpeg executable |
| `FFPROBE_BIN` | no | `ffprobe` | ffprobe executable |
| `REC_NICE` | no | `10` | nice level for ffmpeg (ionice idle-class added when present) |
| `REC_TRIM_OFFSET_DB` | no | `6` | trimmed silence gate = `mean_volume − offset`, clamped to [-50,-25] dB |
| `REC_TRIM_FALLBACK_DB` | no | `-38` | silence-gate threshold if level measurement fails |
| `REC_TRIM_STOP_DURATION` | no | `0.8` | `silenceremove` stop_duration (seconds) |
| `REC_MIN_SPEECH_SECONDS` | no | `0.5` | trimmed duration ≥ this ⇒ `spoke: true` |
| `REC_KEEP_RAW` | no | `false` | keep the raw per-track OGG after processing |

---

## HTTP API

Served on `REC_HTTP_ADDR` (bind localhost; LiveKit posts from the same box).

### `POST /webhook`
LiveKit webhook receiver. Body is the LiveKit event; the `Authorization` header
carries the signed JWT. Signature is verified with the API key/secret. Returns
`200` on accept, `401` on a bad/missing signature. **No `X-Rec-Auth`** — this
endpoint authenticates via the LiveKit webhook signature instead.

### `POST /record`  — manual start (ops/testing)
Header `X-Rec-Auth: <REC_AUTH_TOKEN>` (only if `REC_AUTH_TOKEN` is set).
```json
{ "room": "room-42", "meetingId": "42" }
```
`meetingId` is optional; if omitted it is derived from the room name. Idempotent.
Returns `{ "status": "recording", "room": "room-42" }`.

### `POST /stop`  — manual finalize
Header `X-Rec-Auth: <REC_AUTH_TOKEN>` (only if set).
```json
{ "room": "room-42" }
```
`404` if the room is not being recorded.

### `GET /health`  — no auth
```json
{
  "status": "ok",
  "active": [
    { "room": "room-42", "meetingId": "42", "tracks": 3, "since": "2026-07-09T12:00:00Z" }
  ]
}
```

### Control-API auth (`X-Rec-Auth`)
`/record` and `/stop` are the only mutating control endpoints. When
`REC_AUTH_TOKEN` is set they require a matching `X-Rec-Auth` header (compared in
constant time); when it is unset they are open (an ops decision — keep the HTTP
listener on localhost either way). `/webhook` is never gated by `X-Rec-Auth`; it
is protected by the LiveKit webhook signature. `/health` is always open.

---

## Recording → processing → webhook

```
 live capture              on finalize (async)                  when ffmpeg done
 ───────────               ───────────────────                  ────────────────
 subscribe audio  ──▶  flush + close raw OGGs  ──▶  enqueue  ──▶  [single ffmpeg    ──▶  write final
 per participant       (valid even on crash)      (returns          worker, niced]      manifest.json
                                                   fast)         clean + trim + probe   + POST
                                                                 per track              recording.ready
```

1. **Live capture.** Each real participant's Opus audio is written to
   `<meetingId>/<identity>.ogg` (raw), jitter-corrected (see below). Every OGG
   is closed cleanly on finalize (track unpublish, participant leave, room
   finish, empty-timeout, or process shutdown) — valid even if the meeting
   crashed.
2. **Finalize hands off, fast.** When a room finalizes, its raw tracks are
   **enqueued** for post-processing and the room-finished path returns
   immediately. It does **not** block on ffmpeg.
3. **One ffmpeg at a time.** A single global worker goroutine drains the queue
   sequentially, so exactly one ffmpeg process runs across the whole recorder —
   protecting the 1 vCPU box if a new live meeting starts mid-processing. Each
   ffmpeg is run under `nice` (+ `ionice` idle-class when present) so the live
   SFU keeps CPU/IO priority.
4. **Per track, two derivatives** in the same dir:
   - `<identity>.clean.ogg` — denoised (`afftdn`), full length, `libopus 32k`;
   - `<identity>.trim.ogg` — denoised + an **adaptive** silence gate. The level
     is measured with `volumedetect`; the gate is `mean_volume − REC_TRIM_OFFSET_DB`
     clamped to [-50, -25] dB (falling back to `REC_TRIM_FALLBACK_DB` if the
     measurement fails), then `silenceremove` cuts silence.
   Durations come from `ffprobe`; `spoke = trim_duration ≥ REC_MIN_SPEECH_SECONDS`.
   The raw file is deleted unless `REC_KEEP_RAW=true`.
5. **recording.ready.** The **final** `manifest.json` is written to disk, and —
   if `REC_DONE_WEBHOOK_URL` is set — POSTed there (best-effort, a few retries)
   with an `"event":"recording.ready"` tag. This fires **after** ffmpeg, so the
   webhook is the signal that all derivatives are on disk and ready to pull.

**Resilience:** if ffmpeg/ffprobe are missing, or a single track fails, the
meeting is never lost — the affected track is marked `processed:false`, its raw
file is kept, and the manifest + webhook still fire (with a top-level
`processed:false`). One bad track ≠ a lost meeting.

```
/var/lib/livekit-recorder/
└── 42/                        # meetingId (room-42 with the prefix stripped)
    ├── mgr_1837.clean.ogg     # denoised full length
    ├── mgr_1837.trim.ogg      # denoised speech-only
    ├── mgr_2044.clean.ogg
    ├── mgr_2044.trim.ogg
    └── manifest.json          # raw *.ogg deleted unless REC_KEEP_RAW
```

`manifest.json` (final):
```json
{
  "meetingId": "42",
  "room": "room-42",
  "started_at": "2026-07-10T12:00:00Z",
  "ended_at":   "2026-07-10T12:31:12Z",
  "processed_at": "2026-07-10T12:31:29Z",
  "processed": true,
  "tracks": [
    {
      "identity": "mgr_1837", "file": "mgr_1837.ogg", "bytes": 481233,
      "clean": "mgr_1837.clean.ogg", "trim": "mgr_1837.trim.ogg",
      "bytes_clean": 351002, "bytes_trim": 120441,
      "duration_clean": 1872.4, "duration_trim": 214.8,
      "spoke": true, "processed": true
    }
  ]
}
```
The `recording.ready` webhook body is this same manifest with an added
`"event": "recording.ready"` field.

### Jitter / reorder handling
Incoming RTP is **not** dumped in arrival order. Each track runs its packets
through a small, bounded, in-order reorder buffer keyed by RTP sequence number
(`internal/recorder/reorder.go`):
- packets emit in ascending sequence order, with 16-bit wraparound handled;
- out-of-order packets are held until the gap fills, up to a window of
  `REC_JITTER_PACKETS` packets;
- if the window overflows, the missing packet is declared lost and the buffer
  skips forward so audio keeps flowing;
- on finalize the buffer is flushed in order.

The buffer is a pure, timer-free data structure with table-driven unit tests
(`internal/recorder/reorder_test.go`).

---

## Build & run

Requires Go 1.26+.

```bash
make build        # -> ./bin/recorder
make test         # unit tests (reorder buffer)
make check        # gofmt-check + vet + test (the full gate)

make lint-sh      # shellcheck the install/deploy scripts + bash tests
make test-deploy  # bash unit + dry-run integration tests for deploy/
make check-deploy # lint-sh + test-deploy (the installer gate)

# run locally against a dev SFU
LIVEKIT_URL=ws://127.0.0.1:7880 \
LIVEKIT_API_KEY=devkey \
LIVEKIT_API_SECRET=devsecret... \
REC_OUTPUT_DIR=./out \
make run
```

---

## Deploy — one command

On the media droplet (fresh **or** already running LiveKit):

```bash
curl -fsSL https://raw.githubusercontent.com/milkvilla/livekit-go-recorder/main/install.sh | sudo bash
```

It clones this repo to `/opt/livekit-go-recorder`, then interactively asks for:

| Prompt | Env override | Default |
|---|---|---|
| RTC domain (e.g. `rtc.example.com`) | `MV_RTC_DOMAIN` | — (required) |
| Main app webhook URL | `MV_MAIN_WEBHOOK_URL` | — (required) |
| Recording-ready webhook URL | `MV_DONE_WEBHOOK_URL` | empty |
| Recordings storage dir | `MV_OUTPUT_DIR` | `/var/lib/livekit-recorder` |
| Retention days (`0`=forever) | `MV_RETENTION_DAYS` | `14` |
| Room prefixes | `MV_ROOM_PREFIXES` | `room-,adhoc-` |
| Control-API token | `MV_REC_AUTH_TOKEN` | empty |

`MV_OUTPUT_DIR` must live under a writable root (e.g. `/var`, `/opt`, `/srv`) —
the recorder's systemd unit runs with `ProtectSystem=full`/`ProtectHome=true`,
which blocks writes under `/etc`, `/usr`, and `/home`.

It generates one API key/secret (or **preserves** an existing box's), renders
every config, installs livekit-server + Caddy + the recorder + ffmpeg + a
retention timer, then prints the credentials and the `.env` block for the main
app (also saved to `/etc/livekit/CREDENTIALS.txt`).

To **re-provision a box with the same identity** — a drop-in replacement whose
key/secret your main app already knows — pin them on a fresh install with
`MV_API_KEY=<key>` + `MV_API_SECRET=<secret>` (both together, or neither). Then
there is nothing to retrieve after boot: the box uses the key you supplied.

Non-interactive / CI: set every required `MV_*` and add `MV_NONINTERACTIVE=1`.
Preview without changing anything: add `MV_DRY_RUN=1` (renders configs to a
temp dir and prints planned actions).

**Fork note:** the one-liner URL hardcodes `/main/`. If you push this repo as
`master`, either rename (`git branch -m master main`) or set `MV_BRANCH=master`
and adjust the URL.

### Provision a fresh droplet (cloud-init / user data)

The one-liner is interactive, so on a headless first boot you must supply the
config up front and force non-interactive mode. Paste this into the droplet's
**User data** field (DigitalOcean, or any cloud-init `#!/bin/bash` field) — it
runs once, as root, on first boot:

```bash
#!/bin/bash
export MV_NONINTERACTIVE=1

# LiveKit key/secret. Pin an EXISTING pair for a drop-in replacement (nothing to
# retrieve, no main-app change). OMIT both lines to generate a fresh key — then
# read it back from /etc/livekit/CREDENTIALS.txt after boot.
export MV_API_KEY=<YOUR_LIVEKIT_API_KEY>
export MV_API_SECRET=<YOUR_LIVEKIT_API_SECRET>

# Your values:
export MV_RTC_DOMAIN=<rtc.your-domain.com>
export MV_MAIN_WEBHOOK_URL=<https://api.your-domain.com/api/meetings/webhook>
export MV_DONE_WEBHOOK_URL=<https://api.your-domain.com/api/meetings/recording-ready>

# Defaults — usually fine as-is:
export MV_OUTPUT_DIR=/var/lib/livekit-recorder
export MV_RETENTION_DAYS=14
export MV_ROOM_PREFIXES=room-,adhoc-

curl -fsSL https://raw.githubusercontent.com/milkvilla/livekit-go-recorder/main/install.sh | bash
```

No `sudo` needed — cloud-init already runs as root. On a fresh box the installer
also **creates a 2 GB swapfile** (only if the box is low on memory and has none)
and **enables `ufw`** — allowing SSH (the OpenSSH profile plus any `Port` from
`sshd_config`, so it can't lock you out) alongside `443/7881/7882`. Opt out with
`MV_SWAP_SIZE=0` and `MV_SKIP_UFW=1`. Also keep in mind:

- **DNS / TLS (handled):** you can point DNS **after** boot. If `MV_RTC_DOMAIN`
  doesn't resolve to this droplet yet, the installer serves a placeholder and a
  `livekit-tls-bootstrap` systemd service backs off (30s → 10min) checking DNS;
  the instant the A record points here it swaps in the real Caddy config and
  Caddy issues the cert on the **first** attempt — so it never burns Let's
  Encrypt's failed-validation limit (5/hostname/hour). Watch it with
  `journalctl -u livekit-tls-bootstrap -f`. If DNS already resolves here at
  install time, it issues immediately and the bootstrap service stays off.
- **Credentials:** a fresh box generates a new key/secret and prints them to the
  cloud-init log — read them back from `/etc/livekit/CREDENTIALS.txt`.
- **First-boot apt:** if the base image is still running `unattended-upgrades`,
  the `apt-get install ffmpeg` step can lose the lock. The installer is
  idempotent — just re-run it, or prepend `cloud-init status --wait`.
- **Firewall:** open `7882/udp` in any cloud firewall you attach (the installer
  opens it in `ufw`, but a cloud firewall is separate).

### Under the hood

`deploy/` is the droplet source of truth; every step below is idempotent and
safe to re-run. `install.sh` clones/updates the repo and hands off to
`deploy/bootstrap.sh`, which:

1. collects config (prompt, or the `MV_*` env vars above) and preflights DNS
   for `MV_RTC_DOMAIN` (warns, doesn't block);
2. detects **fresh** vs. **existing** by checking for `/etc/livekit/livekit.yaml`;
3. generates a new API key/secret (fresh box) or **preserves** the existing
   one, read out of the live config — the secret is never stored in this repo;
4. renders every template (`deploy/livekit/livekit.yaml.tmpl`,
   `deploy/livekit/Caddyfile.tmpl`, `deploy/recorder/recorder.env.tmpl`,
   `deploy/recorder/livekit-rec-cleanup.service.tmpl`) with those values;
5. runs `deploy/livekit/install-livekit.sh` on a **fresh box** — installs
   `livekit-server` (official installer) and Caddy, installs and enables the
   `livekit` + `livekit-recorder` systemd units, and opens the firewall for
   `443/tcp`, `7881/tcp`, `7882/udp` — or `deploy/livekit/harden-existing.sh`
   on an **existing / already-running box**, which applies the rendered
   config **safely**: backs up the live config + unit to `*.bak.<ts>`, opens
   `7882/udp` **before** the restart, `daemon-reload` + restart then verifies
   `systemctl is-active`, **auto-rolls back** on any failure (restores the
   backups, restarts, reverts the firewall change), and on success retires the
   old wide `50000:50200/udp` range;
6. runs `deploy/recorder/install-recorder.sh` always — `go build`s the
   recorder to `/usr/local/bin/livekit-recorder`, **installs ffmpeg**
   (`apt-get install -y ffmpeg` — provides ffmpeg + ffprobe + libopus, and
   verifies `ffmpeg -version`), creates the recordings dir, installs
   `/etc/livekit/recorder.env` + the retention-cleanup timer, and enables the
   service.

> **The recorder only records if LiveKit sends it events.** The rendered
> `livekit.yaml` always lists the recorder as a **second** `webhook.urls`
> entry — `http://127.0.0.1:5040/webhook` — alongside the main app's. Without
> it the recorder is deaf.

### Firewall

| Port | Proto | Why |
|---|---|---|
| 443 | tcp | Caddy TLS → SFU websocket |
| 7881 | tcp | RTC TCP fallback |
| 7882 | udp | Single UDP mux port for all media |

### Memory bounds

Systemd units bound memory to keep both processes under the 1 GB box:

| Unit | `MemoryMax` | `GOMEMLIMIT` | Other |
|---|---|---|---|
| `livekit.service` | 600M | 520MiB | `User=livekit`, `LimitNOFILE=100000`, `Restart=always` |
| `livekit-recorder.service` | 192M | 160MiB | `Restart=always`, `After=livekit.service` |

Health check: `curl -s http://127.0.0.1:5040/health`.

---

## LiveKit hardening / disabled features

The `deploy/livekit/` kit runs a deliberately minimal SFU. Each lightening
choice and why it is safe for this workload:

- **No Redis.** Redis is only needed for multi-node routing / shared state. This
  is a single node, so there is no Redis process to run or secure.
- **No embedded TURN.** The box has a public IP and exposes both a UDP mux port
  and a TCP fallback (`7881`), so clients on restrictive networks can still
  connect without the SFU relaying to itself. Dropping TURN removes a listener
  and its CPU/relay cost.
- **No Egress / Ingress.** Recording is done by this Go recorder (which just
  subscribes and writes OGG), not by LiveKit Egress (which would spin up a
  headless Chrome / ffmpeg pipeline — far too heavy for 1 GB). No RTMP/WHIP
  ingest is needed either.
- **ICE-lite (`use_ice_lite: true`).** With a public IP and no NAT, the server
  skips full ICE agent work (candidate gathering + connectivity checks from the
  server side), leaving that to the browser. Less CPU, faster setup.
- **Single UDP mux port (`udp_port: 7882`), not a `50000-60000` range.** One UDP
  socket carries all media via mux. That means one firewall rule and far fewer
  open sockets / less per-connection kernel bookkeeping — meaningful on a tiny
  box, and plenty for a handful of small audio meetings.
- **`log_level: warn`.** On a 1 vCPU box, info/debug logging is real CPU and
  disk churn; warn keeps only what matters.
- **Low `empty_timeout` (120s) + `departure_timeout` (20s).** Idle rooms close
  quickly, which fires `room_finished` promptly so recordings finalize and the
  SFU stops holding room state.
- **`max_participants: 15`.** A hard cap so a runaway room can't exhaust the tiny
  box.
- **systemd `MemoryMax` + `GOMEMLIMIT` on both services.** `GOMEMLIMIT` is a soft
  cap that makes the Go GC reclaim earlier; `MemoryMax` is the hard cgroup
  ceiling. Together they keep the SFU (600M) and recorder (192M) comfortably
  within 1 GB with headroom for the OS.

**Audio-only note:** there is nothing to disable server-side for video. The SFU
simply *forwards* whatever tracks are published; if clients publish only Opus
audio, unused video codecs cost essentially nothing (no decode/encode happens in
an SFU). The audio-only savings come from the clients not publishing video and
from this recorder subscribing to audio tracks only.

---

## Layout

```
cmd/recorder/main.go            wire config + http + manager + signal handling
internal/config/                env parsing + validation (incl. ffmpeg knobs)
internal/recorder/
  manager.go                    map of rooms + the processor; Start/Stop/Shutdown
  room.go                       per-room connect, callbacks, empty-timeout, hand-off
  track.go                      per-track oggwriter loop
  reorder.go                    pure seq-ordered reorder buffer
  reorder_test.go               table tests (in-order, out-of-order, gap, wrap)
  processor.go                  single sequential niced ffmpeg queue: clean+trim+probe
  processor_test.go             mean_volume parser, threshold clamp, missing-tools resilience
  manifest.go                   enriched manifest JSON types
internal/webhookapi/server.go   HTTP handlers: /webhook /record /stop /health
internal/notify/notify.go       POST manifest to the done-webhook (recording.ready)
install.sh                      one-liner entrypoint: clone/update → deploy/bootstrap.sh
deploy/bootstrap.sh             interactive orchestrator: collect → generate → render → install
deploy/lib/common.sh            shared helpers (prompt/require_env/render_template/gen keys/…)
deploy/recorder/                recorder unit + installer (+ ffmpeg) + env.tmpl + retention timer
deploy/livekit/                 SFU config + Caddy templates + units + install-livekit + harden-existing
deploy/test/                    bash unit + dry-run integration tests (make test-deploy)
```
