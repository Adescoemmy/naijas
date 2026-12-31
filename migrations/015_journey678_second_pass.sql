-- Naija Stream Journeys 6/7/8 second-pass migration (idempotent).
-- Run AFTER migrations/001..013 (012/013 belong to other journeys;
-- 014 is reserved by other in-flight work).
--
-- What this adds:
--   * live_rooms.cover_url — Mobile Go Live "Change Cover" / broadcast
--     poster for spontaneous creator rooms (event rooms already fall
--     back to events.poster_url). Stores the uploaded object key or
--     display URL, same convention as migration 007 image columns.
--   * live_rooms.allow_shares — Go Live Setup "Allow Shares" toggle.
--     allow_gifts (001) and allow_comments (001/008) already exist;
--     room creation now writes all three from the setup form.
--   * gifting_enabled = true — migration 011 seeded it false as
--     "future scope", but coin gifting is live in the product and the
--     toggle was never enforced, so the honest current state is ON.
--     The gift endpoint now checks this setting; an admin turning it
--     off in Platform Settings really stops new gifts. Only the
--     seeded false is flipped — run this once, then the admin's
--     setting is authoritative.
-- Safe to re-run (the UPDATE only touches the seeded false value;
-- if an admin deliberately turned gifting off after this migration
-- first ran, do not re-run this file).

CREATE EXTENSION IF NOT EXISTS pgcrypto;

ALTER TABLE live_rooms
  ADD COLUMN IF NOT EXISTS cover_url TEXT,
  ADD COLUMN IF NOT EXISTS allow_shares BOOLEAN NOT NULL DEFAULT true;

INSERT INTO platform_settings (key, value_json)
VALUES ('gifting_enabled', 'true'::jsonb)
ON CONFLICT (key) DO UPDATE
  SET value_json = 'true'::jsonb
  WHERE platform_settings.value_json = 'false'::jsonb;
