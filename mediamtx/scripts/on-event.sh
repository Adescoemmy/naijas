#!/bin/sh
# runOnAvailable / runOnUnavailable hook: tell the backend a room's
# stream appeared or disappeared so it can mark the room live/ended.
# MediaMTX provides MTX_PATH (live/<room-uuid>).
set -eu

EVENT="${1:?usage: on-event.sh available|unavailable}"
BACKEND="${MEDIAMTX_BACKEND_URL:-http://host.docker.internal:8080}"

curl -fsS --max-time 10 \
  -X POST "$BACKEND/api/v1/webhooks/mediamtx/event" \
  -H "Content-Type: application/json" \
  -H "X-MediaMTX-Secret: ${MEDIAMTX_AUTH_SECRET:?MEDIAMTX_AUTH_SECRET is required}" \
  -d "{\"event\":\"$EVENT\",\"path\":\"$MTX_PATH\"}" \
  >/dev/null
