-- Naija Stream image-URL migration (idempotent).
-- Run AFTER migrations/001_full_schema.sql .. 006_music.sql.
--
-- Canonical image storage: every *_url image column
-- (users.avatar_url/banner_url, creator_profiles.banner_url,
-- events.poster_url, media_assets.cover_url, albums.cover_url,
-- playlists.cover_url, gift_catalog.icon_url) stores the uploaded
-- file's object key ("uploads/<owner-id>/<kind>/<file>"), never a
-- public/signed URL. The API resolves keys at read time
-- (STORAGE_PUBLIC_BASE when set, else a 24h signed GET, else the
-- field is omitted). The one external value stored as-is is a
-- Google OAuth avatar URL, set by the server at sign-in.
--
-- Before this runs, the new image upload kinds still work: presign
-- degrades to stateless HEAD verification when the old uploads.kind
-- CHECK rejects the record, and dead Stitch URLs are filtered at
-- read time either way. Run it so the uploads paper trail is kept
-- and dead values are cleaned out of the tables.

-- ---------------------------------------------------------------------------
-- uploads.kind: image kinds for every picture the API returns, not
-- just poster. (The constraint name is the Postgres default for the
-- inline CHECK in 004; drop-if-exists keeps this re-runnable.)
-- ---------------------------------------------------------------------------
ALTER TABLE uploads DROP CONSTRAINT IF EXISTS uploads_kind_check;
ALTER TABLE uploads ADD CONSTRAINT uploads_kind_check
  CHECK (kind IN ('audio','video','poster','avatar','banner',
                  'album_cover','playlist_cover','gift_icon'));

-- ---------------------------------------------------------------------------
-- Clear dead Google Stitch image URLs (lh3…/aida-public/…). The API
-- already filters these to null at read time; this removes them at
-- rest so no other consumer trips over them. Real Google OAuth
-- avatars (lh3…/a/…) are untouched. gift_catalog.icon_url is NOT
-- NULL, so its cleared value is '' (bundled-artwork fallback).
-- ---------------------------------------------------------------------------
UPDATE users SET avatar_url = NULL
WHERE avatar_url ILIKE '%aida-public%' OR avatar_url ILIKE '%/aida/%';
UPDATE users SET banner_url = NULL
WHERE banner_url ILIKE '%aida-public%' OR banner_url ILIKE '%/aida/%';
UPDATE creator_profiles SET banner_url = NULL
WHERE banner_url ILIKE '%aida-public%' OR banner_url ILIKE '%/aida/%';
UPDATE events SET poster_url = NULL
WHERE poster_url ILIKE '%aida-public%' OR poster_url ILIKE '%/aida/%';
UPDATE media_assets SET cover_url = NULL
WHERE cover_url ILIKE '%aida-public%' OR cover_url ILIKE '%/aida/%';
UPDATE albums SET cover_url = NULL
WHERE cover_url ILIKE '%aida-public%' OR cover_url ILIKE '%/aida/%';
UPDATE playlists SET cover_url = NULL
WHERE cover_url ILIKE '%aida-public%' OR cover_url ILIKE '%/aida/%';
UPDATE gift_catalog SET icon_url = ''
WHERE icon_url ILIKE '%aida-public%' OR icon_url ILIKE '%/aida/%';

-- Empty-string image values are "no image" everywhere; normalise to
-- NULL except gift_catalog.icon_url (NOT NULL, '' is its cleared
-- value).
UPDATE users SET avatar_url = NULL WHERE btrim(avatar_url) = '';
UPDATE users SET banner_url = NULL WHERE btrim(banner_url) = '';
UPDATE creator_profiles SET banner_url = NULL WHERE btrim(banner_url) = '';
UPDATE events SET poster_url = NULL WHERE btrim(poster_url) = '';
UPDATE media_assets SET cover_url = NULL WHERE btrim(cover_url) = '';
UPDATE albums SET cover_url = NULL WHERE btrim(cover_url) = '';
UPDATE playlists SET cover_url = NULL WHERE btrim(cover_url) = '';
