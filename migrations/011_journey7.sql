-- Naija Stream Journey 7 (Admin Console) migration (idempotent).
-- Run AFTER migrations/001_full_schema.sql .. 010_journey6.sql.
-- (009 is Journey 5 and 010 is Journey 6, so Admin lands on 011.)
--
-- What this adds:
--   * media_assets.rights_status — the Music Catalog "Rights Review"
--     state. Existing rows default to 'approved' (they are already
--     published); an admin can move a track/video to 'pending' or
--     'rejected' from the console and approve it back.
--   * moderation_reports.status 'held' — Content Moderation
--     "Hold for Review" now really holds the report in the queue
--     instead of resolving it as 'warned'.
--   * subscription_plans.description / is_popular / trial_days — the
--     Subscription Management tier cards (designed description copy,
--     "Popular" badge, trial window) and Create/Edit Tier.
--   * platform_settings seeds for the designed Platform Settings rows
--     and the global keyword filter. Paystack/Flutterwave gateway
--     switches stay env-controlled (PAYSTACK_ENABLED /
--     FLUTTERWAVE_ENABLED) and are reported read-only by the API;
--     they are deliberately NOT seeded here.
-- Safe to re-run.

CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- Music/video rights review.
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

-- Moderation hold state.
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

-- Subscription tier card fields.
ALTER TABLE subscription_plans
  ADD COLUMN IF NOT EXISTS description TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS is_popular  BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS trial_days  INTEGER NOT NULL DEFAULT 0
    CHECK (trial_days >= 0);

-- Designed Plus card copy, only where no description was written yet.
UPDATE subscription_plans
SET description = 'Unlimited music, HD replays, and 15% off live event passes.',
    is_popular = true
WHERE code = 'plus_monthly' AND description = '';

-- Platform Settings + keyword filter seeds (existing values untouched).
INSERT INTO platform_settings (key, value_json) VALUES
  ('gifting_enabled', 'false'::jsonb),
  ('keyword_auto_hold', 'true'::jsonb),
  ('moderation_keywords', '[]'::jsonb)
ON CONFLICT (key) DO NOTHING;

CREATE INDEX IF NOT EXISTS idx_moderation_status_created
  ON moderation_reports (status, created_at ASC);
CREATE INDEX IF NOT EXISTS idx_media_rights_status
  ON media_assets (media_type, rights_status, created_at DESC);
