-- 017: creator management of past live events / go-live broadcasts.
-- Archive hides a broadcast from public surfaces (replay off) while
-- keeping it in the creator's management list; delete is soft so
-- chat, gift and coin-ledger history stays intact.
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS archived_at TIMESTAMPTZ;
ALTER TABLE live_rooms ADD COLUMN IF NOT EXISTS deleted_at  TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS idx_live_rooms_creator_managed
  ON live_rooms (creator_id, created_at DESC)
  WHERE deleted_at IS NULL;
