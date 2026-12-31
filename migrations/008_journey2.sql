-- Naija Stream Journey 2 migration (idempotent).
-- Run AFTER migrations/001_full_schema.sql .. 007_image_urls.sql.
-- Adds per-user event reactions/shares, the block reason, and makes
-- sure every column/table the Journey 2 endpoints read actually
-- exists (trailer_url, share counters, waitlist, bookmarks, follows,
-- moderation). Safe to re-run: every statement is IF NOT EXISTS /
-- ON CONFLICT / a recompute of a denormalized counter.

CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- Event trailer + counters (trailer_url/share_count/waitlist_count
-- exist since 001/002; re-asserted so a database that skipped a
-- migration still converges).
ALTER TABLE events ADD COLUMN IF NOT EXISTS trailer_url TEXT;
ALTER TABLE events ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE events ADD COLUMN IF NOT EXISTS waitlist_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS allow_comments BOOLEAN NOT NULL DEFAULT true;
ALTER TABLE live_chat_messages ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMPTZ;
ALTER TABLE live_chat_messages ADD COLUMN IF NOT EXISTS is_pinned BOOLEAN NOT NULL DEFAULT false;

-- Per-user event like/dislike: one row per user per event, reaction
-- flips in place (like <-> dislike), deleting the row clears it.
CREATE TABLE IF NOT EXISTS event_reactions (
  user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  event_id   UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
  reaction   TEXT NOT NULL CHECK (reaction IN ('like', 'dislike')),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, event_id)
);
CREATE INDEX IF NOT EXISTS idx_event_reactions_event
  ON event_reactions (event_id, reaction);

-- Per-user event shares: sharing is recorded once per user so the
-- share button can show its state and share_count only moves on the
-- first share (unsharing removes the row and decrements).
CREATE TABLE IF NOT EXISTS event_shares (
  user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  event_id   UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, event_id)
);
CREATE INDEX IF NOT EXISTS idx_event_shares_event ON event_shares (event_id);

-- Tables the Journey 2 state reads depend on (all exist since 001/003;
-- re-asserted for convergence).
CREATE TABLE IF NOT EXISTS event_waitlists (
  id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  event_id   UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
  user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (event_id, user_id)
);
CREATE TABLE IF NOT EXISTS user_bookmarks (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  target_type TEXT NOT NULL,
  target_id   UUID NOT NULL,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (user_id, target_type, target_id)
);
CREATE TABLE IF NOT EXISTS creator_follows (
  follower_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  creator_id  UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (follower_id, creator_id),
  CHECK (follower_id <> creator_id)
);
CREATE TABLE IF NOT EXISTS live_room_likes (
  user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  room_id    UUID NOT NULL REFERENCES live_rooms(id) ON DELETE CASCADE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, room_id)
);
CREATE INDEX IF NOT EXISTS idx_live_room_likes_room ON live_room_likes (room_id);
CREATE TABLE IF NOT EXISTS creator_blocked_users (
  creator_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  blocked_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (creator_id, blocked_id)
);
CREATE TABLE IF NOT EXISTS moderation_keywords (
  id         UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  creator_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  keyword    TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (creator_id, keyword)
);

-- Why a viewer was restricted, shown back in the studio audience list.
ALTER TABLE creator_blocked_users ADD COLUMN IF NOT EXISTS reason TEXT;

-- Calendar range reads + waitlist state lookups.
CREATE INDEX IF NOT EXISTS idx_events_starts_at ON events (starts_at);
CREATE INDEX IF NOT EXISTS idx_events_status_starts ON events (status, starts_at);
CREATE INDEX IF NOT EXISTS idx_event_waitlists_user ON event_waitlists (user_id, event_id);
CREATE INDEX IF NOT EXISTS idx_live_chat_room_created
  ON live_chat_messages (room_id, created_at DESC) WHERE deleted_at IS NULL;

-- Denormalized waitlist counter back in sync with the rows (the
-- join/leave endpoints maintain it transactionally from here on).
UPDATE events e
SET waitlist_count = (SELECT COUNT(*) FROM event_waitlists w WHERE w.event_id = e.id)
WHERE e.waitlist_count <> (SELECT COUNT(*) FROM event_waitlists w WHERE w.event_id = e.id);
