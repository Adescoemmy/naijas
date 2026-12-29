-- Naija Stream uploads/media migration (idempotent).
-- Run AFTER migrations/001_full_schema.sql, 002_completion.sql and
-- 003_fe_integration.sql.
--
-- Required for: R2/S3 creator uploads end-to-end (presign -> confirm
-- -> register), signed audio/video file playback, album creation from
-- an uploaded cover, and storage+DB file deletion.
--
-- Before this runs, presign/confirm degrade to stateless HEAD checks,
-- but media catalog reads select the new media_assets columns, so run
-- it before deploying the matching backend build.
CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- ---------------------------------------------------------------------------
-- Upload paper trail: one row per presigned PUT, from presign through
-- HEAD confirm to catalog registration. Confirm compares the real
-- object (size/type from HEAD) against what was declared here, and
-- content deletion uses asset_id/album_id to find the bytes to remove.
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS uploads (
  id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  creator_id          UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  object_key          TEXT NOT NULL UNIQUE,
  kind                TEXT NOT NULL CHECK (kind IN ('audio','video','poster')),
  filename            TEXT NOT NULL,
  content_type        TEXT NOT NULL,
  declared_size_bytes BIGINT NOT NULL CHECK (declared_size_bytes > 0),
  actual_size_bytes   BIGINT CHECK (actual_size_bytes IS NULL OR actual_size_bytes > 0),
  status              TEXT NOT NULL DEFAULT 'presigned'
                      CHECK (status IN ('presigned','confirmed','registered','deleted','failed')),
  asset_id            UUID REFERENCES media_assets(id) ON DELETE SET NULL,
  album_id            UUID REFERENCES albums(id) ON DELETE SET NULL,
  expires_at          TIMESTAMPTZ NOT NULL,
  confirmed_at        TIMESTAMPTZ,
  created_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_uploads_creator_status
  ON uploads (creator_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_uploads_asset ON uploads (asset_id)
  WHERE asset_id IS NOT NULL;

-- ---------------------------------------------------------------------------
-- media_assets: the uploaded file behind a track/video. object_key is
-- the storage key playback presigns a GET for; hls_master_url keeps
-- holding the same key for uploaded files (older convention) or an
-- external HLS URL for seeded/Cloudflare content. cover_object_key is
-- the poster upload; cover_url stays the display URL (public base or
-- a signed GET resolved at read time when only the key is stored).
-- ---------------------------------------------------------------------------
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS object_key       TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS cover_object_key TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS content_type     TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS size_bytes       BIGINT
  CHECK (size_bytes IS NULL OR size_bytes >= 0);

-- Backfill rows registered before this migration, where the object
-- key was stored in hls_master_url.
UPDATE media_assets
SET object_key = hls_master_url
WHERE object_key IS NULL AND hls_master_url LIKE 'uploads/%';

CREATE UNIQUE INDEX IF NOT EXISTS idx_media_object_key
  ON media_assets (object_key) WHERE object_key IS NOT NULL;

-- Album cover uploads get the same treatment as track/video posters.
ALTER TABLE albums ADD COLUMN IF NOT EXISTS cover_object_key TEXT;
