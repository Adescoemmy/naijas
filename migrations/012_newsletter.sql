-- Naija Stream Journey 1 second-pass migration (idempotent).
-- Run AFTER migrations/001_full_schema.sql .. 011_journey7.sql.
--
-- Landing "Never miss a live drop" newsletter banner signups
-- (POST /newsletter/subscribe). One row per email; re-subscribing
-- clears unsubscribed_at. Safe to re-run.

CREATE EXTENSION IF NOT EXISTS pgcrypto;

CREATE TABLE IF NOT EXISTS newsletter_subscribers (
  id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  email           TEXT NOT NULL UNIQUE CHECK (email = lower(email) AND position('@' in email) > 1),
  source          TEXT NOT NULL DEFAULT 'landing',
  subscribed_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  unsubscribed_at TIMESTAMPTZ,
  updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_newsletter_subscribers_active
  ON newsletter_subscribers (subscribed_at DESC)
  WHERE unsubscribed_at IS NULL;
