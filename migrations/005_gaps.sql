-- Naija Stream gap-closure migration (idempotent).
-- Run AFTER migrations/001_full_schema.sql, 002_completion.sql,
-- 003_fe_integration.sql and 004_uploads_media.sql, before restarting the backend with this code.
-- Most code paths degrade gracefully before this runs (profile reads,
-- login, notification/forum lists); the new writes (2FA toggle,
-- notification clear/restore, forum reactions, album/playlist
-- bookmarks, non-creator bio/banner/location) need it and answer with
-- a clear "run migration 005" style error until then.

CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- Profile fields for every user, not just creators. bio/banner_url
-- previously lived only on creator_profiles, so a viewer's edits were
-- silently dropped; location and preferences had no column at all.
-- twofa_enabled gates the email-code second step at login.
ALTER TABLE users
  ADD COLUMN IF NOT EXISTS bio TEXT,
  ADD COLUMN IF NOT EXISTS banner_url TEXT,
  ADD COLUMN IF NOT EXISTS location TEXT,
  ADD COLUMN IF NOT EXISTS twofa_enabled BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS preferences JSONB NOT NULL DEFAULT '{}'::jsonb;

-- Notification clear/restore is a soft delete: cleared rows stay in the
-- table so Restore can bring them back.
ALTER TABLE notifications
  ADD COLUMN IF NOT EXISTS cleared_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS idx_notifications_user_cleared
  ON notifications (user_id, cleared_at);

-- Forum reactions: one "like" per user per post, toggled by
-- POST /forum/posts/{id}/react.
CREATE TABLE IF NOT EXISTS forum_reactions (
  post_id    UUID NOT NULL REFERENCES forum_posts(id) ON DELETE CASCADE,
  user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (post_id, user_id)
);
CREATE INDEX IF NOT EXISTS idx_forum_reactions_post ON forum_reactions (post_id);
CREATE INDEX IF NOT EXISTS idx_forum_replies_post ON forum_replies (post_id, created_at);

-- Login second-factor codes reuse otp_codes with their own purpose so
-- they can never be confused with verification/reset/admin codes.
DO $$
DECLARE
  constraint_name TEXT;
BEGIN
  SELECT conname INTO constraint_name
  FROM pg_constraint
  WHERE conrelid = 'otp_codes'::regclass AND contype = 'c'
    AND pg_get_constraintdef(oid) LIKE '%purpose%';
  IF constraint_name IS NOT NULL THEN
    EXECUTE format('ALTER TABLE otp_codes DROP CONSTRAINT %I', constraint_name);
  END IF;
  ALTER TABLE otp_codes ADD CONSTRAINT otp_codes_purpose_check
    CHECK (purpose IN ('email_verify', 'password_reset', 'admin_mfa', 'login_2fa'));
END $$;

-- Bookmarks grow album/playlist targets (event/live_room/media_asset/
-- forum_post already existed).
DO $$
DECLARE
  constraint_name TEXT;
BEGIN
  SELECT conname INTO constraint_name
  FROM pg_constraint
  WHERE conrelid = 'user_bookmarks'::regclass AND contype = 'c'
    AND pg_get_constraintdef(oid) LIKE '%target_type%';
  IF constraint_name IS NOT NULL THEN
    EXECUTE format('ALTER TABLE user_bookmarks DROP CONSTRAINT %I', constraint_name);
  END IF;
  ALTER TABLE user_bookmarks ADD CONSTRAINT user_bookmarks_target_type_check
    CHECK (target_type IN ('event', 'live_room', 'media_asset', 'forum_post', 'album', 'playlist'));
END $$;

-- Moderation reports can target a forum post directly (removal deletes
-- the post; "comment" already covers video comments / forum replies).
DO $$
DECLARE
  constraint_name TEXT;
BEGIN
  SELECT conname INTO constraint_name
  FROM pg_constraint
  WHERE conrelid = 'moderation_reports'::regclass AND contype = 'c'
    AND pg_get_constraintdef(oid) LIKE '%target_type%';
  IF constraint_name IS NOT NULL THEN
    EXECUTE format('ALTER TABLE moderation_reports DROP CONSTRAINT %I', constraint_name);
  END IF;
  ALTER TABLE moderation_reports ADD CONSTRAINT moderation_reports_target_type_check
    CHECK (target_type IN ('event', 'live_room', 'media_asset', 'comment', 'chat_message', 'user', 'forum_post'));
END $$;
