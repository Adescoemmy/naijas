#!/bin/sh
# runOnRecordSegmentComplete hook: upload the finished recording
# segment to R2 (S3-compatible) and tell the backend to link it as
# the room's replay.
#
# MediaMTX provides: MTX_PATH (live/<room-uuid>), MTX_SEGMENT_PATH
# (local file), MTX_SEGMENT_DURATION (seconds, may be fractional).
# Required env: MEDIAMTX_AUTH_SECRET, MEDIAMTX_BACKEND_URL,
# STORAGE_ENDPOINT, STORAGE_BUCKET, STORAGE_ACCESS_KEY,
# STORAGE_SECRET_KEY. Optional: STORAGE_REGION (default auto),
# MEDIAMTX_RECORDING_R2_PREFIX (default recordings).
#
# If storage is not configured or the upload fails, the local file
# is kept (MediaMTX deletes it after recordDeleteAfter) and no
# replay is linked — never a fake replay.
set -eu

BACKEND="${MEDIAMTX_BACKEND_URL:-http://host.docker.internal:8080}"
PREFIX="${MEDIAMTX_RECORDING_R2_PREFIX:-recordings}"
SEGMENT_FILE="$(basename "$MTX_SEGMENT_PATH")"
OBJECT_KEY="$PREFIX/$MTX_PATH/$SEGMENT_FILE"
DURATION_SEC="$(printf '%s' "${MTX_SEGMENT_DURATION:-0}" | cut -d. -f1)"
case "$DURATION_SEC" in ''|*[!0-9]*) DURATION_SEC=0 ;; esac

if [ -z "${STORAGE_ENDPOINT:-}" ] || [ -z "${STORAGE_BUCKET:-}" ] || \
   [ -z "${STORAGE_ACCESS_KEY:-}" ] || [ -z "${STORAGE_SECRET_KEY:-}" ]; then
  echo "on-record-complete: STORAGE_* not configured; keeping $MTX_SEGMENT_PATH locally, no replay linked" >&2
  exit 0
fi

rclone copyto "$MTX_SEGMENT_PATH" ":s3:$STORAGE_BUCKET/$OBJECT_KEY" \
  --s3-provider Cloudflare \
  --s3-endpoint "$STORAGE_ENDPOINT" \
  --s3-access-key-id "$STORAGE_ACCESS_KEY" \
  --s3-secret-access-key "$STORAGE_SECRET_KEY" \
  --s3-region "${STORAGE_REGION:-auto}" \
  --s3-no-check-bucket

curl -fsS --max-time 10 \
  -X POST "$BACKEND/api/v1/webhooks/mediamtx/recording-complete" \
  -H "Content-Type: application/json" \
  -H "X-MediaMTX-Secret: ${MEDIAMTX_AUTH_SECRET:?MEDIAMTX_AUTH_SECRET is required}" \
  -d "{\"path\":\"$MTX_PATH\",\"object_key\":\"$OBJECT_KEY\",\"segment_path\":\"$MTX_SEGMENT_PATH\",\"duration_sec\":$DURATION_SEC}" \
  >/dev/null

echo "on-record-complete: uploaded $OBJECT_KEY and notified backend"
