-- Naija Stream music migration (idempotent).
-- Run AFTER migrations/001_full_schema.sql .. 005_gaps.sql, before
-- restarting the backend with this code.
--
-- What this adds: per-user play counting on watch_history so a play is
-- only counted once per user per track per 30s window (anti-spam for
-- play_count, which now drives trending/charts/recommendations), plus
-- the indexes the music sections query by (recently played, liked
-- songs, genre pages, latest albums, public playlists).
--
-- Not needed here, already in 001: media_assets.duration_sec (track
-- duration from the client at registration), media_assets.genre,
-- media_assets.play_count/download_count, saved_tracks (liked songs),
-- watch_history itself (recently played), albums/playlists.
--
-- Before this runs, the new play-counting write and GET
-- /me/recently-played answer 501 MIGRATION_REQUIRED (same pattern as
-- 005); every other music read works without it.

CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- watch_history grows play counting: play_count is how many counted
-- plays this user gave this asset, last_counted_at is when the last
-- one counted (the 30s anti-spam window is measured from it, not from
-- watched_at, which progress updates also move).
ALTER TABLE watch_history
  ADD COLUMN IF NOT EXISTS play_count INTEGER NOT NULL DEFAULT 0
    CHECK (play_count >= 0),
  ADD COLUMN IF NOT EXISTS last_counted_at TIMESTAMPTZ;

-- Recently played: one user's history, newest first.
CREATE INDEX IF NOT EXISTS idx_watch_history_user_watched
  ON watch_history (user_id, watched_at DESC);

-- Liked songs: one user's saved tracks, newest first; and like counts
-- per track.
CREATE INDEX IF NOT EXISTS idx_saved_tracks_user_saved
  ON saved_tracks (user_id, saved_at DESC);
CREATE INDEX IF NOT EXISTS idx_saved_tracks_asset
  ON saved_tracks (asset_id);

-- Genre pages / genre-filtered trending: genre matching is
-- case-insensitive, so index the lowered value.
CREATE INDEX IF NOT EXISTS idx_media_track_genre_plays
  ON media_assets (lower(genre), play_count DESC, created_at DESC)
  WHERE media_type = 'track' AND transcode_status = 'published';

-- Related tracks / artist track lists by popularity.
CREATE INDEX IF NOT EXISTS idx_media_creator_plays
  ON media_assets (creator_id, play_count DESC, created_at DESC)
  WHERE transcode_status = 'published';

-- Latest albums + albums by genre.
CREATE INDEX IF NOT EXISTS idx_albums_created
  ON albums (created_at DESC);
CREATE INDEX IF NOT EXISTS idx_albums_genre_created
  ON albums (lower(genre), created_at DESC);

-- Public/featured playlist lists.
CREATE INDEX IF NOT EXISTS idx_playlists_public_updated
  ON playlists (updated_at DESC) WHERE is_public;

-- Normalise genre values written before the API trimmed them: an
-- empty-string genre is no genre, and padded values break the
-- case-insensitive genre grouping. Safe to re-run (no rows match
-- once clean).
UPDATE media_assets SET genre = NULL WHERE btrim(genre) = '';
UPDATE media_assets SET genre = btrim(genre) WHERE genre <> btrim(genre);
UPDATE albums SET genre = btrim(genre) WHERE genre <> btrim(genre);
