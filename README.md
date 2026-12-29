# Naija Stream — Backend (Go)

All routes under `/api/v1`, matching `BACKEND_REQUIREMENTS.md`'s exact paths
wherever built. This pass added almost everything that was missing — see
"What's still not built" below for the honest remainder.

## Modules

- **Auth** — register, verify-email, login, refresh (rotation + theft
  detection), forgot/reset password, logout, `GET`/`PATCH /me`
- **Events & Ticketing** — listing, detail, waitlist join/leave,
  `GET /me/events`, creator event/tier creation (KYC-gated), Paystack/
  Flutterwave checkout + webhooks
- **Coin Wallet & Gifting** — ledger-backed wallet, coin bundle purchase,
  send-gift flow
- **Subscriptions** (new) — plan listing, checkout via the same
  `/checkout/sessions` endpoint (`purpose: "subscription"`), cancel
  (sets `cancel_at_period_end`, stays active till period end). Wired into
  the playback entitlement check as an alternative to owning an event pass.
- **Live rooms** — create/go-live/end, soft-delete a chat comment
  (creator-only)
- **Stream playback/entitlement** — pass OR active-subscription OR
  free-event check, in-memory 45s concurrent-stream lock, heartbeat, like
- **Creator Studio** (new) — `POST /creator/apply` (the missing piece from
  last pass — this is what actually lets someone become a pending
  creator), dashboard/analytics (same minimal stats for now), payout
  *requests* (bookkeeping only, no real transfer API call), blocked-users,
  moderation-keywords (full replace)
- **Discovery** (new) — home feed, weekly charts (4 categories per spec),
  search (ILIKE across events/creators/media — functional, not a real
  search index), creator list/detail/follow/unfollow, share-redirect links
- **Music/VOD/Library** (new) — music listing, album detail, playlists
  (create + full track-list replace), watch progress, saved tracks
  (toggle), library view, history (list + clear), offline download
  licenses (subscription-gated)
- **Forum** (new) — list/create posts by topic, replies
- **Notifications** (new) — list, mark read (one/many/all), push token registration
- **Bookmarks** (new) — list, add, remove (cross-entity)
- **Reports** (new) — file a moderation report
- **Admin Console** (new) — two-step MFA login (reusing the schema's
  `admin_mfa` OTP purpose), overview stats, user list/role/suspend,
  creator application review (approve/reject), forced stream termination,
  moderation report list/resolve, transaction export + refund
  (bookkeeping-only, see caveat below), platform settings get/patch — all
  writes logged to `audit_logs`
- **CORS** — exact origins only (`FRONTEND_BASE_URL` + localhost dev +
  `CORS_ALLOWED_ORIGINS`), credentials allowed, no wildcards

### Structured error codes

`SESSION_EXPIRED`, `NO_PASS`, `STREAM_LOCKED`, `INSUFFICIENT_COINS`,
`CREATOR_REQUIRED`, and now `SUBSCRIPTION_REQUIRED` (offline downloads).
Everything else is a bare `{"error": "..."}`.

## What's still NOT built

Being explicit, same as last time:

- **Google OAuth** (`POST /auth/oauth/google`) — needs real client
  credentials and the OAuth2 flow wired in; deliberately deferred rather
  than rushed
- **WebSocket channels** (`/ws`, all three: `room:{id}`, `user:{id}`,
  `studio:{id}`) — gifting, chat, likes, wallet updates are all plain REST
  right now with no real-time push. This needs a `gorilla/websocket` hub
  and is structurally different work, not an extension of REST handlers.
- **Signed/expiring playback URLs** — both the live-stream and on-demand
  media playback endpoints return raw, unsigned URLs. Real signing depends
  on whichever CDN/stream provider you land on (Cloudflare Stream vs Mux
  sign differently). Treat this as a real piracy gap, not cosmetic.
- **`POST /creator/uploads/presign`** and **`POST /creator/live/rotate-key`**
  — both depend on the chosen storage (S3/R2) and stream provider's SDKs,
  which haven't been wired in at all
- **Real gateway refund calls** — `POST /admin/transactions/:id/refund`
  only flips the ledger status; it does not call Paystack's or
  Flutterwave's refund API. Money doesn't actually move back without that.
- **Real payout transfers** — same caveat for `POST /creator/payouts`:
  logs a request, doesn't move money
- **CSV/file export** — `GET /admin/transactions/export` returns JSON;
  turning that into an actual downloadable file is a small addition, not done
- **Proper creator analytics** — `GET /creator/analytics` currently just
  returns the same basic stats as the dashboard; no time-series data
- **Real search ranking** — `GET /search` is simple ILIKE matching across
  three tables, not a proper search index

## Known risk areas worth your attention

- **In-memory stream lock is single-instance only** — documented in
  `internal/streamlock/hub.go`
- **Playback URLs unsigned** — see above, this is the top piracy-relevant gap
- **No `go build` verification** — still no Go toolchain in this chat
  environment. This pass added ~30 new files across 15 new packages; run
  `go mod tidy && go build ./...` and paste back anything that doesn't compile.

## Setup

