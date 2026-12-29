# Live streaming with MediaMTX

Naija Stream live streaming is self-hosted with
[MediaMTX](https://mediamtx.org) (open source). No Cloudflare Stream:
that code stays in the repo but is **off** unless
`CLOUDFLARE_STREAM_ENABLED=true` *and* MediaMTX is not configured.
Recordings go to Cloudflare R2 (the same `STORAGE_*` bucket as creator
uploads). Files/replays are served from R2; live playback is HLS from
MediaMTX.

## How it fits together

```
OBS ──RTMP 1935──┐
                 ├─► MediaMTX ──HLS 8888──► viewers (hls.js / Safari)
Browser ─WHIP 8889┘      │
                         ├─ auth webhook ─► Go API (stream key / signed HLS)
                         ├─ hooks ────────► Go API (live/ended, recording)
                         ├─ control API 9997 (viewer counts, kick; private)
                         └─ recording ─► rclone ─► R2 ─► replay (presigned)
```

One MediaMTX path per live room: `live/<room-uuid>`.

| Thing | URL / value |
|---|---|
| OBS Server | `MEDIAMTX_RTMP_PUBLISH_URL` e.g. `rtmp://stream.example.com:1935/live` |
| OBS Stream Key | `<room-uuid>?user=<creator-uuid>&pass=<stream key>` (shown once at setup) |
| Browser WHIP | `MEDIAMTX_WHIP_BASE_URL/<room-uuid>/whip`, Basic `<creator-uuid>:<stream key>` or Bearer `<creator-uuid>:<stream key>` |
| HLS playlist | `MEDIAMTX_HLS_BASE_URL/<room-uuid>/index.m3u8` (only handed out signed) |
| Recording object | `recordings/live/<room-uuid>/<timestamp>.mp4` in R2 |

The room goes **live when the encoder actually connects** (the auth
webhook marks room + tied event live and broadcasts `stream.started`),
and **ended when it disconnects** (`runOnUnavailable` hook →
`stream.ended`) or the creator presses End (which also kicks the
publisher via the control API). Pressing "go live" in the API before
connecting an encoder returns `202 waiting for encoder` with the
ingest details — it never fakes a live room.

## Backend env vars

```bash
MEDIAMTX_ENABLED=                 # empty = on when RTMP+HLS+secret are set
MEDIAMTX_RTMP_PUBLISH_URL=rtmp://localhost:1935/live
MEDIAMTX_WHIP_BASE_URL=http://localhost:8889/live
MEDIAMTX_HLS_BASE_URL=http://localhost:8888/live
MEDIAMTX_API_URL=http://localhost:9997        # private control API
MEDIAMTX_AUTH_SECRET=<long random secret>     # shared with MediaMTX
MEDIAMTX_RECORDING_ENABLED=true
MEDIAMTX_RECORDING_R2_PREFIX=recordings
MEDIAMTX_REPLAY_BASE_URL=                     # normally empty (private bucket)
MEDIAMTX_VIEWER_SYNC_INTERVAL_SECONDS=15      # 0 disables
PLAYBACK_SIGNING_SECRET=<long random secret>  # required, see below
CLOUDFLARE_STREAM_ENABLED=false
```

Startup logs say whether MediaMTX is configured and which vars are
missing (names only, never secret values).

`PLAYBACK_SIGNING_SECRET` matters: viewers get a signed HLS URL
(`?cookieCheck=1&exp=…&sub=<viewer>&sig=…`) from
`GET /streams/{event-or-room-id}/playback` after the entitlement check
(pass/subscription, or room audience), and MediaMTX asks the backend
to verify that signature before the HLS session starts. Without the
secret, playback URLs go out raw and the auth webhook only allows
unsigned reads of plain public rooms — event/follower/subscriber rooms
stay closed.

## Run it locally

```bash
# 1. Backend .env: the MEDIAMTX_* block above (localhost values),
#    PLAYBACK_SIGNING_SECRET set, API running on :8080.
# 2. MediaMTX (same secret!):
export MEDIAMTX_AUTH_SECRET=<same secret as backend>
# optional, for recording upload to R2:
export STORAGE_ENDPOINT=... STORAGE_BUCKET=... \
       STORAGE_ACCESS_KEY=... STORAGE_SECRET_KEY=...
docker compose -f docker-compose.mediamtx.yml up -d --build
```

No Docker? Download the MediaMTX binary, use `mediamtx/mediamtx.yml`
(replace `CHANGE_ME` in `authHTTPAddress` with the secret and point it
at your backend), and put `mediamtx/scripts/*.sh` at `/scripts/` (or
edit the hook paths). Recording upload needs `curl` + `rclone` on PATH.

Then in the app: Creator Studio → Go Live → create the broadcast →
copy OBS Server + Stream Key into OBS (Settings → Stream → Service:
Custom), or use **Start browser camera** (WHIP). Start streaming in
OBS; the room flips live on connect. Watch from another account.

## VPS / production checklist

MediaMTX needs a host with open ports — it cannot run on Render/Vercel.
A small VPS (or Fly.io with UDP) next to the Render API works:

- DNS: `stream.yourdomain.com` → VPS.
- Firewall: `1935/tcp` RTMP, `8888/tcp` HLS, `8889/tcp` WHIP,
  `8189/udp` WebRTC media. **Never** open `9997` (control API) —
  the backend reaches it privately/localhost, or over a tunnel/VPN.
  If the API is on Render and MediaMTX on a VPS, `MEDIAMTX_API_URL`
  needs a private path (Tailscale/WireGuard) — do not just expose it.
- HTTPS: browsers require a secure context for camera/mic (WHIP) and
  will block mixed-content HLS from the HTTPS frontend. Put HLS/WHIP
  behind Caddy/nginx with Let's Encrypt, e.g.
  `MEDIAMTX_HLS_BASE_URL=https://stream.yourdomain.com/hls/live` —
  or terminate TLS in MediaMTX (`hlsEncryption`/`webrtcEncryption` +
  cert files). RTMPS (1936) likewise needs a publicly trusted cert;
  OBS rejects self-signed. Plain RTMP ingest is fine to start.
- `mediamtx/mediamtx.yml`: set `webrtcAdditionalHosts: ["<public IP or
  stream.yourdomain.com>"]` (required behind NAT/Docker or WHIP media
  never connects) and add the production frontend origin to
  `hlsAllowOrigins` + `webrtcAllowOrigins` (exact origins — HLS uses
  cookies, so `*` does not work for credentialed playback).
- Backend env (Render): the `MEDIAMTX_*` block with the public URLs,
  `MEDIAMTX_AUTH_SECRET`, `PLAYBACK_SIGNING_SECRET`.
- MediaMTX env: `MEDIAMTX_BACKEND_URL=https://<api host>`,
  `MEDIAMTX_AUTH_SECRET` (same), `STORAGE_*` (R2, for recordings).
  The auth webhook must reach the API — it is a normal HTTPS POST.

## Recording & replay

MediaMTX records each room to `/recordings/live/<room-uuid>/…` as
fMP4 (one segment per 6 hours). When a segment completes,
`mediamtx/scripts/on-record-complete.sh` uploads it with rclone to
`recordings/live/<room-uuid>/<segment>.mp4` in R2 and calls
`POST /api/v1/webhooks/mediamtx/recording-complete`. The backend links
it as the room's replay asset (respecting the room's `replay_on`
toggle) and flips a tied event to `replay_available`. Playback then
presigns a short-lived R2 GET after the same entitlement check — the
bucket stays private. Local segments are deleted after 7 days; if R2
is not configured the file stays local and **no replay is linked**
(honest empty state, never a fake replay).

