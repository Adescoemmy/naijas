-- Naija Stream — one-file database repair (idempotent, safe to re-run)
-- Run this whole file once in the Supabase SQL editor, then restart the backend.
--
-- Why: the live database's tables exist, but a table created by an older
-- schema does not gain newer columns from CREATE TABLE IF NOT EXISTS.
-- This file (generated from backend migrations 001-015, verified against
-- the Go queries) therefore:
--   1. creates any missing table,
--   2. adds every column the backend expects to every table
--      (ADD COLUMN IF NOT EXISTS — existing columns/data untouched),
--   3. re-applies the migrations' indexes, constraints, seeds and
--      backfills, all of which are guarded / ON CONFLICT DO NOTHING.
--
-- Note: creator kind / activity / live_room_id / is_live are NOT columns.
-- The backend computes them in the query (internal/discovery
-- creatorColumns: CASE/EXISTS/subqueries over live_rooms, media_assets,
-- albums, events), so they are deliberately not added to creator_profiles.
-- creator_profiles in the live DB already has every migration column
-- (incl. studio_type, base_city, social_url/links, payout_* from 010);
-- this file covers every other table the same way in case one is behind.
--
-- Deliberately omitted: migration 015's gifting_enabled flip, which is
-- not safe to re-run after an admin has turned gifting off. If gifting
-- is off and should be on, set it in Admin > Platform Settings.

CREATE EXTENSION IF NOT EXISTS pgcrypto;
CREATE EXTENSION IF NOT EXISTS citext;

-- 1. Missing tables

