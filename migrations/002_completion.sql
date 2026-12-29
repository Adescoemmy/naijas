-- Naija Stream completion migration (idempotent).
-- Run AFTER the base schema in DATABASE_SCHEMA.md (001). Safe to re-run.
CREATE EXTENSION IF NOT EXISTS pgcrypto;
CREATE EXTENSION IF NOT EXISTS citext;

-- Guest checkout magic watch links (hashed at rest, like refresh tokens).
CREATE TABLE IF NOT EXISTS guest_magic_tokens (
  id             UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  email          CITEXT NOT NULL,
  event_id       UUID REFERENCES events(id) ON DELETE CASCADE,
  transaction_id UUID REFERENCES transactions(id) ON DELETE CASCADE,
  token_hash     TEXT NOT NULL UNIQUE,
  expires_at     TIMESTAMPTZ NOT NULL,
  used_at        TIMESTAMPTZ,
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_guest_magic_email ON guest_magic_tokens (email, created_at DESC);

-- Share counters for entities that lacked one (forum_posts already has share_count).
ALTER TABLE events       ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE live_rooms   ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;

-- Cloudflare Stream identifiers alongside raw URLs.
ALTER TABLE live_rooms   ADD COLUMN IF NOT EXISTS cf_live_input_uid TEXT;
ALTER TABLE live_rooms   ADD COLUMN IF NOT EXISTS cf_playback_uid TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS cf_video_uid TEXT;

-- Payout bookkeeping for gateway transfers / manual review.
ALTER TABLE creator_payouts ADD COLUMN IF NOT EXISTS review_note TEXT;

-- Full-text search indexes (search falls back to ILIKE when no FTS match).
CREATE INDEX IF NOT EXISTS idx_events_fts ON events
  USING GIN (to_tsvector('english', coalesce(title,'') || ' ' || coalesce(description,'')));
CREATE INDEX IF NOT EXISTS idx_media_fts ON media_assets
  USING GIN (to_tsvector('english', coalesce(title,'') || ' ' || coalesce(description,'')));
CREATE INDEX IF NOT EXISTS idx_users_fts ON users
  USING GIN (to_tsvector('english', coalesce(full_name,'') || ' ' || coalesce(handle::text,'')));

-- Chat listing (All / Top) support.
CREATE INDEX IF NOT EXISTS idx_live_chat_top ON live_chat_messages
  (room_id, super_chat_coins DESC, created_at DESC) WHERE deleted_at IS NULL;
