-- Naija Stream Journey 6 (Creator Studio) migration (idempotent).
-- Run AFTER migrations/001..009, before restarting the backend with
-- this code. Most code paths degrade gracefully before this runs
-- (profile/application reads, content list, event create); the new
-- writes (application city/social/payout, profile links/location,
-- content language + draft/rejected status, event launch mode +
-- idempotent create) need it and answer with a clear error until then.

CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- Creator application + profile & brand: base city and social link are
-- their own fields (they used to be appended into bio), supported
-- links persist as [{platform,url}], and payout destination columns
-- payout.go already reads finally exist.
ALTER TABLE creator_profiles
  ADD COLUMN IF NOT EXISTS base_city TEXT,
  ADD COLUMN IF NOT EXISTS social_url TEXT,
  ADD COLUMN IF NOT EXISTS social_links JSONB NOT NULL DEFAULT '[]'::jsonb,
  ADD COLUMN IF NOT EXISTS payout_gateway TEXT,
  ADD COLUMN IF NOT EXISTS payout_account_number TEXT,
  ADD COLUMN IF NOT EXISTS payout_account_name TEXT;

-- Upload Content: release language. Manage Content: a real draft
-- state (was folded into 'uploading') and an admin 'rejected' state
-- (was shown as Draft).
ALTER TABLE media_assets
  ADD COLUMN IF NOT EXISTS language TEXT;
ALTER TABLE media_assets DROP CONSTRAINT IF EXISTS media_assets_transcode_status_check;
ALTER TABLE media_assets ADD CONSTRAINT media_assets_transcode_status_check
  CHECK (transcode_status IN ('uploading','processing','published','failed','draft','rejected'));

-- Create Event: launch mode is sent by the studio form and stored;
-- client_request_id makes create retry-safe (same creator + same key
-- returns the event already created instead of a duplicate).
ALTER TABLE events
  ADD COLUMN IF NOT EXISTS launch_mode TEXT
    CHECK (launch_mode IS NULL OR launch_mode IN ('schedule','live')),
  ADD COLUMN IF NOT EXISTS client_request_id TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS idx_events_creator_client_request
  ON events (creator_id, client_request_id)
  WHERE client_request_id IS NOT NULL;