Known limits: broadcasts longer than 6 hours split into segments and
only the latest segment is linked as the replay (no concatenation
yet). There is no transcoding/ABR ladder — MediaMTX remuxes, so OBS
settings decide quality. Use **H.264 + AAC** in OBS for HLS
compatibility. Browser WHIP commonly sends VP8/VP9 + Opus, which
plays in Chromium but not everywhere over HLS — test on real devices;
OBS/RTMP is the reliable path for paid events.

## Viewer counts

With `MEDIAMTX_API_URL` set, the backend polls
`GET /v3/paths/get/live/<room-uuid>` every
`MEDIAMTX_VIEWER_SYNC_INTERVAL_SECONDS`, stores `viewer_count` /
`peak_viewer_count`, and broadcasts `viewer.count` on the room
channel. Counts are MediaMTX readers (HLS sessions + WebRTC readers),
so they lag joins/leaves by the poll interval.

## API surface added

- `POST /creator/live/setup` — now returns `provider: "mediamtx"`,
  `obs_server_url`, `obs_stream_key`/`stream_key` (one-time),
  `whip_url`, `whip_user`, `whip_password`, `whip_token`, `hls_url`,
  `mediamtx_path`, `recording_enabled`. Setup mints a fresh creator
  stream key (only its hash is stored); rotating the key in studio
  invalidates the previous OBS setup.
- `POST /live-rooms/{id}/go-live` — `202` waiting-for-encoder while
  offline (MediaMTX configured); `200` once live.
- `POST /live-rooms/{id}/end` — ends live *or* waiting rooms, kicks
  the publisher best-effort.
- `GET /streams/{id}/playback` — `id` may be an event id **or** a
  live-room id (spontaneous creator rooms: public/followers/
  subscribers audience enforced). Response adds `provider`
  (`mediamtx`|`r2`|`direct`) and `requires_credentials` (player must
  send cookies for the MediaMTX HLS session).
- Webhooks (shared-secret, no user auth):
  `POST /webhooks/mediamtx/auth`, `/webhooks/mediamtx/event`,
  `/webhooks/mediamtx/recording-complete`.

## Troubleshooting

- **OBS connects then drops / "invalid stream key"**: the key shown at
  setup is one-time and rotates on every new setup. Re-create the
  broadcast (or rotate in studio and rebuild the key as
  `<room-uuid>?user=<creator-uuid>&pass=<new key>`) and paste exactly.
- **Room never goes live**: check MediaMTX logs for auth failures and
  that `authHTTPAddress` reaches the backend with the right secret;
  backend startup log must say `mediamtx: configured`.
- **HLS 401/403 in player**: signed URL expired (re-fetch playback),
  `PLAYBACK_SIGNING_SECRET` mismatch after restart is fine (stateless
  HMAC) but must be set; check `hlsAllowOrigins` has the exact
  frontend origin.
- **WHIP connects, no media**: `webrtcAdditionalHosts` + `8189/udp`.
- **No replay after ending**: check the hook log for rclone errors and
  that `STORAGE_*` are set in the MediaMTX environment; the object
  must land under `recordings/live/<room-uuid>/`.
