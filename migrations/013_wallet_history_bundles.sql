-- 013: Coin Wallet & Recharge (Journey 3 step 4 / Journey 8 step 10).
--
-- 1. Seed the designed Stream Wallet packages. No migration seeded
--    coin_bundles before this, so a fresh database served an empty
--    bundle list and the wallet screens could only show their
--    "No coin packages yet" empty state. Prices are minor units
--    (kobo/cents/pence), matching payment.CoinBundle.PriceFor and the
--    frontend normalizeBundle() /100 conversion. Amounts, bonuses and
--    prices are the desktop design's six packages (CoinWalletRecharge);
--    the mobile design shows a different four-package set, but there
--    is one purchasable catalogue, so mobile renders these same rows.
--    ON CONFLICT DO NOTHING: never overwrite prices an operator has
--    already set in a live database.
INSERT INTO coin_bundles (code, coin_amount, bonus_coins, price_ngn, price_usd, price_gbp, is_popular, is_active)
VALUES
  ('coins_100',   100,   0,    50000,   99,   79,   false, true),
  ('coins_500',   500,   50,   225000,  449,  349,  false, true),
  ('coins_1200',  1200,  200,  500000,  999,  799,  true,  true),
  ('coins_3000',  3000,  400,  1200000, 2299, 1849, false, true),
  ('coins_7500',  7500,  1200, 2850000, 5499, 4399, false, true),
  ('coins_15000', 15000, 3000, 5500000, 9999, 7999, false, true)
ON CONFLICT (code) DO NOTHING;

-- 2. Wallet history (mobile "Recent Activity") reads the caller's
--    ledger newest-first; index that access path.
CREATE INDEX IF NOT EXISTS coin_ledger_user_created_idx
  ON coin_ledger (user_id, created_at DESC);