Same as before: copy `.env.example` to `.env` **in this folder**
(`naija-stream-auth`), fill in your Supabase pooled connection string,
JWT secret, Paystack/Flutterwave test keys, and SMTP credentials; run the
full schema (including the 2026 extension block) against your database;
then run the server **from this folder**. The backend loads `.env`
automatically at startup (working directory first, then next to the
executable, then parent folders) and logs
`config: loaded environment from <path>`; real environment variables take
precedence over `.env` values. If `DATABASE_URL` is missing or still a
placeholder, startup fails immediately naming `DATABASE_URL` instead of
trying `host=localhost`:

```bash
go mod tidy
go run ./cmd/server
```

## Payment gateway switches

`PAYSTACK_ENABLED` and `FLUTTERWAVE_ENABLED` turn each gateway on/off.
Unset means: enabled only when its secret key is present and not a
placeholder. Explicit `false` disables it even with a real key — checkout,
coin recharge, subscription and guest checkout selecting it return
`400 GATEWAY_DISABLED`, its webhook returns `501 GATEWAY_DISABLED`, and
`GET /api/v1/payments/gateways` (plus admin settings) reports
`paystack_enabled` / `flutterwave_enabled` so the frontend can hide it.

Paystack-only `.env`:

```text
PAYSTACK_ENABLED=true
PAYSTACK_SECRET_KEY=sk_test_your_real_key
FLUTTERWAVE_ENABLED=false
FLUTTERWAVE_SECRET_KEY=
FLUTTERWAVE_SECRET_HASH=
```

No Flutterwave webhook or keys are needed in that setup, and the backend
starts fine with the Flutterwave values empty.

## Paystack popup checkout + verify

Every checkout (`POST /api/v1/checkout/sessions` for event pass and
subscription, `POST /api/v1/stream-wallet/recharge` for coins,
`POST /api/v1/guest/checkout`) returns the same shape:

```json
{
  "checkout_url": "https://checkout.paystack.com/…",
  "authorization_url": "https://checkout.paystack.com/…",
  "access_code": "…",
  "reference": "<tx_ref>",
  "tx_ref": "<tx_ref>",
  "gateway": "paystack",
  "payment_method": "card",
  "expires_at": "2026-…"
}
```

For Paystack the frontend opens the popup with
`PaystackPop.resumeTransaction(access_code)`; `authorization_url` /
`checkout_url` is the hosted-page fallback (`callback_url` is still sent
to Paystack for the bank/USSD redirect return). Flutterwave has no popup
access code: `access_code` is `""` and the frontend redirects to
`checkout_url`. Guest checkout adds `guest_email` and `event_id`.

On popup success the frontend confirms with
`GET|POST /api/v1/payments/verify?reference=<tx_ref>` (POST also accepts
a `{"reference": "…"}` body). It re-queries Paystack and fulfils through
the same claim-guarded path as the webhook, so repeat calls and
verify/webhook races fulfil exactly once; the signed webhook remains
the source of truth for payments nobody returns to confirm. Response:
`{tx_ref, reference, status, gateway, gateway_status, purpose,
currency, amount_minor, payment_method, expires_at, expires_in_seconds}`
where `status` is the ledger status (`pending|succeeded|failed|expired|
refunded`) and `gateway_status` is Paystack's own word (`success`,
`ongoing`, `abandoned`, …; omitted when answered from the ledger). A
non-success gateway status leaves the transaction `pending`, never
`failed`. Auth: send the buyer's Bearer token for signed-in purchases
(401 without it, 404 for another user's reference); guest purchases
verify by reference alone. `GET /api/v1/checkout/sessions/{tx_ref}`
still polls the ledger status only, with no gateway re-query.

## Security

Rate limiting (auth per IP+email, general API per IP, admin stricter;
in-memory/single-instance), security headers + HSTS gating, exact-origin
CORS, 1 MiB body cap, strict JSON, password policy (min 10 + common-
password deny list, register/reset only), atomic OTP lockout/single-use,
refresh-token rotation with reuse detection, audit logging for logins/
resets/admin mutations, Paystack webhook HMAC verification. Defaults are
safe for local dev; every knob is in `.env.example` under "Security
hardening", and the full existed-vs-added audit is in `STATUS.md`
("Security hardening"). No migration is needed for this pass.

## Deployment (Render backend + Vercel frontend)

Backend deploys on Render from the included `Dockerfile` +
`render.yaml` blueprint (health check `GET /healthz`, which pings the
database). Frontend deploys on Vercel with
`NEXT_PUBLIC_API_BASE_URL=https://<backend>.onrender.com/api/v1`.
Because the frontend is cross-site, production backend env needs
`COOKIE_SAMESITE=None`, `COOKIE_SECURE=true`,
`FRONTEND_BASE_URL`/`CORS_ALLOWED_ORIGINS` set to the Vercel domain,
and `TRUST_PROXY=true`. Paystack webhook URL:
`https://<backend>.onrender.com/api/v1/webhooks/paystack`.
Full step-by-step: `RENDER-DEPLOYMENT.md` in the project files.
