-- Naija Stream FE-integration migration (idempotent).
-- Run AFTER migrations/001_full_schema.sql and 002_completion.sql.
-- Required for: GET /live-rooms(+detail) liked/replay_on, creator
-- broadcasts replay toggle, and admin MFA surviving token refresh.
-- (Refresh/admin login degrade gracefully before this runs; the room
-- view and broadcast queries do not.)
CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- Creator replay toggle for a broadcast (PATCH /creator/broadcasts/{id}/replay).
ALTER TABLE live_rooms
  ADD COLUMN IF NOT EXISTS replay_on BOOLEAN NOT NULL DEFAULT true;

-- Marks a refresh-token session that completed admin MFA, so rotation
-- preserves the mfa claim on the refreshed access token.
ALTER TABLE refresh_tokens
  ADD COLUMN IF NOT EXISTS mfa BOOLEAN NOT NULL DEFAULT false;

-- Per-user room likes, so room detail can answer liked=true/false
-- (like_count on live_rooms remains the aggregate counter).
CREATE TABLE IF NOT EXISTS live_room_likes (
  user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  room_id    UUID NOT NULL REFERENCES live_rooms(id) ON DELETE CASCADE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, room_id)
);
CREATE INDEX IF NOT EXISTS idx_live_room_likes_room ON live_room_likes (room_id);