CREATE TABLE IF NOT EXISTS users (
  id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  email               CITEXT UNIQUE NOT NULL,
  password_hash       TEXT, 
  full_name           TEXT NOT NULL,
  handle              CITEXT UNIQUE NOT NULL,
  avatar_url          TEXT,
  role                TEXT NOT NULL DEFAULT 'viewer'
                      CHECK (role IN ('viewer','creator','moderator','finance_admin','super_admin')),
  preferred_currency  TEXT NOT NULL DEFAULT 'NGN'
                      CHECK (preferred_currency IN ('NGN','USD','GBP')),
  playback_quality    TEXT NOT NULL DEFAULT 'auto'
                      CHECK (playback_quality IN ('auto','1080p','720p','480p','360p','audio')),
  email_verified_at   TIMESTAMPTZ,
  suspended_at        TIMESTAMPTZ,
  created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS oauth_accounts (
  id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id           UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  provider          TEXT NOT NULL CHECK (provider IN ('google','apple')),
  provider_user_id  TEXT NOT NULL,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (provider, provider_user_id)
);

CREATE TABLE IF NOT EXISTS refresh_tokens (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  family_id   UUID NOT NULL,
  token_hash  TEXT NOT NULL UNIQUE,
  device_info TEXT,
  expires_at  TIMESTAMPTZ NOT NULL,
  revoked_at  TIMESTAMPTZ,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS otp_codes (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  purpose     TEXT NOT NULL CHECK (purpose IN ('email_verify','password_reset','admin_mfa')),
  code_hash   TEXT NOT NULL,
  attempts    SMALLINT NOT NULL DEFAULT 0,
  expires_at  TIMESTAMPTZ NOT NULL,
  consumed_at TIMESTAMPTZ,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS creator_profiles (
  user_id             UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  stage_name          TEXT NOT NULL,
  category            TEXT NOT NULL, 
  bio                 TEXT,
  banner_url          TEXT,
  verified_badge      BOOLEAN NOT NULL DEFAULT false,
  kyc_status          TEXT NOT NULL DEFAULT 'pending'
                      CHECK (kyc_status IN ('pending','under_review','approved','rejected')),
  kyc_doc_url_enc     BYTEA, 
  kyc_rejection_reason TEXT,
  payout_bank_code    TEXT,
  payout_bank_name    TEXT,
  payout_nuban_enc    BYTEA, 
  stream_key_hash     TEXT UNIQUE,
  follower_count      INTEGER NOT NULL DEFAULT 0 CHECK (follower_count >= 0),
  created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS creator_follows (
  follower_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  creator_id  UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (follower_id, creator_id),
  CHECK (follower_id <> creator_id)
);

CREATE TABLE IF NOT EXISTS events (
  id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  creator_id        UUID NOT NULL REFERENCES users(id),
  slug              TEXT UNIQUE NOT NULL,
  title             TEXT NOT NULL,
  description       TEXT,
  category          TEXT NOT NULL,
  venue             TEXT,
  poster_url        TEXT,
  trailer_url       TEXT,
  status            TEXT NOT NULL DEFAULT 'draft'
                    CHECK (status IN ('draft','scheduled','starting_soon','live','ended','replay_available','archived','terminated')),
  starts_at         TIMESTAMPTZ NOT NULL,
  ends_at           TIMESTAMPTZ,
  replay_expires_at TIMESTAMPTZ,
  allow_gifts       BOOLEAN NOT NULL DEFAULT true,
  is_featured       BOOLEAN NOT NULL DEFAULT false,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS event_ticket_tiers (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  event_id    UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
  name        TEXT NOT NULL, 
  price_ngn   INTEGER NOT NULL CHECK (price_ngn >= 0), 
  price_usd   INTEGER NOT NULL CHECK (price_usd >= 0), 
  price_gbp   INTEGER NOT NULL CHECK (price_gbp >= 0), 
  perks_json  JSONB NOT NULL DEFAULT '[]',
  sort_order  SMALLINT NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS live_rooms (
  id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  creator_id          UUID NOT NULL REFERENCES users(id),
  event_id            UUID REFERENCES events(id) ON DELETE SET NULL, 
  title               TEXT NOT NULL,
  category            TEXT NOT NULL,
  audience            TEXT NOT NULL DEFAULT 'public'
                      CHECK (audience IN ('public','followers','subscribers')),
  status              TEXT NOT NULL DEFAULT 'offline'
                      CHECK (status IN ('offline','live','ended','terminated')),
  allow_gifts         BOOLEAN NOT NULL DEFAULT true,
  stage_goal_coins    INTEGER NOT NULL DEFAULT 5000 CHECK (stage_goal_coins >= 0),
  stage_raised_coins  INTEGER NOT NULL DEFAULT 0 CHECK (stage_raised_coins >= 0),
  viewer_count        INTEGER NOT NULL DEFAULT 0 CHECK (viewer_count >= 0),
  peak_viewer_count   INTEGER NOT NULL DEFAULT 0 CHECK (peak_viewer_count >= 0),
  like_count          BIGINT NOT NULL DEFAULT 0 CHECK (like_count >= 0),
  playback_hls_url    TEXT,
  recording_asset_id  UUID, 
  started_at          TIMESTAMPTZ,
  ended_at            TIMESTAMPTZ,
  created_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS live_chat_messages (
  id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  room_id         UUID NOT NULL REFERENCES live_rooms(id) ON DELETE CASCADE,
  user_id         UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  message_type    TEXT NOT NULL DEFAULT 'chat'
                  CHECK (message_type IN ('chat','super_chat','gift_alert','system')),
  body            TEXT NOT NULL,
  super_chat_coins INTEGER NOT NULL DEFAULT 0,
  is_pinned       BOOLEAN NOT NULL DEFAULT false,
  deleted_at      TIMESTAMPTZ,
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS subscription_plans (
  code            TEXT PRIMARY KEY, 
  name            TEXT NOT NULL,
  billing_period  TEXT NOT NULL CHECK (billing_period IN ('monthly','annual')),
  price_ngn       INTEGER NOT NULL, 
  price_usd       INTEGER NOT NULL, 
  price_gbp       INTEGER NOT NULL, 
  max_streams     SMALLINT NOT NULL DEFAULT 2,
  features_json   JSONB NOT NULL DEFAULT '[]',
  is_active       BOOLEAN NOT NULL DEFAULT true
);

CREATE TABLE IF NOT EXISTS coin_bundles (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  code        TEXT UNIQUE NOT NULL, 
  coin_amount INTEGER NOT NULL CHECK (coin_amount > 0),
  bonus_coins INTEGER NOT NULL DEFAULT 0 CHECK (bonus_coins >= 0),
  price_ngn   INTEGER NOT NULL,
  price_usd   INTEGER NOT NULL,
  price_gbp   INTEGER NOT NULL,
  is_popular  BOOLEAN NOT NULL DEFAULT false,
  is_active   BOOLEAN NOT NULL DEFAULT true
);

CREATE TABLE IF NOT EXISTS gift_catalog (
  code        TEXT PRIMARY KEY, 
  name        TEXT NOT NULL,
  coin_cost   INTEGER NOT NULL CHECK (coin_cost > 0),
  icon_url    TEXT NOT NULL,
  sort_order  SMALLINT NOT NULL DEFAULT 0,
  is_active   BOOLEAN NOT NULL DEFAULT true
);

CREATE TABLE IF NOT EXISTS transactions (
  id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  tx_ref          TEXT UNIQUE NOT NULL,
  user_id         UUID REFERENCES users(id) ON DELETE SET NULL,
  guest_email     CITEXT,
  gateway         TEXT NOT NULL CHECK (gateway IN ('paystack','flutterwave')),
  payment_method  TEXT NOT NULL CHECK (payment_method IN ('card','bank_transfer','ussd','mobile_wallet')),
  purpose         TEXT NOT NULL CHECK (purpose IN ('event_pass','coin_bundle','subscription')),
  target_id       TEXT NOT NULL, 
  currency        TEXT NOT NULL CHECK (currency IN ('NGN','USD','GBP')),
  amount_minor    INTEGER NOT NULL CHECK (amount_minor >= 0),
  fee_minor       INTEGER NOT NULL DEFAULT 0,
  status          TEXT NOT NULL DEFAULT 'pending'
                  CHECK (status IN ('pending','processing','succeeded','failed','expired','refunded')),
  gateway_payload JSONB,
  expires_at      TIMESTAMPTZ,
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS event_passes (
  id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id         UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  event_id        UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
  tier_id         UUID NOT NULL REFERENCES event_ticket_tiers(id),
  transaction_id  UUID NOT NULL REFERENCES transactions(id),
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (user_id, event_id)
);

CREATE TABLE IF NOT EXISTS subscriptions (
  id                    UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id               UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  plan_code             TEXT NOT NULL REFERENCES subscription_plans(code),
  status                TEXT NOT NULL CHECK (status IN ('active','past_due','canceled','expired')),
  gateway               TEXT NOT NULL CHECK (gateway IN ('paystack','flutterwave')),
  gateway_auth_token    TEXT,
  current_period_start  TIMESTAMPTZ NOT NULL,
  current_period_end    TIMESTAMPTZ NOT NULL,
  cancel_at_period_end  BOOLEAN NOT NULL DEFAULT false,
  created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at            TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS coin_wallets (
  user_id     UUID PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  balance     INTEGER NOT NULL DEFAULT 0 CHECK (balance >= 0),
  updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS coin_ledger (
  id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id       UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  delta         INTEGER NOT NULL,
  balance_after INTEGER NOT NULL CHECK (balance_after >= 0),
  tx_type       TEXT NOT NULL CHECK (tx_type IN ('recharge','gift_sent','gift_refund','promo_bonus')),
  reference_id  UUID NOT NULL,
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS gift_transactions (
  id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  room_id             UUID NOT NULL REFERENCES live_rooms(id) ON DELETE CASCADE,
  sender_id           UUID NOT NULL REFERENCES users(id),
  creator_id          UUID NOT NULL REFERENCES users(id),
  gift_code           TEXT NOT NULL REFERENCES gift_catalog(code),
  quantity            SMALLINT NOT NULL DEFAULT 1 CHECK (quantity IN (1, 5, 10) OR quantity > 0),
  coin_cost           INTEGER NOT NULL CHECK (coin_cost > 0), 
  total_coins         INTEGER NOT NULL CHECK (total_coins > 0), 
  creator_share_bps   SMALLINT NOT NULL DEFAULT 8000, 
  creator_share_minor INTEGER NOT NULL CHECK (creator_share_minor >= 0),
  message             TEXT,
  created_at          TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS creator_payouts (
  id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  creator_id      UUID NOT NULL REFERENCES users(id),
  currency        TEXT NOT NULL CHECK (currency IN ('NGN','USD','GBP')),
  amount_minor    INTEGER NOT NULL CHECK (amount_minor > 0),
  status          TEXT NOT NULL DEFAULT 'pending'
                  CHECK (status IN ('pending','processing','paid','failed')),
  gateway_ref     TEXT,
  requested_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  processed_at    TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS albums (
  id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  creator_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  title         TEXT NOT NULL,
  genre         TEXT NOT NULL,
  cover_url     TEXT,
  release_date  DATE,
  created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS media_assets (
  id                UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  creator_id        UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  media_type        TEXT NOT NULL CHECK (media_type IN ('track','video','replay')),
  title             TEXT NOT NULL,
  description       TEXT,
  genre             TEXT,
  album_id          UUID REFERENCES albums(id) ON DELETE SET NULL,
  track_number      SMALLINT,
  duration_sec      INTEGER CHECK (duration_sec >= 0),
  visibility        TEXT NOT NULL DEFAULT 'public'
                    CHECK (visibility IN ('public','unlisted','subscribers')),
  transcode_status  TEXT NOT NULL DEFAULT 'uploading'
                    CHECK (transcode_status IN ('uploading','processing','published','failed')),
  hls_master_url    TEXT,
  cover_url         TEXT,
  waveform_json_url TEXT,
  play_count        BIGINT NOT NULL DEFAULT 0 CHECK (play_count >= 0),
  download_count    BIGINT NOT NULL DEFAULT 0 CHECK (download_count >= 0),
  is_featured       BOOLEAN NOT NULL DEFAULT false,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS playlists (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  title       TEXT NOT NULL,
  description TEXT,
  cover_url   TEXT,
  is_public   BOOLEAN NOT NULL DEFAULT false,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS playlist_tracks (
  playlist_id UUID NOT NULL REFERENCES playlists(id) ON DELETE CASCADE,
  asset_id    UUID NOT NULL REFERENCES media_assets(id) ON DELETE CASCADE,
  position    INTEGER NOT NULL CHECK (position >= 0),
  added_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (playlist_id, asset_id)
);

CREATE TABLE IF NOT EXISTS saved_tracks (
  user_id   UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  asset_id  UUID NOT NULL REFERENCES media_assets(id) ON DELETE CASCADE,
  saved_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, asset_id)
);

CREATE TABLE IF NOT EXISTS watch_history (
  user_id       UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  asset_id      UUID NOT NULL REFERENCES media_assets(id) ON DELETE CASCADE,
  progress_sec  INTEGER NOT NULL DEFAULT 0 CHECK (progress_sec >= 0),
  completed     BOOLEAN NOT NULL DEFAULT false,
  watched_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, asset_id)
);

CREATE TABLE IF NOT EXISTS offline_downloads (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  asset_id    UUID NOT NULL REFERENCES media_assets(id) ON DELETE CASCADE,
  device_id   TEXT NOT NULL,
  size_bytes  BIGINT NOT NULL DEFAULT 0,
  license_key TEXT NOT NULL,
  expires_at  TIMESTAMPTZ NOT NULL,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (user_id, asset_id, device_id)
);

CREATE TABLE IF NOT EXISTS video_comments (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  asset_id    UUID NOT NULL REFERENCES media_assets(id) ON DELETE CASCADE,
  user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  parent_id   UUID REFERENCES video_comments(id) ON DELETE CASCADE,
  body        TEXT NOT NULL,
  deleted_at  TIMESTAMPTZ,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS notifications (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  kind        TEXT NOT NULL CHECK (kind IN ('live_alert','ticket_receipt','coin_credit','creator_update','system')),
  title       TEXT NOT NULL,
  body        TEXT NOT NULL,
  action_url  TEXT,
  read_at     TIMESTAMPTZ,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS device_push_tokens (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  platform    TEXT NOT NULL CHECK (platform IN ('ios','android','web')),
  token       TEXT NOT NULL UNIQUE,
  updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS moderation_reports (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  reporter_id UUID NOT NULL REFERENCES users(id),
  target_type TEXT NOT NULL CHECK (target_type IN ('event','live_room','media_asset','comment','chat_message','user')),
  target_id   UUID NOT NULL,
  reason      TEXT NOT NULL,
  notes       TEXT,
  status      TEXT NOT NULL DEFAULT 'open'
              CHECK (status IN ('open','warned','removed','dismissed')),
  resolved_by UUID REFERENCES users(id),
  resolved_at TIMESTAMPTZ,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS platform_settings (
  key         TEXT PRIMARY KEY, 
  value_json  JSONB NOT NULL,
  updated_by  UUID REFERENCES users(id),
  updated_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS audit_logs (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  actor_id    UUID NOT NULL REFERENCES users(id),
  action      TEXT NOT NULL,
  target_type TEXT NOT NULL,
  target_id   UUID,
  metadata    JSONB NOT NULL DEFAULT '{}',
  ip_address  INET,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS event_waitlists (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  event_id    UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
  user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (event_id, user_id)
);

CREATE TABLE IF NOT EXISTS policy_acceptances (
  id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id      UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  room_id      UUID NOT NULL REFERENCES live_rooms(id) ON DELETE CASCADE,
  policy_ver   TEXT NOT NULL DEFAULT 'v2026.1',
  accepted_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (user_id, room_id, policy_ver)
);

CREATE TABLE IF NOT EXISTS creator_blocked_users (
  creator_id  UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  blocked_id  UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (creator_id, blocked_id)
);

CREATE TABLE IF NOT EXISTS moderation_keywords (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  creator_id  UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  keyword     TEXT NOT NULL,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (creator_id, keyword)
);

CREATE TABLE IF NOT EXISTS forum_posts (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  author_id   UUID NOT NULL REFERENCES users(id),
  topic       TEXT NOT NULL CHECK (topic IN ('gist','politics','culture')),
  body        TEXT NOT NULL,
  is_pinned   BOOLEAN NOT NULL DEFAULT false,
  share_count INTEGER NOT NULL DEFAULT 0,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS forum_replies (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  post_id     UUID NOT NULL REFERENCES forum_posts(id) ON DELETE CASCADE,
  user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  body        TEXT NOT NULL,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS event_ad_campaigns (
  id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  event_id        UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
  creator_id      UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  budget_ngn      INTEGER NOT NULL CHECK (budget_ngn >= 0),
  target_state    TEXT,
  cta_label       TEXT NOT NULL DEFAULT 'Join Waiting List',
  stream_quality  TEXT NOT NULL DEFAULT '1080p60',
  status          TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','paused','ended')),
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS user_bookmarks (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  target_type TEXT NOT NULL CHECK (target_type IN ('event','live_room','media_asset','forum_post')),
  target_id   UUID NOT NULL,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (user_id, target_type, target_id)
);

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

CREATE TABLE IF NOT EXISTS live_room_likes (
  user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  room_id    UUID NOT NULL REFERENCES live_rooms(id) ON DELETE CASCADE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, room_id)
);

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

CREATE TABLE IF NOT EXISTS forum_reactions (
  post_id    UUID NOT NULL REFERENCES forum_posts(id) ON DELETE CASCADE,
  user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (post_id, user_id)
);

CREATE TABLE IF NOT EXISTS event_reactions (
  user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  event_id   UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
  reaction   TEXT NOT NULL CHECK (reaction IN ('like', 'dislike')),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, event_id)
);

CREATE TABLE IF NOT EXISTS event_shares (
  user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  event_id   UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, event_id)
);

CREATE TABLE IF NOT EXISTS newsletter_subscribers (
  id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  email           TEXT NOT NULL UNIQUE CHECK (email = lower(email) AND position('@' in email) > 1),
  source          TEXT NOT NULL DEFAULT 'landing',
  subscribed_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  unsubscribed_at TIMESTAMPTZ,
  updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);


-- 2. Every expected column on every table (no-op where present)


-- users
ALTER TABLE users ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE users ADD COLUMN IF NOT EXISTS email CITEXT;
ALTER TABLE users ADD COLUMN IF NOT EXISTS password_hash TEXT;
ALTER TABLE users ADD COLUMN IF NOT EXISTS full_name TEXT;
ALTER TABLE users ADD COLUMN IF NOT EXISTS handle CITEXT;
ALTER TABLE users ADD COLUMN IF NOT EXISTS avatar_url TEXT;
ALTER TABLE users ADD COLUMN IF NOT EXISTS role TEXT NOT NULL DEFAULT 'viewer' CHECK (role IN ('viewer','creator','moderator','finance_admin','super_admin'));
ALTER TABLE users ADD COLUMN IF NOT EXISTS preferred_currency TEXT NOT NULL DEFAULT 'NGN' CHECK (preferred_currency IN ('NGN','USD','GBP'));
ALTER TABLE users ADD COLUMN IF NOT EXISTS playback_quality TEXT NOT NULL DEFAULT 'auto' CHECK (playback_quality IN ('auto','1080p','720p','480p','360p','audio'));
ALTER TABLE users ADD COLUMN IF NOT EXISTS email_verified_at TIMESTAMPTZ;
ALTER TABLE users ADD COLUMN IF NOT EXISTS suspended_at TIMESTAMPTZ;
ALTER TABLE users ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();
ALTER TABLE users ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- oauth_accounts
ALTER TABLE oauth_accounts ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE oauth_accounts ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE oauth_accounts ADD COLUMN IF NOT EXISTS provider TEXT CHECK (provider IN ('google','apple'));
ALTER TABLE oauth_accounts ADD COLUMN IF NOT EXISTS provider_user_id TEXT;
ALTER TABLE oauth_accounts ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- refresh_tokens
ALTER TABLE refresh_tokens ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE refresh_tokens ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE refresh_tokens ADD COLUMN IF NOT EXISTS family_id UUID;
ALTER TABLE refresh_tokens ADD COLUMN IF NOT EXISTS token_hash TEXT;
ALTER TABLE refresh_tokens ADD COLUMN IF NOT EXISTS device_info TEXT;
ALTER TABLE refresh_tokens ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ;
ALTER TABLE refresh_tokens ADD COLUMN IF NOT EXISTS revoked_at TIMESTAMPTZ;
ALTER TABLE refresh_tokens ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- otp_codes
ALTER TABLE otp_codes ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE otp_codes ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE otp_codes ADD COLUMN IF NOT EXISTS purpose TEXT CHECK (purpose IN ('email_verify','password_reset','admin_mfa'));
ALTER TABLE otp_codes ADD COLUMN IF NOT EXISTS code_hash TEXT;
ALTER TABLE otp_codes ADD COLUMN IF NOT EXISTS attempts SMALLINT NOT NULL DEFAULT 0;
ALTER TABLE otp_codes ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ;
ALTER TABLE otp_codes ADD COLUMN IF NOT EXISTS consumed_at TIMESTAMPTZ;
ALTER TABLE otp_codes ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- creator_profiles
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS stage_name TEXT;
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS category TEXT;
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS bio TEXT;
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS banner_url TEXT;
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS verified_badge BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS kyc_status TEXT NOT NULL DEFAULT 'pending' CHECK (kyc_status IN ('pending','under_review','approved','rejected'));
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS kyc_doc_url_enc BYTEA;
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS kyc_rejection_reason TEXT;
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS payout_bank_code TEXT;
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS payout_bank_name TEXT;
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS payout_nuban_enc BYTEA;
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS stream_key_hash TEXT;
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS follower_count INTEGER NOT NULL DEFAULT 0 CHECK (follower_count >= 0);
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- creator_follows
ALTER TABLE creator_follows ADD COLUMN IF NOT EXISTS follower_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE creator_follows ADD COLUMN IF NOT EXISTS creator_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE creator_follows ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- events
ALTER TABLE events ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE events ADD COLUMN IF NOT EXISTS creator_id UUID REFERENCES users(id);
ALTER TABLE events ADD COLUMN IF NOT EXISTS slug TEXT;
ALTER TABLE events ADD COLUMN IF NOT EXISTS title TEXT;
ALTER TABLE events ADD COLUMN IF NOT EXISTS description TEXT;
ALTER TABLE events ADD COLUMN IF NOT EXISTS category TEXT;
ALTER TABLE events ADD COLUMN IF NOT EXISTS venue TEXT;
ALTER TABLE events ADD COLUMN IF NOT EXISTS poster_url TEXT;
ALTER TABLE events ADD COLUMN IF NOT EXISTS trailer_url TEXT;
ALTER TABLE events ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','scheduled','starting_soon','live','ended','replay_available','archived','terminated'));
ALTER TABLE events ADD COLUMN IF NOT EXISTS starts_at TIMESTAMPTZ;
ALTER TABLE events ADD COLUMN IF NOT EXISTS ends_at TIMESTAMPTZ;
ALTER TABLE events ADD COLUMN IF NOT EXISTS replay_expires_at TIMESTAMPTZ;
ALTER TABLE events ADD COLUMN IF NOT EXISTS allow_gifts BOOLEAN NOT NULL DEFAULT true;
ALTER TABLE events ADD COLUMN IF NOT EXISTS is_featured BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE events ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();
ALTER TABLE events ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- event_ticket_tiers
ALTER TABLE event_ticket_tiers ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE event_ticket_tiers ADD COLUMN IF NOT EXISTS event_id UUID REFERENCES events(id) ON DELETE CASCADE;
ALTER TABLE event_ticket_tiers ADD COLUMN IF NOT EXISTS name TEXT;
ALTER TABLE event_ticket_tiers ADD COLUMN IF NOT EXISTS price_ngn INTEGER CHECK (price_ngn >= 0);
ALTER TABLE event_ticket_tiers ADD COLUMN IF NOT EXISTS price_usd INTEGER CHECK (price_usd >= 0);
ALTER TABLE event_ticket_tiers ADD COLUMN IF NOT EXISTS price_gbp INTEGER CHECK (price_gbp >= 0);
ALTER TABLE event_ticket_tiers ADD COLUMN IF NOT EXISTS perks_json JSONB NOT NULL DEFAULT '[]';
ALTER TABLE event_ticket_tiers ADD COLUMN IF NOT EXISTS sort_order SMALLINT NOT NULL DEFAULT 0;

-- live_rooms
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS creator_id UUID REFERENCES users(id);
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS event_id UUID REFERENCES events(id) ON DELETE SET NULL;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS title TEXT;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS category TEXT;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS audience TEXT NOT NULL DEFAULT 'public' CHECK (audience IN ('public','followers','subscribers'));
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'offline' CHECK (status IN ('offline','live','ended','terminated'));
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS allow_gifts BOOLEAN NOT NULL DEFAULT true;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS stage_goal_coins INTEGER NOT NULL DEFAULT 5000 CHECK (stage_goal_coins >= 0);
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS stage_raised_coins INTEGER NOT NULL DEFAULT 0 CHECK (stage_raised_coins >= 0);
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS viewer_count INTEGER NOT NULL DEFAULT 0 CHECK (viewer_count >= 0);
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS peak_viewer_count INTEGER NOT NULL DEFAULT 0 CHECK (peak_viewer_count >= 0);
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS like_count BIGINT NOT NULL DEFAULT 0 CHECK (like_count >= 0);
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS playback_hls_url TEXT;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS recording_asset_id UUID;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS started_at TIMESTAMPTZ;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS ended_at TIMESTAMPTZ;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- live_chat_messages
ALTER TABLE live_chat_messages ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE live_chat_messages ADD COLUMN IF NOT EXISTS room_id UUID REFERENCES live_rooms(id) ON DELETE CASCADE;
ALTER TABLE live_chat_messages ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE live_chat_messages ADD COLUMN IF NOT EXISTS message_type TEXT NOT NULL DEFAULT 'chat' CHECK (message_type IN ('chat','super_chat','gift_alert','system'));
ALTER TABLE live_chat_messages ADD COLUMN IF NOT EXISTS body TEXT;
ALTER TABLE live_chat_messages ADD COLUMN IF NOT EXISTS super_chat_coins INTEGER NOT NULL DEFAULT 0;
ALTER TABLE live_chat_messages ADD COLUMN IF NOT EXISTS is_pinned BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE live_chat_messages ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMPTZ;
ALTER TABLE live_chat_messages ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- subscription_plans
ALTER TABLE subscription_plans ADD COLUMN IF NOT EXISTS code TEXT;
ALTER TABLE subscription_plans ADD COLUMN IF NOT EXISTS name TEXT;
ALTER TABLE subscription_plans ADD COLUMN IF NOT EXISTS billing_period TEXT CHECK (billing_period IN ('monthly','annual'));
ALTER TABLE subscription_plans ADD COLUMN IF NOT EXISTS price_ngn INTEGER;
ALTER TABLE subscription_plans ADD COLUMN IF NOT EXISTS price_usd INTEGER;
ALTER TABLE subscription_plans ADD COLUMN IF NOT EXISTS price_gbp INTEGER;
ALTER TABLE subscription_plans ADD COLUMN IF NOT EXISTS max_streams SMALLINT NOT NULL DEFAULT 2;
ALTER TABLE subscription_plans ADD COLUMN IF NOT EXISTS features_json JSONB NOT NULL DEFAULT '[]';
ALTER TABLE subscription_plans ADD COLUMN IF NOT EXISTS is_active BOOLEAN NOT NULL DEFAULT true;

-- coin_bundles
ALTER TABLE coin_bundles ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE coin_bundles ADD COLUMN IF NOT EXISTS code TEXT;
ALTER TABLE coin_bundles ADD COLUMN IF NOT EXISTS coin_amount INTEGER CHECK (coin_amount > 0);
ALTER TABLE coin_bundles ADD COLUMN IF NOT EXISTS bonus_coins INTEGER NOT NULL DEFAULT 0 CHECK (bonus_coins >= 0);
ALTER TABLE coin_bundles ADD COLUMN IF NOT EXISTS price_ngn INTEGER;
ALTER TABLE coin_bundles ADD COLUMN IF NOT EXISTS price_usd INTEGER;
ALTER TABLE coin_bundles ADD COLUMN IF NOT EXISTS price_gbp INTEGER;
ALTER TABLE coin_bundles ADD COLUMN IF NOT EXISTS is_popular BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE coin_bundles ADD COLUMN IF NOT EXISTS is_active BOOLEAN NOT NULL DEFAULT true;

-- gift_catalog
ALTER TABLE gift_catalog ADD COLUMN IF NOT EXISTS code TEXT;
ALTER TABLE gift_catalog ADD COLUMN IF NOT EXISTS name TEXT;
ALTER TABLE gift_catalog ADD COLUMN IF NOT EXISTS coin_cost INTEGER CHECK (coin_cost > 0);
ALTER TABLE gift_catalog ADD COLUMN IF NOT EXISTS icon_url TEXT;
ALTER TABLE gift_catalog ADD COLUMN IF NOT EXISTS sort_order SMALLINT NOT NULL DEFAULT 0;
ALTER TABLE gift_catalog ADD COLUMN IF NOT EXISTS is_active BOOLEAN NOT NULL DEFAULT true;

-- transactions
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS tx_ref TEXT;
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS guest_email CITEXT;
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS gateway TEXT CHECK (gateway IN ('paystack','flutterwave'));
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS payment_method TEXT CHECK (payment_method IN ('card','bank_transfer','ussd','mobile_wallet'));
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS purpose TEXT CHECK (purpose IN ('event_pass','coin_bundle','subscription'));
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS target_id TEXT;
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS currency TEXT CHECK (currency IN ('NGN','USD','GBP'));
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS amount_minor INTEGER CHECK (amount_minor >= 0);
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS fee_minor INTEGER NOT NULL DEFAULT 0;
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','processing','succeeded','failed','expired','refunded'));
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS gateway_payload JSONB;
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ;
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- event_passes
ALTER TABLE event_passes ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE event_passes ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE event_passes ADD COLUMN IF NOT EXISTS event_id UUID REFERENCES events(id) ON DELETE CASCADE;
ALTER TABLE event_passes ADD COLUMN IF NOT EXISTS tier_id UUID REFERENCES event_ticket_tiers(id);
ALTER TABLE event_passes ADD COLUMN IF NOT EXISTS transaction_id UUID REFERENCES transactions(id);
ALTER TABLE event_passes ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- subscriptions
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS plan_code TEXT REFERENCES subscription_plans(code);
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS status TEXT CHECK (status IN ('active','past_due','canceled','expired'));
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS gateway TEXT CHECK (gateway IN ('paystack','flutterwave'));
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS gateway_auth_token TEXT;
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS current_period_start TIMESTAMPTZ;
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS current_period_end TIMESTAMPTZ;
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS cancel_at_period_end BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- coin_wallets
ALTER TABLE coin_wallets ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE coin_wallets ADD COLUMN IF NOT EXISTS balance INTEGER NOT NULL DEFAULT 0 CHECK (balance >= 0);
ALTER TABLE coin_wallets ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- coin_ledger
ALTER TABLE coin_ledger ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE coin_ledger ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE coin_ledger ADD COLUMN IF NOT EXISTS delta INTEGER;
ALTER TABLE coin_ledger ADD COLUMN IF NOT EXISTS balance_after INTEGER CHECK (balance_after >= 0);
ALTER TABLE coin_ledger ADD COLUMN IF NOT EXISTS tx_type TEXT CHECK (tx_type IN ('recharge','gift_sent','gift_refund','promo_bonus'));
ALTER TABLE coin_ledger ADD COLUMN IF NOT EXISTS reference_id UUID;
ALTER TABLE coin_ledger ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- gift_transactions
ALTER TABLE gift_transactions ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE gift_transactions ADD COLUMN IF NOT EXISTS room_id UUID REFERENCES live_rooms(id) ON DELETE CASCADE;
ALTER TABLE gift_transactions ADD COLUMN IF NOT EXISTS sender_id UUID REFERENCES users(id);
ALTER TABLE gift_transactions ADD COLUMN IF NOT EXISTS creator_id UUID REFERENCES users(id);
ALTER TABLE gift_transactions ADD COLUMN IF NOT EXISTS gift_code TEXT REFERENCES gift_catalog(code);
ALTER TABLE gift_transactions ADD COLUMN IF NOT EXISTS quantity SMALLINT NOT NULL DEFAULT 1 CHECK (quantity IN (1, 5, 10) OR quantity > 0);
ALTER TABLE gift_transactions ADD COLUMN IF NOT EXISTS coin_cost INTEGER CHECK (coin_cost > 0);
ALTER TABLE gift_transactions ADD COLUMN IF NOT EXISTS total_coins INTEGER CHECK (total_coins > 0);
ALTER TABLE gift_transactions ADD COLUMN IF NOT EXISTS creator_share_bps SMALLINT NOT NULL DEFAULT 8000;
ALTER TABLE gift_transactions ADD COLUMN IF NOT EXISTS creator_share_minor INTEGER CHECK (creator_share_minor >= 0);
ALTER TABLE gift_transactions ADD COLUMN IF NOT EXISTS message TEXT;
ALTER TABLE gift_transactions ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- creator_payouts
ALTER TABLE creator_payouts ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE creator_payouts ADD COLUMN IF NOT EXISTS creator_id UUID REFERENCES users(id);
ALTER TABLE creator_payouts ADD COLUMN IF NOT EXISTS currency TEXT CHECK (currency IN ('NGN','USD','GBP'));
ALTER TABLE creator_payouts ADD COLUMN IF NOT EXISTS amount_minor INTEGER CHECK (amount_minor > 0);
ALTER TABLE creator_payouts ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','processing','paid','failed'));
ALTER TABLE creator_payouts ADD COLUMN IF NOT EXISTS gateway_ref TEXT;
ALTER TABLE creator_payouts ADD COLUMN IF NOT EXISTS requested_at TIMESTAMPTZ NOT NULL DEFAULT now();
ALTER TABLE creator_payouts ADD COLUMN IF NOT EXISTS processed_at TIMESTAMPTZ;

-- albums
ALTER TABLE albums ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE albums ADD COLUMN IF NOT EXISTS creator_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE albums ADD COLUMN IF NOT EXISTS title TEXT;
ALTER TABLE albums ADD COLUMN IF NOT EXISTS genre TEXT;
ALTER TABLE albums ADD COLUMN IF NOT EXISTS cover_url TEXT;
ALTER TABLE albums ADD COLUMN IF NOT EXISTS release_date DATE;
ALTER TABLE albums ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- media_assets
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS creator_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS media_type TEXT CHECK (media_type IN ('track','video','replay'));
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS title TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS description TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS genre TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS album_id UUID REFERENCES albums(id) ON DELETE SET NULL;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS track_number SMALLINT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS duration_sec INTEGER CHECK (duration_sec >= 0);
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS visibility TEXT NOT NULL DEFAULT 'public' CHECK (visibility IN ('public','unlisted','subscribers'));
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS transcode_status TEXT NOT NULL DEFAULT 'uploading' CHECK (transcode_status IN ('uploading','processing','published','failed'));
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS hls_master_url TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS cover_url TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS waveform_json_url TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS play_count BIGINT NOT NULL DEFAULT 0 CHECK (play_count >= 0);
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS download_count BIGINT NOT NULL DEFAULT 0 CHECK (download_count >= 0);
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS is_featured BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- playlists
ALTER TABLE playlists ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE playlists ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE playlists ADD COLUMN IF NOT EXISTS title TEXT;
ALTER TABLE playlists ADD COLUMN IF NOT EXISTS description TEXT;
ALTER TABLE playlists ADD COLUMN IF NOT EXISTS cover_url TEXT;
ALTER TABLE playlists ADD COLUMN IF NOT EXISTS is_public BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE playlists ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();
ALTER TABLE playlists ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- playlist_tracks
ALTER TABLE playlist_tracks ADD COLUMN IF NOT EXISTS playlist_id UUID REFERENCES playlists(id) ON DELETE CASCADE;
ALTER TABLE playlist_tracks ADD COLUMN IF NOT EXISTS asset_id UUID REFERENCES media_assets(id) ON DELETE CASCADE;
ALTER TABLE playlist_tracks ADD COLUMN IF NOT EXISTS position INTEGER CHECK (position >= 0);
ALTER TABLE playlist_tracks ADD COLUMN IF NOT EXISTS added_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- saved_tracks
ALTER TABLE saved_tracks ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE saved_tracks ADD COLUMN IF NOT EXISTS asset_id UUID REFERENCES media_assets(id) ON DELETE CASCADE;
ALTER TABLE saved_tracks ADD COLUMN IF NOT EXISTS saved_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- watch_history
ALTER TABLE watch_history ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE watch_history ADD COLUMN IF NOT EXISTS asset_id UUID REFERENCES media_assets(id) ON DELETE CASCADE;
ALTER TABLE watch_history ADD COLUMN IF NOT EXISTS progress_sec INTEGER NOT NULL DEFAULT 0 CHECK (progress_sec >= 0);
ALTER TABLE watch_history ADD COLUMN IF NOT EXISTS completed BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE watch_history ADD COLUMN IF NOT EXISTS watched_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- offline_downloads
ALTER TABLE offline_downloads ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE offline_downloads ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE offline_downloads ADD COLUMN IF NOT EXISTS asset_id UUID REFERENCES media_assets(id) ON DELETE CASCADE;
ALTER TABLE offline_downloads ADD COLUMN IF NOT EXISTS device_id TEXT;
ALTER TABLE offline_downloads ADD COLUMN IF NOT EXISTS size_bytes BIGINT NOT NULL DEFAULT 0;
ALTER TABLE offline_downloads ADD COLUMN IF NOT EXISTS license_key TEXT;
ALTER TABLE offline_downloads ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ;
ALTER TABLE offline_downloads ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- video_comments
ALTER TABLE video_comments ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE video_comments ADD COLUMN IF NOT EXISTS asset_id UUID REFERENCES media_assets(id) ON DELETE CASCADE;
ALTER TABLE video_comments ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE video_comments ADD COLUMN IF NOT EXISTS parent_id UUID REFERENCES video_comments(id) ON DELETE CASCADE;
ALTER TABLE video_comments ADD COLUMN IF NOT EXISTS body TEXT;
ALTER TABLE video_comments ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMPTZ;
ALTER TABLE video_comments ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- notifications
ALTER TABLE notifications ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE notifications ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE notifications ADD COLUMN IF NOT EXISTS kind TEXT CHECK (kind IN ('live_alert','ticket_receipt','coin_credit','creator_update','system'));
ALTER TABLE notifications ADD COLUMN IF NOT EXISTS title TEXT;
ALTER TABLE notifications ADD COLUMN IF NOT EXISTS body TEXT;
ALTER TABLE notifications ADD COLUMN IF NOT EXISTS action_url TEXT;
ALTER TABLE notifications ADD COLUMN IF NOT EXISTS read_at TIMESTAMPTZ;
ALTER TABLE notifications ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- device_push_tokens
ALTER TABLE device_push_tokens ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE device_push_tokens ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE device_push_tokens ADD COLUMN IF NOT EXISTS platform TEXT CHECK (platform IN ('ios','android','web'));
ALTER TABLE device_push_tokens ADD COLUMN IF NOT EXISTS token TEXT;
ALTER TABLE device_push_tokens ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- moderation_reports
ALTER TABLE moderation_reports ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE moderation_reports ADD COLUMN IF NOT EXISTS reporter_id UUID REFERENCES users(id);
ALTER TABLE moderation_reports ADD COLUMN IF NOT EXISTS target_type TEXT CHECK (target_type IN ('event','live_room','media_asset','comment','chat_message','user'));
ALTER TABLE moderation_reports ADD COLUMN IF NOT EXISTS target_id UUID;
ALTER TABLE moderation_reports ADD COLUMN IF NOT EXISTS reason TEXT;
ALTER TABLE moderation_reports ADD COLUMN IF NOT EXISTS notes TEXT;
ALTER TABLE moderation_reports ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open','warned','removed','dismissed'));
ALTER TABLE moderation_reports ADD COLUMN IF NOT EXISTS resolved_by UUID REFERENCES users(id);
ALTER TABLE moderation_reports ADD COLUMN IF NOT EXISTS resolved_at TIMESTAMPTZ;
ALTER TABLE moderation_reports ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- platform_settings
ALTER TABLE platform_settings ADD COLUMN IF NOT EXISTS key TEXT;
ALTER TABLE platform_settings ADD COLUMN IF NOT EXISTS value_json JSONB;
ALTER TABLE platform_settings ADD COLUMN IF NOT EXISTS updated_by UUID REFERENCES users(id);
ALTER TABLE platform_settings ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- audit_logs
ALTER TABLE audit_logs ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE audit_logs ADD COLUMN IF NOT EXISTS actor_id UUID REFERENCES users(id);
ALTER TABLE audit_logs ADD COLUMN IF NOT EXISTS action TEXT;
ALTER TABLE audit_logs ADD COLUMN IF NOT EXISTS target_type TEXT;
ALTER TABLE audit_logs ADD COLUMN IF NOT EXISTS target_id UUID;
ALTER TABLE audit_logs ADD COLUMN IF NOT EXISTS metadata JSONB NOT NULL DEFAULT '{}';
ALTER TABLE audit_logs ADD COLUMN IF NOT EXISTS ip_address INET;
ALTER TABLE audit_logs ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- event_waitlists
ALTER TABLE event_waitlists ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE event_waitlists ADD COLUMN IF NOT EXISTS event_id UUID REFERENCES events(id) ON DELETE CASCADE;
ALTER TABLE event_waitlists ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE event_waitlists ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- live_rooms
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS event_details TEXT;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS target_country TEXT;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS target_state TEXT;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS max_viewer_cap INTEGER CHECK (max_viewer_cap IS NULL OR max_viewer_cap > 0);
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS allow_comments BOOLEAN NOT NULL DEFAULT true;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS allow_shares BOOLEAN NOT NULL DEFAULT true;

-- creator_profiles
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS studio_type TEXT NOT NULL DEFAULT 'individual' CHECK (studio_type IN ('individual', 'organization'));

-- policy_acceptances
ALTER TABLE policy_acceptances ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE policy_acceptances ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE policy_acceptances ADD COLUMN IF NOT EXISTS room_id UUID REFERENCES live_rooms(id) ON DELETE CASCADE;
ALTER TABLE policy_acceptances ADD COLUMN IF NOT EXISTS policy_ver TEXT NOT NULL DEFAULT 'v2026.1';
ALTER TABLE policy_acceptances ADD COLUMN IF NOT EXISTS accepted_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- creator_blocked_users
ALTER TABLE creator_blocked_users ADD COLUMN IF NOT EXISTS creator_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE creator_blocked_users ADD COLUMN IF NOT EXISTS blocked_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE creator_blocked_users ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- moderation_keywords
ALTER TABLE moderation_keywords ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE moderation_keywords ADD COLUMN IF NOT EXISTS creator_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE moderation_keywords ADD COLUMN IF NOT EXISTS keyword TEXT;
ALTER TABLE moderation_keywords ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- forum_posts
ALTER TABLE forum_posts ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE forum_posts ADD COLUMN IF NOT EXISTS author_id UUID REFERENCES users(id);
ALTER TABLE forum_posts ADD COLUMN IF NOT EXISTS topic TEXT CHECK (topic IN ('gist','politics','culture'));
ALTER TABLE forum_posts ADD COLUMN IF NOT EXISTS body TEXT;
ALTER TABLE forum_posts ADD COLUMN IF NOT EXISTS is_pinned BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE forum_posts ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE forum_posts ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- forum_replies
ALTER TABLE forum_replies ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE forum_replies ADD COLUMN IF NOT EXISTS post_id UUID REFERENCES forum_posts(id) ON DELETE CASCADE;
ALTER TABLE forum_replies ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE forum_replies ADD COLUMN IF NOT EXISTS body TEXT;
ALTER TABLE forum_replies ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- event_ad_campaigns
ALTER TABLE event_ad_campaigns ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE event_ad_campaigns ADD COLUMN IF NOT EXISTS event_id UUID REFERENCES events(id) ON DELETE CASCADE;
ALTER TABLE event_ad_campaigns ADD COLUMN IF NOT EXISTS creator_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE event_ad_campaigns ADD COLUMN IF NOT EXISTS budget_ngn INTEGER CHECK (budget_ngn >= 0);
ALTER TABLE event_ad_campaigns ADD COLUMN IF NOT EXISTS target_state TEXT;
ALTER TABLE event_ad_campaigns ADD COLUMN IF NOT EXISTS cta_label TEXT NOT NULL DEFAULT 'Join Waiting List';
ALTER TABLE event_ad_campaigns ADD COLUMN IF NOT EXISTS stream_quality TEXT NOT NULL DEFAULT '1080p60';
ALTER TABLE event_ad_campaigns ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','paused','ended'));
ALTER TABLE event_ad_campaigns ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- events
ALTER TABLE events ADD COLUMN IF NOT EXISTS waitlist_count INTEGER NOT NULL DEFAULT 0 CHECK (waitlist_count >= 0);

-- user_bookmarks
ALTER TABLE user_bookmarks ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE user_bookmarks ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE user_bookmarks ADD COLUMN IF NOT EXISTS target_type TEXT CHECK (target_type IN ('event','live_room','media_asset','forum_post'));
ALTER TABLE user_bookmarks ADD COLUMN IF NOT EXISTS target_id UUID;
ALTER TABLE user_bookmarks ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- guest_magic_tokens
ALTER TABLE guest_magic_tokens ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE guest_magic_tokens ADD COLUMN IF NOT EXISTS email CITEXT;
ALTER TABLE guest_magic_tokens ADD COLUMN IF NOT EXISTS event_id UUID REFERENCES events(id) ON DELETE CASCADE;
ALTER TABLE guest_magic_tokens ADD COLUMN IF NOT EXISTS transaction_id UUID REFERENCES transactions(id) ON DELETE CASCADE;
ALTER TABLE guest_magic_tokens ADD COLUMN IF NOT EXISTS token_hash TEXT;
ALTER TABLE guest_magic_tokens ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ;
ALTER TABLE guest_magic_tokens ADD COLUMN IF NOT EXISTS used_at TIMESTAMPTZ;
ALTER TABLE guest_magic_tokens ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- events
ALTER TABLE events ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;

-- media_assets
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;

-- live_rooms
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS cf_live_input_uid TEXT;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS cf_playback_uid TEXT;

-- media_assets
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS cf_video_uid TEXT;

-- creator_payouts
ALTER TABLE creator_payouts ADD COLUMN IF NOT EXISTS review_note TEXT;

-- live_rooms
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS replay_on BOOLEAN NOT NULL DEFAULT true;

-- refresh_tokens
ALTER TABLE refresh_tokens ADD COLUMN IF NOT EXISTS mfa BOOLEAN NOT NULL DEFAULT false;

-- live_room_likes
ALTER TABLE live_room_likes ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE live_room_likes ADD COLUMN IF NOT EXISTS room_id UUID REFERENCES live_rooms(id) ON DELETE CASCADE;
ALTER TABLE live_room_likes ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- uploads
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS creator_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS object_key TEXT;
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS kind TEXT CHECK (kind IN ('audio','video','poster'));
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS filename TEXT;
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS content_type TEXT;
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS declared_size_bytes BIGINT CHECK (declared_size_bytes > 0);
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS actual_size_bytes BIGINT CHECK (actual_size_bytes IS NULL OR actual_size_bytes > 0);
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'presigned' CHECK (status IN ('presigned','confirmed','registered','deleted','failed'));
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS asset_id UUID REFERENCES media_assets(id) ON DELETE SET NULL;
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS album_id UUID REFERENCES albums(id) ON DELETE SET NULL;
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ;
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS confirmed_at TIMESTAMPTZ;
ALTER TABLE uploads ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- media_assets
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS object_key TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS cover_object_key TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS content_type TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS size_bytes BIGINT CHECK (size_bytes IS NULL OR size_bytes >= 0);

-- albums
ALTER TABLE albums ADD COLUMN IF NOT EXISTS cover_object_key TEXT;

-- users
ALTER TABLE users ADD COLUMN IF NOT EXISTS bio TEXT;
ALTER TABLE users ADD COLUMN IF NOT EXISTS banner_url TEXT;
ALTER TABLE users ADD COLUMN IF NOT EXISTS location TEXT;
ALTER TABLE users ADD COLUMN IF NOT EXISTS twofa_enabled BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE users ADD COLUMN IF NOT EXISTS preferences JSONB NOT NULL DEFAULT '{}'::jsonb;

-- notifications
ALTER TABLE notifications ADD COLUMN IF NOT EXISTS cleared_at TIMESTAMPTZ;

-- forum_reactions
ALTER TABLE forum_reactions ADD COLUMN IF NOT EXISTS post_id UUID REFERENCES forum_posts(id) ON DELETE CASCADE;
ALTER TABLE forum_reactions ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE forum_reactions ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- watch_history
ALTER TABLE watch_history ADD COLUMN IF NOT EXISTS play_count INTEGER NOT NULL DEFAULT 0 CHECK (play_count >= 0);
ALTER TABLE watch_history ADD COLUMN IF NOT EXISTS last_counted_at TIMESTAMPTZ;

-- event_reactions
ALTER TABLE event_reactions ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE event_reactions ADD COLUMN IF NOT EXISTS event_id UUID REFERENCES events(id) ON DELETE CASCADE;
ALTER TABLE event_reactions ADD COLUMN IF NOT EXISTS reaction TEXT CHECK (reaction IN ('like', 'dislike'));
ALTER TABLE event_reactions ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();
ALTER TABLE event_reactions ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- event_shares
ALTER TABLE event_shares ADD COLUMN IF NOT EXISTS user_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE event_shares ADD COLUMN IF NOT EXISTS event_id UUID REFERENCES events(id) ON DELETE CASCADE;
ALTER TABLE event_shares ADD COLUMN IF NOT EXISTS created_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- creator_blocked_users
ALTER TABLE creator_blocked_users ADD COLUMN IF NOT EXISTS reason TEXT;

-- transactions
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS billing_email TEXT;

-- creator_profiles
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS base_city TEXT;
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS social_url TEXT;
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS social_links JSONB NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS payout_gateway TEXT;
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS payout_account_number TEXT;
ALTER TABLE creator_profiles ADD COLUMN IF NOT EXISTS payout_account_name TEXT;

-- media_assets
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS language TEXT;

-- events
ALTER TABLE events ADD COLUMN IF NOT EXISTS launch_mode TEXT CHECK (launch_mode IS NULL OR launch_mode IN ('schedule','live'));
ALTER TABLE events ADD COLUMN IF NOT EXISTS client_request_id TEXT;

-- media_assets
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS rights_status TEXT NOT NULL DEFAULT 'approved';

-- subscription_plans
ALTER TABLE subscription_plans ADD COLUMN IF NOT EXISTS description TEXT NOT NULL DEFAULT '';
ALTER TABLE subscription_plans ADD COLUMN IF NOT EXISTS is_popular BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE subscription_plans ADD COLUMN IF NOT EXISTS trial_days INTEGER NOT NULL DEFAULT 0 CHECK (trial_days >= 0);

-- newsletter_subscribers
ALTER TABLE newsletter_subscribers ADD COLUMN IF NOT EXISTS id UUID DEFAULT gen_random_uuid();
ALTER TABLE newsletter_subscribers ADD COLUMN IF NOT EXISTS email TEXT CHECK (email = lower(email) AND position('@' in email) > 1);
ALTER TABLE newsletter_subscribers ADD COLUMN IF NOT EXISTS source TEXT NOT NULL DEFAULT 'landing';
ALTER TABLE newsletter_subscribers ADD COLUMN IF NOT EXISTS subscribed_at TIMESTAMPTZ NOT NULL DEFAULT now();
ALTER TABLE newsletter_subscribers ADD COLUMN IF NOT EXISTS unsubscribed_at TIMESTAMPTZ;
ALTER TABLE newsletter_subscribers ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ NOT NULL DEFAULT now();

-- live_rooms
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS cover_url TEXT;


-- 3. Migration indexes / constraints / seeds / backfills (guarded)


-- from 001_full_schema.sql
DO $$
BEGIN
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint WHERE conname = 'fk_live_rooms_recording_asset'
  ) THEN
    ALTER TABLE live_rooms
      ADD CONSTRAINT fk_live_rooms_recording_asset
      FOREIGN KEY (recording_asset_id) REFERENCES media_assets(id) ON DELETE SET NULL;
  END IF;
END $$;
CREATE INDEX IF NOT EXISTS idx_events_status_starts       ON events (status, starts_at);
CREATE INDEX IF NOT EXISTS idx_events_creator             ON events (creator_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_live_rooms_status          ON live_rooms (status, viewer_count DESC);
CREATE INDEX IF NOT EXISTS idx_live_chat_room_created     ON live_chat_messages (room_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_transactions_user_created  ON transactions (user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_transactions_status        ON transactions (status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_coin_ledger_user_created   ON coin_ledger (user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_gifts_room_created         ON gift_transactions (room_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_media_type_status          ON media_assets (media_type, transcode_status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_media_creator              ON media_assets (creator_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_watch_history_user         ON watch_history (user_id, watched_at DESC);
CREATE INDEX IF NOT EXISTS idx_notifications_user_unread  ON notifications (user_id, created_at DESC) WHERE read_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_moderation_status          ON moderation_reports (status, created_at DESC);
ALTER TABLE live_rooms
  ADD COLUMN IF NOT EXISTS event_details   TEXT,
  ADD COLUMN IF NOT EXISTS target_country  TEXT,
  ADD COLUMN IF NOT EXISTS target_state    TEXT,
  ADD COLUMN IF NOT EXISTS max_viewer_cap  INTEGER CHECK (max_viewer_cap IS NULL OR max_viewer_cap > 0),
  ADD COLUMN IF NOT EXISTS allow_comments  BOOLEAN NOT NULL DEFAULT true,
  ADD COLUMN IF NOT EXISTS allow_shares    BOOLEAN NOT NULL DEFAULT true;
ALTER TABLE creator_profiles
  ADD COLUMN IF NOT EXISTS studio_type TEXT NOT NULL DEFAULT 'individual'
  CHECK (studio_type IN ('individual', 'organization'));
ALTER TABLE events
  ADD COLUMN IF NOT EXISTS waitlist_count INTEGER NOT NULL DEFAULT 0 CHECK (waitlist_count >= 0);
CREATE INDEX IF NOT EXISTS idx_events_waitlist_desc      ON events (status, waitlist_count DESC, starts_at ASC);
CREATE INDEX IF NOT EXISTS idx_event_waitlists_event     ON event_waitlists (event_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_live_chat_pinned          ON live_chat_messages (room_id, created_at DESC) WHERE is_pinned = true AND deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_media_charts_plays        ON media_assets (media_type, play_count DESC) WHERE transcode_status = 'published';
CREATE INDEX IF NOT EXISTS idx_media_charts_downloads    ON media_assets (download_count DESC) WHERE transcode_status = 'published';
CREATE INDEX IF NOT EXISTS idx_forum_posts_topic_created ON forum_posts (topic, is_pinned DESC, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_user_bookmarks_user       ON user_bookmarks (user_id, target_type, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_guest_magic_email ON guest_magic_tokens (email, created_at DESC);
ALTER TABLE events       ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE live_rooms   ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE live_rooms   ADD COLUMN IF NOT EXISTS cf_live_input_uid TEXT;
ALTER TABLE live_rooms   ADD COLUMN IF NOT EXISTS cf_playback_uid TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS cf_video_uid TEXT;
ALTER TABLE creator_payouts ADD COLUMN IF NOT EXISTS review_note TEXT;
CREATE INDEX IF NOT EXISTS idx_events_fts ON events
  USING GIN (to_tsvector('english', coalesce(title,'') || ' ' || coalesce(description,'')));
CREATE INDEX IF NOT EXISTS idx_media_fts ON media_assets
  USING GIN (to_tsvector('english', coalesce(title,'') || ' ' || coalesce(description,'')));
CREATE INDEX IF NOT EXISTS idx_users_fts ON users
  USING GIN (to_tsvector('english', coalesce(full_name,'') || ' ' || coalesce(handle::text,'')));
CREATE INDEX IF NOT EXISTS idx_live_chat_top ON live_chat_messages
  (room_id, super_chat_coins DESC, created_at DESC) WHERE deleted_at IS NULL;

-- from 002_completion.sql
CREATE INDEX IF NOT EXISTS idx_guest_magic_email ON guest_magic_tokens (email, created_at DESC);
ALTER TABLE events       ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE live_rooms   ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE live_rooms   ADD COLUMN IF NOT EXISTS cf_live_input_uid TEXT;
ALTER TABLE live_rooms   ADD COLUMN IF NOT EXISTS cf_playback_uid TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS cf_video_uid TEXT;
ALTER TABLE creator_payouts ADD COLUMN IF NOT EXISTS review_note TEXT;
CREATE INDEX IF NOT EXISTS idx_events_fts ON events
  USING GIN (to_tsvector('english', coalesce(title,'') || ' ' || coalesce(description,'')));
CREATE INDEX IF NOT EXISTS idx_media_fts ON media_assets
  USING GIN (to_tsvector('english', coalesce(title,'') || ' ' || coalesce(description,'')));
CREATE INDEX IF NOT EXISTS idx_users_fts ON users
  USING GIN (to_tsvector('english', coalesce(full_name,'') || ' ' || coalesce(handle::text,'')));
CREATE INDEX IF NOT EXISTS idx_live_chat_top ON live_chat_messages
  (room_id, super_chat_coins DESC, created_at DESC) WHERE deleted_at IS NULL;

-- from 003_fe_integration.sql
ALTER TABLE live_rooms
  ADD COLUMN IF NOT EXISTS replay_on BOOLEAN NOT NULL DEFAULT true;
ALTER TABLE refresh_tokens
  ADD COLUMN IF NOT EXISTS mfa BOOLEAN NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS idx_live_room_likes_room ON live_room_likes (room_id);

-- from 004_uploads_media.sql
CREATE INDEX IF NOT EXISTS idx_uploads_creator_status
  ON uploads (creator_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_uploads_asset ON uploads (asset_id)
  WHERE asset_id IS NOT NULL;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS object_key       TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS cover_object_key TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS content_type     TEXT;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS size_bytes       BIGINT
  CHECK (size_bytes IS NULL OR size_bytes >= 0);
UPDATE media_assets
SET object_key = hls_master_url
WHERE object_key IS NULL AND hls_master_url LIKE 'uploads/%';
CREATE UNIQUE INDEX IF NOT EXISTS idx_media_object_key
  ON media_assets (object_key) WHERE object_key IS NOT NULL;
ALTER TABLE albums ADD COLUMN IF NOT EXISTS cover_object_key TEXT;

-- from 005_gaps.sql
ALTER TABLE users
  ADD COLUMN IF NOT EXISTS bio TEXT,
  ADD COLUMN IF NOT EXISTS banner_url TEXT,
  ADD COLUMN IF NOT EXISTS location TEXT,
  ADD COLUMN IF NOT EXISTS twofa_enabled BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS preferences JSONB NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE notifications
  ADD COLUMN IF NOT EXISTS cleared_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS idx_notifications_user_cleared
  ON notifications (user_id, cleared_at);
CREATE INDEX IF NOT EXISTS idx_forum_reactions_post ON forum_reactions (post_id);
CREATE INDEX IF NOT EXISTS idx_forum_replies_post ON forum_replies (post_id, created_at);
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

-- from 006_music.sql
ALTER TABLE watch_history
  ADD COLUMN IF NOT EXISTS play_count INTEGER NOT NULL DEFAULT 0
    CHECK (play_count >= 0),
  ADD COLUMN IF NOT EXISTS last_counted_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS idx_watch_history_user_watched
  ON watch_history (user_id, watched_at DESC);
CREATE INDEX IF NOT EXISTS idx_saved_tracks_user_saved
  ON saved_tracks (user_id, saved_at DESC);
CREATE INDEX IF NOT EXISTS idx_saved_tracks_asset
  ON saved_tracks (asset_id);
CREATE INDEX IF NOT EXISTS idx_media_track_genre_plays
  ON media_assets (lower(genre), play_count DESC, created_at DESC)
  WHERE media_type = 'track' AND transcode_status = 'published';
CREATE INDEX IF NOT EXISTS idx_media_creator_plays
  ON media_assets (creator_id, play_count DESC, created_at DESC)
  WHERE transcode_status = 'published';
CREATE INDEX IF NOT EXISTS idx_albums_created
  ON albums (created_at DESC);
CREATE INDEX IF NOT EXISTS idx_albums_genre_created
  ON albums (lower(genre), created_at DESC);
CREATE INDEX IF NOT EXISTS idx_playlists_public_updated
  ON playlists (updated_at DESC) WHERE is_public;
UPDATE media_assets SET genre = NULL WHERE btrim(genre) = '';
UPDATE media_assets SET genre = btrim(genre) WHERE genre <> btrim(genre);
UPDATE albums SET genre = btrim(genre) WHERE genre <> btrim(genre);

-- from 007_image_urls.sql
ALTER TABLE uploads DROP CONSTRAINT IF EXISTS uploads_kind_check;
ALTER TABLE uploads ADD CONSTRAINT uploads_kind_check
  CHECK (kind IN ('audio','video','poster','avatar','banner',
                  'album_cover','playlist_cover','gift_icon'));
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
UPDATE users SET avatar_url = NULL WHERE btrim(avatar_url) = '';
UPDATE users SET banner_url = NULL WHERE btrim(banner_url) = '';
UPDATE creator_profiles SET banner_url = NULL WHERE btrim(banner_url) = '';
UPDATE events SET poster_url = NULL WHERE btrim(poster_url) = '';
UPDATE media_assets SET cover_url = NULL WHERE btrim(cover_url) = '';
UPDATE albums SET cover_url = NULL WHERE btrim(cover_url) = '';
UPDATE playlists SET cover_url = NULL WHERE btrim(cover_url) = '';

-- from 008_journey2.sql
ALTER TABLE events ADD COLUMN IF NOT EXISTS trailer_url TEXT;
ALTER TABLE events ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE events ADD COLUMN IF NOT EXISTS waitlist_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE media_assets ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS share_count INTEGER NOT NULL DEFAULT 0;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS allow_comments BOOLEAN NOT NULL DEFAULT true;
ALTER TABLE live_chat_messages ADD COLUMN IF NOT EXISTS deleted_at TIMESTAMPTZ;
ALTER TABLE live_chat_messages ADD COLUMN IF NOT EXISTS is_pinned BOOLEAN NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS idx_event_reactions_event
  ON event_reactions (event_id, reaction);
CREATE INDEX IF NOT EXISTS idx_event_shares_event ON event_shares (event_id);
CREATE INDEX IF NOT EXISTS idx_live_room_likes_room ON live_room_likes (room_id);
ALTER TABLE creator_blocked_users ADD COLUMN IF NOT EXISTS reason TEXT;
CREATE INDEX IF NOT EXISTS idx_events_starts_at ON events (starts_at);
CREATE INDEX IF NOT EXISTS idx_events_status_starts ON events (status, starts_at);
CREATE INDEX IF NOT EXISTS idx_event_waitlists_user ON event_waitlists (user_id, event_id);
CREATE INDEX IF NOT EXISTS idx_live_chat_room_created
  ON live_chat_messages (room_id, created_at DESC) WHERE deleted_at IS NULL;
UPDATE events e
SET waitlist_count = (SELECT COUNT(*) FROM event_waitlists w WHERE w.event_id = e.id)
WHERE e.waitlist_count <> (SELECT COUNT(*) FROM event_waitlists w WHERE w.event_id = e.id);

-- from 009_journey5.sql
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS billing_email TEXT;
ALTER TABLE users ADD COLUMN IF NOT EXISTS preferences JSONB NOT NULL DEFAULT '{}'::jsonb;
INSERT INTO subscription_plans (code, name, billing_period, price_ngn, price_usd, price_gbp, max_streams, features_json, is_active)
VALUES
  ('plus_monthly', 'Naija Stream Plus', 'monthly', 250000, 0, 0, 2,
   '["Access premium events","Watch restricted content","Access premium music","Offline downloads where licensed","Exclusive creator experiences"]'::jsonb, true),
  ('plus_annual', 'Naija Stream Plus', 'annual', 2400000, 0, 0, 2,
   '["Access premium events","Watch restricted content","Access premium music","Offline downloads where licensed","Exclusive creator experiences"]'::jsonb, true)
ON CONFLICT (code) DO NOTHING;
CREATE INDEX IF NOT EXISTS idx_media_creator_type_status
  ON media_assets (creator_id, media_type, transcode_status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_albums_creator_created
  ON albums (creator_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_live_rooms_creator_live
  ON live_rooms (creator_id, status, audience);

-- from 010_journey6.sql
ALTER TABLE creator_profiles
  ADD COLUMN IF NOT EXISTS base_city TEXT,
  ADD COLUMN IF NOT EXISTS social_url TEXT,
  ADD COLUMN IF NOT EXISTS social_links JSONB NOT NULL DEFAULT '[]'::jsonb,
  ADD COLUMN IF NOT EXISTS payout_gateway TEXT,
  ADD COLUMN IF NOT EXISTS payout_account_number TEXT,
  ADD COLUMN IF NOT EXISTS payout_account_name TEXT;
ALTER TABLE media_assets
  ADD COLUMN IF NOT EXISTS language TEXT;
ALTER TABLE media_assets DROP CONSTRAINT IF EXISTS media_assets_transcode_status_check;
ALTER TABLE media_assets ADD CONSTRAINT media_assets_transcode_status_check
  CHECK (transcode_status IN ('uploading','processing','published','failed','draft','rejected'));
ALTER TABLE events
  ADD COLUMN IF NOT EXISTS launch_mode TEXT
    CHECK (launch_mode IS NULL OR launch_mode IN ('schedule','live')),
  ADD COLUMN IF NOT EXISTS client_request_id TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS idx_events_creator_client_request
  ON events (creator_id, client_request_id)
  WHERE client_request_id IS NOT NULL;

-- from 011_journey7.sql
ALTER TABLE media_assets
  ADD COLUMN IF NOT EXISTS rights_status TEXT NOT NULL DEFAULT 'approved';
DO $$
BEGIN
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint WHERE conname = 'media_assets_rights_status_check'
  ) THEN
    ALTER TABLE media_assets
      ADD CONSTRAINT media_assets_rights_status_check
      CHECK (rights_status IN ('pending', 'approved', 'rejected'));
  END IF;
END $$;
DO $$
DECLARE
  constraint_name TEXT;
BEGIN
  SELECT conname INTO constraint_name
  FROM pg_constraint
  WHERE conrelid = 'moderation_reports'::regclass AND contype = 'c'
    AND pg_get_constraintdef(oid) LIKE '%status%warned%';
  IF constraint_name IS NOT NULL THEN
    EXECUTE format('ALTER TABLE moderation_reports DROP CONSTRAINT %I', constraint_name);
  END IF;
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint
    WHERE conrelid = 'moderation_reports'::regclass
      AND conname = 'moderation_reports_status_check'
  ) THEN
    ALTER TABLE moderation_reports
      ADD CONSTRAINT moderation_reports_status_check
      CHECK (status IN ('open', 'held', 'warned', 'removed', 'dismissed'));
  END IF;
END $$;
ALTER TABLE subscription_plans
  ADD COLUMN IF NOT EXISTS description TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS is_popular  BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS trial_days  INTEGER NOT NULL DEFAULT 0
    CHECK (trial_days >= 0);
UPDATE subscription_plans
SET description = 'Unlimited music, HD replays, and 15% off live event passes.',
    is_popular = true
WHERE code = 'plus_monthly' AND description = '';
INSERT INTO platform_settings (key, value_json) VALUES
  ('gifting_enabled', 'false'::jsonb),
  ('keyword_auto_hold', 'true'::jsonb),
  ('moderation_keywords', '[]'::jsonb)
ON CONFLICT (key) DO NOTHING;
CREATE INDEX IF NOT EXISTS idx_moderation_status_created
  ON moderation_reports (status, created_at ASC);
CREATE INDEX IF NOT EXISTS idx_media_rights_status
  ON media_assets (media_type, rights_status, created_at DESC);

-- from 012_newsletter.sql
CREATE INDEX IF NOT EXISTS idx_newsletter_subscribers_active
  ON newsletter_subscribers (subscribed_at DESC)
  WHERE unsubscribed_at IS NULL;

-- from 013_wallet_history_bundles.sql
INSERT INTO coin_bundles (code, coin_amount, bonus_coins, price_ngn, price_usd, price_gbp, is_popular, is_active)
VALUES
  ('coins_100',   100,   0,    50000,   99,   79,   false, true),
  ('coins_500',   500,   50,   225000,  449,  349,  false, true),
  ('coins_1200',  1200,  200,  500000,  999,  799,  true,  true),
  ('coins_3000',  3000,  400,  1200000, 2299, 1849, false, true),
  ('coins_7500',  7500,  1200, 2850000, 5499, 4399, false, true),
  ('coins_15000', 15000, 3000, 5500000, 9999, 7999, false, true)
ON CONFLICT (code) DO NOTHING;
CREATE INDEX IF NOT EXISTS coin_ledger_user_created_idx
  ON coin_ledger (user_id, created_at DESC);

-- from 015_journey678_second_pass.sql
ALTER TABLE live_rooms
  ADD COLUMN IF NOT EXISTS cover_url TEXT,
  ADD COLUMN IF NOT EXISTS allow_shares BOOLEAN NOT NULL DEFAULT true;

-- 4. Verification: should list creator_profiles columns; kind/activity/
-- live_room_id correctly absent (computed by the backend query).
SELECT column_name, data_type
FROM information_schema.columns
WHERE table_schema = 'public' AND table_name = 'creator_profiles'
ORDER BY ordinal_position;

