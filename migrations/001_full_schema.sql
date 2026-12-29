-- ============================================================================
-- Naija Stream — FULL database schema (single file, run once)
-- ============================================================================
-- Run order (this file already follows it — just run the whole file once):
--   1. Extensions
--   2. Base schema (identity, events/live rooms, payments/wallet/gifts,
--      music/VOD/library, notifications/moderation/settings/audit, indexes)
--   3. 2026 schema extensions (waitlists, targeting, policy acceptances,
--      moderation controls, public forum, event ads, bookmarks, indexes)
--   4. Completion migration (guest magic tokens, share counters,
--      Cloudflare identifiers, payout note, full-text search, chat index)
--
-- Target: fresh Supabase/Postgres database. Safe to re-run: tables, indexes
-- and added columns use IF NOT EXISTS; the one named foreign-key constraint
-- is added inside a DO block that skips it if it already exists.
-- Money is integer minor units. Timestamps are TIMESTAMPTZ (UTC).
-- ============================================================================

CREATE EXTENSION IF NOT EXISTS pgcrypto;
CREATE EXTENSION IF NOT EXISTS citext;

-- ============================================================================
-- 1. IDENTITY, SESSIONS & CREATOR PROFILES
-- ============================================================================

CREATE TABLE IF NOT EXISTS users (
  id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  email               CITEXT UNIQUE NOT NULL,
  password_hash       TEXT, -- Argon2id; NULL for OAuth-only accounts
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
  category            TEXT NOT NULL, -- 'Afrobeats','Comedy','Sports','Gospel','Fashion','Talk'
  bio                 TEXT,
  banner_url          TEXT,
  verified_badge      BOOLEAN NOT NULL DEFAULT false,
  kyc_status          TEXT NOT NULL DEFAULT 'pending'
                      CHECK (kyc_status IN ('pending','under_review','approved','rejected')),
  kyc_doc_url_enc     BYTEA, -- KMS-encrypted object key
  kyc_rejection_reason TEXT,
  payout_bank_code    TEXT,
  payout_bank_name    TEXT,
  payout_nuban_enc    BYTEA, -- KMS-encrypted 10-digit NUBAN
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

-- ============================================================================
-- 2. SCHEDULED PPV EVENTS, TICKET TIERS & LIVE ROOMS
-- ============================================================================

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
  name        TEXT NOT NULL, -- 'Standard Access', 'VIP Backstage'
  price_ngn   INTEGER NOT NULL CHECK (price_ngn >= 0), -- kobo
  price_usd   INTEGER NOT NULL CHECK (price_usd >= 0), -- cents
  price_gbp   INTEGER NOT NULL CHECK (price_gbp >= 0), -- pence
  perks_json  JSONB NOT NULL DEFAULT '[]',
  sort_order  SMALLINT NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS live_rooms (
  id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  creator_id          UUID NOT NULL REFERENCES users(id),
  event_id            UUID REFERENCES events(id) ON DELETE SET NULL, -- NULL for spontaneous creator live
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
  recording_asset_id  UUID, -- FK added after media_assets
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

-- ============================================================================
-- 3. CATALOG SKUS, PAYMENTS, PASSES, SUBSCRIPTIONS & COIN WALLET
-- ============================================================================

CREATE TABLE IF NOT EXISTS subscription_plans (
  code            TEXT PRIMARY KEY, -- 'plus_monthly', 'plus_annual'
  name            TEXT NOT NULL,
  billing_period  TEXT NOT NULL CHECK (billing_period IN ('monthly','annual')),
  price_ngn       INTEGER NOT NULL, -- kobo
  price_usd       INTEGER NOT NULL, -- cents
  price_gbp       INTEGER NOT NULL, -- pence
  max_streams     SMALLINT NOT NULL DEFAULT 2,
  features_json   JSONB NOT NULL DEFAULT '[]',
  is_active       BOOLEAN NOT NULL DEFAULT true
);

CREATE TABLE IF NOT EXISTS coin_bundles (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  code        TEXT UNIQUE NOT NULL, -- 'coins_500', 'coins_1250', 'coins_5000'
  coin_amount INTEGER NOT NULL CHECK (coin_amount > 0),
  bonus_coins INTEGER NOT NULL DEFAULT 0 CHECK (bonus_coins >= 0),
  price_ngn   INTEGER NOT NULL,
  price_usd   INTEGER NOT NULL,
  price_gbp   INTEGER NOT NULL,
  is_popular  BOOLEAN NOT NULL DEFAULT false,
  is_active   BOOLEAN NOT NULL DEFAULT true
);

CREATE TABLE IF NOT EXISTS gift_catalog (
  code        TEXT PRIMARY KEY, -- 'heart','rose','star','fire','diamond','crown','rocket','gold'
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
  target_id       TEXT NOT NULL, -- UUID or plan_code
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
  coin_cost           INTEGER NOT NULL CHECK (coin_cost > 0), -- unit coin cost
  total_coins         INTEGER NOT NULL CHECK (total_coins > 0), -- coin_cost * quantity
  creator_share_bps   SMALLINT NOT NULL DEFAULT 8000, -- 80.00% creator payout split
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

-- ============================================================================
-- 4. MUSIC, ALBUMS, VOD, PLAYLISTS, LIBRARY & OFFLINE DOWNLOADS
-- ============================================================================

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

-- ============================================================================
-- 5. NOTIFICATIONS, MODERATION, PLATFORM SETTINGS & AUDIT LOGS
-- ============================================================================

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
  key         TEXT PRIMARY KEY, -- 'paystack_enabled','flutterwave_enabled','gifting_enabled','ppv_commission_bps'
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

-- ============================================================================
-- 6. PERFORMANCE INDEXES
-- ============================================================================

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

-- ============================================================================
-- 7. 2026 SCHEMA EXTENSIONS
-- (Waitlists, Targeting, Moderation, Public Forum, Ads, Stream Wallet)
-- ============================================================================

-- Waiting-list ranking & redirect-link share tracking
CREATE TABLE IF NOT EXISTS event_waitlists (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  event_id    UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
  user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (event_id, user_id)
);

-- Live Room Demographic Targeting, Private Viewer Cap & Interaction Toggles
ALTER TABLE live_rooms
  ADD COLUMN IF NOT EXISTS event_details   TEXT,
  ADD COLUMN IF NOT EXISTS target_country  TEXT,
  ADD COLUMN IF NOT EXISTS target_state    TEXT,
  ADD COLUMN IF NOT EXISTS max_viewer_cap  INTEGER CHECK (max_viewer_cap IS NULL OR max_viewer_cap > 0),
  ADD COLUMN IF NOT EXISTS allow_comments  BOOLEAN NOT NULL DEFAULT true,
  ADD COLUMN IF NOT EXISTS allow_shares    BOOLEAN NOT NULL DEFAULT true;

-- Creator Profile Organizational Studio Support
ALTER TABLE creator_profiles
  ADD COLUMN IF NOT EXISTS studio_type TEXT NOT NULL DEFAULT 'individual'
  CHECK (studio_type IN ('individual', 'organization'));

-- Viewer Anti-Restreaming & Redirect-Only Policy Acceptance
CREATE TABLE IF NOT EXISTS policy_acceptances (
  id           UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id      UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  room_id      UUID NOT NULL REFERENCES live_rooms(id) ON DELETE CASCADE,
  policy_ver   TEXT NOT NULL DEFAULT 'v2026.1',
  accepted_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (user_id, room_id, policy_ver)
);

-- Creator Moderation Controls: Blocked Users & Keyword Sensitivity Filter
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

-- Public Forum Microblogging (Admin Topics, Gist, Politics)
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

-- Event Ad Campaigns (Advertise Event with Streaming Details)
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

-- Denormalized Waiting-List Counter for Fast Descending Home Ranking
ALTER TABLE events
  ADD COLUMN IF NOT EXISTS waitlist_count INTEGER NOT NULL DEFAULT 0 CHECK (waitlist_count >= 0);

-- Cross-Entity User Bookmarks (Live Rooms, Events, Videos, Tracks, Forum Posts)
CREATE TABLE IF NOT EXISTS user_bookmarks (
  id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  target_type TEXT NOT NULL CHECK (target_type IN ('event','live_room','media_asset','forum_post')),
  target_id   UUID NOT NULL,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (user_id, target_type, target_id)
);

-- 2026 Extension Performance Indexes
CREATE INDEX IF NOT EXISTS idx_events_waitlist_desc      ON events (status, waitlist_count DESC, starts_at ASC);
CREATE INDEX IF NOT EXISTS idx_event_waitlists_event     ON event_waitlists (event_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_live_chat_pinned          ON live_chat_messages (room_id, created_at DESC) WHERE is_pinned = true AND deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_media_charts_plays        ON media_assets (media_type, play_count DESC) WHERE transcode_status = 'published';
CREATE INDEX IF NOT EXISTS idx_media_charts_downloads    ON media_assets (download_count DESC) WHERE transcode_status = 'published';
CREATE INDEX IF NOT EXISTS idx_forum_posts_topic_created ON forum_posts (topic, is_pinned DESC, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_user_bookmarks_user       ON user_bookmarks (user_id, target_type, created_at DESC);

-- ============================================================================
-- 8. COMPLETION MIGRATION (002_completion.sql)
-- ============================================================================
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
