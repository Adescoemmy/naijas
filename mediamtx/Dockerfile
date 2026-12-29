# MediaMTX + the two tools the hooks need: curl (backend webhooks)
# and rclone (recording upload to R2/S3). The -ffmpeg variant is
# used so runOn* hooks could remux later if ever needed.
FROM bluenviron/mediamtx:latest-ffmpeg

RUN apk add --no-cache curl rclone

COPY scripts/ /scripts/
RUN chmod +x /scripts/*.sh

# Config and recordings are mounted by docker-compose.mediamtx.yml
# (/mediamtx.yml, /recordings). The base image entrypoint runs
# /mediamtx with /mediamtx.yml.
