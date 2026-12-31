-- Naija Stream Journey 5 migration (idempotent).
-- Run AFTER migrations/001_full_schema.sql .. 008_journey2.sql.
-- Subscription checkout billing email persistence, preferences
-- convergence (privacy/notification/captions/phone/account-type live
-- in users.preferences JSONB), and the designed Plus plans when the
-- catalog is empty. Safe to re-run.

CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- Billing email typed at subscription checkout (receipts address);
-- the payment code falls back to gateway_payload before this runs.
ALTER TABLE transactions ADD COLUMN IF NOT EXISTS billing_email TEXT;

-- Preferences JSONB (005) re-asserted so settings saves converge on a
-- database that skipped a migration.
ALTER TABLE users ADD COLUMN IF NOT EXISTS preferences JSONB NOT NULL DEFAULT '{}'::jsonb;

-- Designed plans: Premium monthly ₦2,500, annual ₦24,000 (-20%).
-- Only inserted when absent; existing catalog prices are untouched.
INSERT INTO subscription_plans (code, name, billing_period, price_ngn, price_usd, price_gbp, max_streams, features_json, is_active)
VALUES
  ('plus_monthly', 'Naija Stream Plus', 'monthly', 250000, 0, 0, 2,
   '["Access premium events","Watch restricted content","Access premium music","Offline downloads where licensed","Exclusive creator experiences"]'::jsonb, true),
  ('plus_annual', 'Naija Stream Plus', 'annual', 2400000, 0, 0, 2,
   '["Access premium events","Watch restricted content","Access premium music","Offline downloads where licensed","Exclusive creator experiences"]'::jsonb, true)
ON CONFLICT (code) DO NOTHING;

-- Creator kind/activity lookups on followed/search cards.
CREATE INDEX IF NOT EXISTS idx_media_creator_type_status
  ON media_assets (creator_id, media_type, transcode_status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_albums_creator_created
  ON albums (creator_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_live_rooms_creator_live
  ON live_rooms (creator_id, status, audience);
