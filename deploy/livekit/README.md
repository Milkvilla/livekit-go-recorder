# LiveKit install kit (lightweight, single-node)

A minimal `livekit-server` deployment tuned for a **1 vCPU / 1 GB public-IP
media droplet**, sitting behind Caddy for TLS, next to `livekit-recorder`.

**Deploy via the top-level installer, not these scripts directly.** The
supported entrypoint is the one-liner in the repo root `README.md` ("Deploy —
one command"):

```bash
curl -fsSL https://raw.githubusercontent.com/milkvilla/livekit-go-recorder/main/install.sh | sudo bash
```

which clones the repo and runs `deploy/bootstrap.sh` — the interactive
orchestrator that collects config, generates/preserves the API key/secret,
renders the templates below, then calls the scripts in this directory. See
that section for the full flow and the `MV_*` env vars.

Files:

| File | Purpose |
|---|---|
| `livekit.yaml.tmpl` | SFU config template (documented inline), rendered to `/etc/livekit/livekit.yaml` by bootstrap |
| `Caddyfile.tmpl` | TLS reverse-proxy template rendered to `/etc/caddy/Caddyfile`: `/recordings/*` → recorder `127.0.0.1:5040` (worker clip downloads, Basic-auth-gated), everything else → livekit `127.0.0.1:7880` |
| `livekit.service` | systemd unit for the SFU (`User=livekit`, `MemoryMax=600M`, `GOMEMLIMIT=520MiB`, `LimitNOFILE=100000`) |
| `install-livekit.sh` | Env-driven installer for a **fresh** box: SFU + Caddy + the `livekit` unit + firewall |
| `harden-existing.sh` | Env-driven: safely apply this config + unit to an **already-running** box (backup + secret-preserve + auto-rollback) |

`install-livekit.sh` and `harden-existing.sh` are **not meant to be run
bare** — they `require_env` their inputs (`MV_RTC_DOMAIN`, `API_KEY`,
`API_SECRET`, `MV_MAIN_WEBHOOK_URL`) and `die` with e.g. `required config not
set: MV_RTC_DOMAIN` if invoked without them. `bootstrap.sh` sets all of these
before calling either script; only reach for a bare invocation when
debugging, with every required var exported by hand.

Note the `livekit-recorder` unit is **not** installed by this directory —
that's `deploy/recorder/install-recorder.sh`, which bootstrap always runs
after this step.

## Fresh box

Handled by `bootstrap.sh` (mode `fresh`, detected by the absence of
`/etc/livekit/livekit.yaml`): installs `livekit-server` via the official
installer (`curl -sSL https://get.livekit.io | bash`), installs Caddy,
renders `livekit.yaml` + `Caddyfile` from the `.tmpl` files, installs +
enables the `livekit` systemd unit, and opens the firewall (`443/tcp`,
`7881/tcp`, `7882/udp`).

## Existing box — harden in place

Handled by `bootstrap.sh` (mode `existing`, detected by the presence of
`/etc/livekit/livekit.yaml`): for a box already running LiveKit (e.g. with
the old wide UDP range), it backs up the live `livekit.yaml` + unit to
`*.bak.<ts>`, **preserves the existing API secret** by reading it out of the
live config (the secret is never in this repo), opens `7882/udp` before
restarting, applies the new config + unit, verifies the service came up, and
**auto-rolls-back** (restore backups + restart + revert firewall) on any
failure. On success it removes the old `50000:50200/udp` range.

## Webhooks

Point LiveKit at both your main API and the recorder by listing two URLs
under `webhook.urls` in the rendered `livekit.yaml` (see the top-level
README). The recorder verifies each webhook's signature with the same API
key/secret.

## Ports / firewall

| Port | Proto | Why |
|---|---|---|
| 443 | tcp | Caddy TLS → SFU websocket |
| 7881 | tcp | RTC TCP fallback (restrictive networks) |
| 7882 | udp | Single UDP mux port for all media |

`7880` (SFU) is reached only through Caddy on the same box; keep it off the
public firewall. `use_external_ip: true` makes the SFU advertise the droplet's
public IP in its ICE candidates (required on a cloud box, or media fails).

## Why so minimal?

See the **"LiveKit hardening / disabled features"** section of the top-level
`README.md` for the rationale behind no Redis, no TURN, no Egress/Ingress,
ICE-lite, the single UDP mux port, `log_level: warn`, the low timeouts, the
participant cap, and the systemd memory bounds.
