# Naija Stream Backend — Completion Notes

## Audit findings (before this pass)
- The shared zip did **not build**: no `go.sum`, and an import cycle
  (`middleware` → `creator` → `middleware`). Both fixed (middleware now
  depends on a small `CreatorChecker` interface).
- No SQL schema/migrations in the zip. Base schema is the
  `DATABASE_SCHEMA.md` DDL Emmanuel shared; run that first, then
  `migrations/002_completion.sql` (idempotent).
- Status doc claims were otherwise accurate for the code present.

## Implemented in this pass
1. **Chat + policy gate** — `POST/GET /live-rooms/{id}/chat` (All/Top modes),
   `POST /live-rooms/{id}/policy-accept`, keyword-filter enforcement,
   blocked-user + comments-disabled gates, owner pin/unpin.
2. **WebSocket hub** — `GET /api/v1/ws?token=&room=&studio=` (or first-message
   auth), channels `room:`/`user:`/`studio:`, broadcasts: `chat.message`,
   `chat.delete`, `chat.pin`, `gift.sent`, `stream.likes`, `viewer.count`,
   `stream.ended`, `wallet.updated`, `payment.status_changed`, `toast.push`.
   Studio ingest events are broadcast-ready via the hub (no ingest server yet).
3. **Google OAuth** — `POST /auth/oauth/google` with `{id_token}` or `{code}`,
   account linking/creation, tokens like Login. 501 until configured.
4. **Guest mode** — optional-auth public reads, `POST /guest/checkout`,
   magic watch link emailed on webhook success, `GET /guest/watch?token=`.
5. **Signed playback + replay** — Cloudflare Stream RS256 signed JWT when
   configured, HMAC-signed URL fallback (`PLAYBACK_SIGNING_SECRET`),
   replay path for ended/`replay_available` events with expiry.
6. **Uploads + stream key** — `POST /creator/uploads/presign` (S3/R2 SigV4,
   stdlib), `POST /creator/live/rotate-key`, Cloudflare live-input creation
   in go-live setup when configured (RTMPS ingest + playback stored).
7. **Payment methods** — `payment_method` card/bank_transfer/ussd/
   mobile_wallet end-to-end (gateway channels, recorded, bank-transfer
   15-minute expiry + countdown in session response).
8. **Ad campaigns** — POST/GET/PATCH `/creator/events/{id}/ad-campaigns`
   against the real schema columns.
9. **Refunds** — real Paystack/Flutterwave refund API first, DB flip after.
10. **Payouts** — Paystack/Flutterwave transfer clients; attempts transfer
    when bank details + gateway configured, else `pending` manual review.
11. **CSV export** (`?format=csv`), **real creator analytics** (daily series
    7/30/90d), **FTS search ranking** with ILIKE fallback.
12. **Refresh cookie** — HttpOnly cookie set alongside body token, refresh/
    logout accept cookie, SameSite/Secure from env. Share counts now bump
    for events/media/rooms/forum.
13. **Migration** `migrations/002_completion.sql`, `.env.example` completed.
14. **Tests** — hub, keyword filter, OAuth linking, magic token, playback
    signing (HMAC + Cloudflare JWT), SigV4 presign, payment methods, CSV,
    analytics range. `gofmt`, `go vet ./...`, `go test ./...`,
    `go build ./...` all pass (Go 1.23.4).

## Config Emmanuel must supply (provider accounts)
Set in `.env` (see `.env.example`); features return a clear
"not configured" error until then:
- **Google**: `GOOGLE_CLIENT_ID/SECRET/REDIRECT_URL` (Google Cloud console
  OAuth client; redirect URI must match exactly).
- **Cloudflare Stream**: `CLOUDFLARE_ACCOUNT_ID/API_TOKEN`,
  `CLOUDFLARE_CUSTOMER_SUBDOMAIN`, signing key id + PEM (Stream → Settings
  → Signing keys) for signed playback + live inputs.
- **Storage (R2/S3)**: `STORAGE_ENDPOINT/REGION/BUCKET/ACCESS_KEY/
  SECRET_KEY/PUBLIC_BASE` for creator uploads.
- **Paystack/Flutterwave**: secret keys (+ Flutterwave webhook hash);
  transfers also need funded balance + transfers enabled on the account;
  payout bank details are KMS-encrypted in schema (`payout_nuban_enc`) —
  automated payout needs that decryption wired, otherwise manual review.
- **SMTP**: host/user/password/from for OTP + magic-link email.
- **Secrets**: `JWT_SECRET`, `PLAYBACK_SIGNING_SECRET` (long random).
- `FRONTEND_BASE_URL`, `COOKIE_SAMESITE=None` + `COOKIE_SECURE=true` if
  frontend and API are on different domains (Vercel + Fly/Render).

## Run / migrate / test
```bash
psql "$DATABASE_URL" -f schema.sql            # base DDL from DATABASE_SCHEMA.md
psql "$DATABASE_URL" -f migrations/002_completion.sql
cp .env.example .env   # fill values
go run ./cmd/server    # :8080, routes under /api/v1, WS at /api/v1/ws
go test ./... && go vet ./...
```

## Still blocked on accounts/decisions (not code)
- Real ingest/transcode only happens once Cloudflare Stream is configured;
  until then `playback_hls_url` is whatever URL is stored (signed if secret set).
- Automated creator payouts need gateway transfers enabled + KMS decryption
  of bank details; manual-review fallback is in place.
- Single-instance in-memory hub/stream-lock: scale-out needs Redis pub/sub.
- Webhook amount-vs-transaction verification was pre-existing and untouched.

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

## FE-integration pass (2026-12-27)

Run `migrations/003_fe_integration.sql` after 001/002 (live_rooms.replay_on,
refresh_tokens.mfa, live_room_likes). Room list/detail and broadcast queries
need it; admin login/refresh degrade gracefully without it.

- **User view**: login/verify/OAuth/refresh/GetMe/PATCH-me/admin-login user
  objects now include `kyc_status` ("none" if never applied),
  `preferred_currency`, `wallet_balance` (coins).
- **Auth**: `POST /auth/resend-verification {email}` — generic message,
  resends OTP only if unverified.
- **Admin**: login mints `mfa=true` claim + sets the same HttpOnly refresh
  cookie as auth (24h); all `/admin/*` require the claim (a plain
  `/auth/login` token for an admin account gets 403 `MFA_REQUIRED`);
  refresh preserves MFA via `refresh_tokens.mfa`. Refund, settings
  (GET+PATCH) and PATCH user are finance_admin/super_admin only;
  moderation resolve is moderator+. New bare-array lists:
  `GET /admin/creators` (pending first, user fields), `/admin/streams`,
  `/admin/events`, `/admin/music`, `/admin/videos`, `/admin/subscriptions`.
  Admin user rows add `suspended`, `suspended_at`, `email_verified`.
- **Payments**: `GET /payments/{gateway}/callback` 302-redirects to
  `FRONTEND_BASE_URL/payment-status/{tx_ref}` (reference/tx_ref/txref/
  trxref). Checkout callback URLs now include `/api/v1`.
- **Live rooms**: `GET /live-rooms` `{items, featured}` and
  `GET /live-rooms/{id}` (OptionalAuth) with host_name/handle/avatar,
  poster_url/image, policy_accepted, liked, bookmarked, stage totals;
  raw HLS URL is stripped on public views. Event detail adds room_id,
  host fields, waitlist_count, joined, has_pass (slug or UUID lookup).
  `gift.sent` payload adds sender_handle, stage_raised_coins,
  stage_goal_coins. Stream like records live_room_likes.
- **Catalog**: `GET /videos` (bare), `GET /videos/{id}` `{video, related}`,
  `GET /replays` (bare, ended events with watchable replay),
  `GET /landing` `{upcoming_events, featured_creators, live_rooms}`,
  `GET /artists/{handle}` `{artist, tracks, albums, upcoming_event}`,
  `GET /playlists/{id}` `{playlist, tracks}` (private = owner only).
  Creator detail/artist add `followed`. Assets carry creator_name/handle/
  avatar, visibility/access, status, object_key.
- **Subscription**: `GET /me/subscription` `{subscription, plan}` (nulls if
  never subscribed), `GET /me/subscription/billing` (bare array from
  subscription transactions).
- **Studio** (all RequireCreator): `GET/PATCH /creator/profile`,
  `GET/POST/DELETE /creator/content` (+`/{id}`; POST registers
  object_key/title/media_type/access/status/cover_url/duration_sec,
  aliases accepted), `GET /creator/broadcasts` `{items, active}`,
  `PATCH /creator/broadcasts/{id}/replay {replay_on}`,
  `GET /creator/audience` `{comments, restricted_users, reports}`,
  `GET/DELETE /creator/blocked-users[/{id}]`,
  `GET /creator/moderation-keywords` `{keywords:[...]}`,
  `GET /creator/events` (bare, own), `PATCH/DELETE /creator/events/{id}`;
  event create accepts starts_at/venue/poster_url/trailer_url/status and
  generates the slug when omitted.
- **CORS** adds `http://127.0.0.1:3000`. List endpoints/repos return `[]`,
  not null.
- Tests: MFA claim + middleware scoping, payment callback, studio wording
  normalization, gift payload, public-view defaults, slugify, and a
  route-registration match test. `gofmt`, `go vet ./...`, `go test ./...`,
  `go build ./...` pass (Go 1.23.4). No live DB was available, so the new
  SQL is compile-checked only — run 003 and smoke-test against Supabase.

## Security hardening (2026-12-27)

No migration needed: `refresh_tokens.family_id/revoked_at` and
`audit_logs` (incl. `ip_address`) already exist in 001. Nothing to run
in Supabase for this pass. Local dev (frontend :3000, backend :8080,
Mailpit, Paystack-only) is unchanged — every new knob has a safe
default; see `.env.example` "Security hardening".

### Already existed (verified, kept)
- Argon2id password hashing (64 MiB, t=1, p=4, random salt,
  constant-time verify); OAuth accounts get a random unusable password.
- JWT HS256 with algorithm check + expiry (15 min default);
  UNAUTHORIZED vs TOKEN_EXPIRED codes; OptionalAuth guest reads.
- Refresh tokens: 32 random bytes, SHA-256 hash stored (never raw),
  family_id, rotation, revoked-token reuse revokes the family,
  revoke-all on password reset, HttpOnly cookie scoped to /api/v1/auth.
- OTP: 6-digit crypto-random, hash stored, expiry, attempt cap,
  single-use, 60s verification-resend cooldown.
- Paystack webhook: HMAC-SHA512 signature (constant-time) before
  trusting the body, then independent re-verify via Paystack's API,
  idempotent fulfilment. Flutterwave webhook hash likewise.
- SQL: parameterised everywhere (concatenated fragments are column
  constants / an allowlisted table name for share counts).
- Upload presign: content-type allowlist + per-type size caps,
  sanitised filename, per-creator object prefix, 15-min URL,
  content-type inside the SigV4 signature. Declared size still cannot
  be enforced by a presigned PUT — bucket-side guard remains the
  backstop if abuse appears.
- Strict JSON (unknown fields rejected) on auth and most endpoints;
  DecodeLenient only where the FE sends extra fields.
- Admin mutations + admin login already wrote audit_logs rows.
- Payment callback redirects only to FRONTEND_BASE_URL + escaped
  tx_ref (no open redirect).

### Added / fixed in this pass
- **Rate limiting** (`internal/middleware/ratelimit.go`, in-memory
  fixed window): credential endpoints 20/15min per IP+email (email
  peeked from body, body restored byte-for-byte), general API
  600/min per IP (webhooks exempt), admin 120/min per IP, admin login
  under the credential limiter. 429 `{error, code:"RATE_LIMITED"}` +
  `Retry-After`. Env-tunable, `RATE_LIMIT_ENABLED=false` or limit 0
  disables. **Single-instance only** (like the hub/stream-lock):
  N instances multiply limits by N; Redis INCR+EXPIRE is the
  scale-out step and only that type changes.
- **Security headers** on every response: nosniff, X-Frame-Options
  DENY, Referrer-Policy no-referrer, restrictive Permissions-Policy,
  CSP `default-src 'none'; frame-ancestors 'none'; base-uri 'none';
  form-action 'none'` (does not block the payment-callback 302),
  Cache-Control no-store on /auth/* and /admin/*, HSTS only when
  COOKIE_SECURE=true.
- **CORS**: exact origins only — FRONTEND_BASE_URL +
  localhost:3000/127.0.0.1:3000 + CORS_ALLOWED_ORIGINS (exact list).
  The old `https://*.vercel.app` wildcard with credentials is gone;
  add preview origins individually. WebSocket origin check aligned
  to the same list.
- **Body size limit**: 1 MiB default (`MAX_BODY_BYTES`), 413
  PAYLOAD_TOO_LARGE on declared-oversized bodies; chunked oversized
  bodies are cut by MaxBytesReader and fail decoding.
- **Strict JSON**: trailing data after the first JSON value now
  rejected in both Decode and DecodeLenient.
- **Password policy** (register/reset only, login untouched):
  min 10 (`PASSWORD_MIN_LENGTH`), max 128, common-password deny list
  (incl. suffix-stripped variants like `qwerty12345!`), not the
  handle/email. Error: 400 `WEAK_PASSWORD` with a clear message.
  There is no change-password endpoint; reset is the only other
  password-setting path. Frontend hint should say 10, not 8.
- **OTP hardening**: verify is now atomic in SQL
  (`otp.VerifyAndConsume`): attempt claim only while
  attempts < cap and unexpired, conditional consume — parallel
  guesses/redemptions cannot race past lockout or single-use.
  Issuing a code invalidates prior active codes for that purpose
  (previously an older code became live again after a resend was
  consumed). 60s cooldown now also guards forgot-password and
  admin-MFA codes. Admin MFA uses OTP_MAX_ATTEMPTS (was hardcoded 5).
- **Refresh hardening**: rotation claims the old token atomically
  (`RevokeIfActive`); losing a concurrent-presentation race is
  treated as reuse and revokes the family — so the frontend must
  single-flight refresh calls (one in-flight refresh, queue retries).
  Suspended users can no longer refresh (family revoked, 403).
- **Audit log** (`internal/audit`, best-effort, never fails the
  request, IP recorded): auth.register, auth.login,
  auth.login_failed (bad_password/suspended), auth.password_reset,
  auth.refresh_reuse_detected, admin.login_failed; admin mutations
  now record IP too. Unknown-email failures cannot be rows
  (actor_id is a NOT NULL FK) — the rate limiter covers those.
- **Timing**: unknown-email / non-admin login burns a dummy Argon2
  verify so it matches wrong-password timing.
- **JWT_SECRET**: startup now refuses an empty/placeholder secret
  (tokens would be forgeable from .env.example) and warns under 32
  characters. If local .env still has the placeholder, set a real
  one: `openssl rand -hex 32` (existing sessions invalidate).
- **Server timeouts**: ReadHeaderTimeout 10s, IdleTimeout 120s,
  MaxHeaderBytes 1 MiB (no Read/WriteTimeout — WebSockets).

### Honest limits
- Rate limiter + hub + stream-lock are per-process; restart resets
  windows. Redis needed before running >1 instance.
- OTP codes are SHA-256 hashed unsalted (6 digits): a database leak
  makes live codes brute-forceable offline within their 10-min life.
  Attempt caps + expiry bound online guessing; HMAC-with-server-secret
  is the upgrade if desired.
- No breached-password check (deny list is a floor), no CAPTCHA, no
  account lockout beyond OTP cap + rate limits (deliberate: lockouts
  let attackers DoS victims; per-IP+email limiting is the control).
- Audit/OTP/refresh SQL paths are compile- and unit-tested for their
  decision logic, but not exercised against a live Supabase in this
  pass — smoke-test register→verify→login→refresh and one admin
  login after deploying, then check audit_logs has rows.
- TRUST_PROXY must stay false unless a proxy overwrites
  X-Forwarded-For; true without one lets callers spoof rate-limit
  buckets and audit IPs.

## R2/S3 uploads + music/file playback (2026-12-28)

Run `migrations/004_uploads_media.sql` after 001–003 before deploying
this build: media catalog reads select the new `media_assets` columns
(`object_key`, `cover_object_key`, `content_type`, `size_bytes`), and
the `uploads` table is the presign→confirm→register paper trail.
Presign/confirm degrade to stateless HEAD checks if 004 has not run,
but catalog reads do not.

- **Storage client** (`internal/storage`, stdlib SigV4, path-style):
  presigned PUT/GET, HEAD, DELETE against R2/S3. One client is shared
  by upload, creator, media and cover resolution in `main.go`.
- **Presign** `POST /creator/uploads/presign {filename, content_type,
  size_bytes, kind?}` — kind is `audio|video|poster` (music/track/
  cover aliases), inferred from type when omitted and required to
  agree when sent. Extension must match type; caps are audio 200 MiB,
  video 2 GiB, poster 20 MiB (`STORAGE_MAX_*_BYTES` overrides). Keys
  are `uploads/<creator>/<kind>/<random>-<filename>`; the upload is
  recorded in `uploads`.
- **Confirm** `POST /creator/uploads/confirm {object_key}` — HEADs the
  landed object and enforces real size/type (a presigned PUT cannot).
  Oversized/wrong-type bytes are deleted and the row marked `failed`.
  Idempotent for confirmed uploads.
- **Register** `POST /creator/content` HEAD-verifies the file (kind
  must match `media_type`) and poster (`cover_object_key`) before
  inserting; `album_id` must be the caller's own album and tracks
  only. External http(s) HLS URLs still register without storage.
  `genre`, `description`, `duration_sec`, `track_number` persist.
- **Albums** `GET/POST /creator/albums`, `DELETE /creator/albums/{id}`
  — cover is a verified poster upload; deleting an album removes its
  cover object, tracks survive with `album_id` NULL.
- **Delete** `DELETE /creator/content/{id}` removes DB row + file +
  poster objects and reports `storage_deleted` honestly (orphaned
  keys named on failure). `DELETE /creator/uploads?object_key=…`
  deletes one unregistered upload; registered files are refused
  (delete the content instead).
- **Signed file playback** `GET /media/tracks/{id}/playback`,
  `GET /media/videos/{id}/playback` (+ `/videos/{id}/playback`,
  `/media/{id}/playback`): published assets only (owner may preview
  drafts), subscribers-only requires owner or active subscription
  (`403 SUBSCRIPTION_REQUIRED` — the old handler never checked).
  Uploaded files get a presigned GET (`PLAYBACK_TTL_MINUTES`);
  external HLS keeps the existing signer. `POST …/play` has the same
  gates. Public catalog responses (music, videos, album, playlist,
  saved, artist) strip `object_key`/`cover_object_key`/
  `hls_master_url`; subscribers-only assets now appear in catalogs as
  metadata teasers with `access: "subscribers"`.
- **Covers**: `cover_url` resolves at read time — public base when
  `STORAGE_PUBLIC_BASE` is set, else a 24h signed GET. See
  `.env.example` for the R2 bucket/CORS setup and why the public base
  is artwork-only.
- **Frontend**: studio upload sends genre/description/access, requires
  a file, uploads with real progress (XHR), confirms, and has optional
  cover-image + album-title controls under the designed card
  (designed markup untouched). Track playback always fetches a fresh
  signed URL; the video player uses signed file playback (desktop +
  mobile) with the subscription message on 403.
- Tests: fake-S3 HEAD/DELETE + presign determinism (`internal/storage`),
  validation/presign/confirm/delete flows (`internal/upload`),
  playback gate + URL stripping (`internal/media`). Not verified
  against live R2/Supabase — needs Emmanuel's bucket + 004 run +
  bucket CORS for the frontend origin.

## MediaMTX live streaming (2026-12-28)

Self-hosted live streaming replaces Cloudflare Stream (kept optional,
off unless `CLOUDFLARE_STREAM_ENABLED=true` and MediaMTX unconfigured).
Full guide: `MEDIAMTX.md`; config in `mediamtx/mediamtx.yml`, local/VPS
compose in `docker-compose.mediamtx.yml`, hook scripts in
`mediamtx/scripts/`.

- **Ingest**: OBS RTMP (`MEDIAMTX_RTMP_PUBLISH_URL`, stream key
  `<room>?user=<creator>&pass=<key>`) and browser WHIP
  (`MEDIAMTX_WHIP_BASE_URL/<room>/whip`). Setup
  (`POST /creator/live/setup`) mints a fresh creator stream key
  (hash only stored), returns OBS server+key, WHIP URL/credentials and
  the HLS URL. Room/event go live when the encoder connects (auth
  webhook), end on disconnect (hook) or creator End (kicks publisher).
  Manual go-live while offline answers 202 waiting-for-encoder.
- **Auth/playback**: `POST /webhooks/mediamtx/auth` (shared secret
  `MEDIAMTX_AUTH_SECRET`) validates publish stream keys and read
  signed-HLS signatures (same HMAC signer as playback, `exp/sub/sig`;
  `PLAYBACK_SIGNING_SECRET` required for event/follower/subscriber
  rooms). `GET /streams/{id}/playback` accepts an event id or a
  live-room id (audience enforced) and returns
  `provider`/`requires_credentials` for the player.
- **Recording/replay**: MediaMTX records fMP4 (6h segments, 7d local
  retention); the segment-complete hook uploads via rclone to
  `recordings/live/<room>/…` in R2 and calls
  `POST /webhooks/mediamtx/recording-complete`, which links the replay
  asset (respecting `replay_on`, needs migrations 003+004) and flips
  the event to `replay_available`. Replay playback presigns an R2 GET
  after entitlement — bucket stays private.
- **Viewer counts**: polled from the MediaMTX control API
  (`MEDIAMTX_API_URL`, keep 9997 private) into
  `viewer_count`/`peak_viewer_count` + `viewer.count` broadcasts.
- **Frontend**: go-live screens show the real OBS/WHIP details after
  setup (no fake live), browser-camera WHIP publishing, waiting/live
  status; watch player sends credentials for MediaMTX HLS and plays
  MP4 replays natively. Designed Stitch markup untouched.
- **Still provider-dependent**: a VPS/host for MediaMTX with open
  1935/8888/8889 tcp + 8189 udp, DNS + HTTPS for HLS/WHIP,
  `webrtcAdditionalHosts`, exact CORS origins in `mediamtx.yml`, R2
  credentials for recording upload, and a private path from the API
  to the control API. No transcoding/ABR; OBS should send H.264/AAC.
  Not smoke-tested against a real MediaMTX/OBS/browser yet.

## Gap-closure pass (2026-12-28) — migration 005

Run `migrations/005_gaps.sql` after 001–004 before restarting the
backend (idempotent; additive). Most reads degrade gracefully before
it runs; new writes answer `501 MIGRATION_REQUIRED` until then.

- **Guest**: `GET /guest/checkout/{tx_ref}/status?email=` lets the
  payment-status page poll without an account (tx_ref + exact email;
  mismatch reads as 404). Frontend gained the `/guest/watch` magic-link
  page (entitled/pass-confirmed/player states).
- **Profile/account**: handle/bio/banner/location editable for every
  user (users columns + creator_profiles sync); real sessions list +
  revoke (`GET|DELETE /auth/sessions`), email-code 2FA toggle +
  login second step (`otp_code`; Google sign-in blocked for 2FA
  accounts), change password, preference toggles, JSON data export,
  download-license delete.
- **Notifications**: soft clear + restore (`cleared_at`); list now
  returns `{items, cleared_count}`.
- **Forum**: post detail with replies/author, reply/reaction counts,
  toggle reactions (`POST /forum/posts/{id}/react`).
- **Bookmarks**: album/playlist target types accepted.
- **Moderation**: resolve `removed` now actually deletes/terminates/
  unlists the target, `block_user:true` suspends + signs out the
  owner, `warned` notifies the owner; report list carries target
  title/owner handle. `forum_post` is a reportable target.
- **Studio/admin UI**: payout request, ad-campaign create and ticket
  tier forms on the studio dashboard; admin Delete & Block wired to
  `remove_block`; refund asks for confirmation first.
- **Adapters**: studio overview merges dashboard KPIs with real
  events/content; analytics revenue shown in naira, weekly series
  fixed; broadcast duration/status derived; landing degrades to
  empty states instead of erroring/crashing.

Verified 2026-12-28: `go vet/test/build ./...` pass; frontend
esbuild parse (233 files), strict `tsc`, `next build` (external mode)
pass; mock-API screenshot spot-check of guest watch, notifications,
forum, profile security/playback, studio and empty landing. Not yet
run against the live Supabase database or Emmanuel's machine.

## Final integration verification (2026-12-28)

After the three parallel passes (MediaMTX streaming, R2 uploads/music,
gap closure) were integrated and re-verified together:

- **Migrations**: run in order `001_full_schema.sql` →
  `002_completion.sql` → `003_fe_integration.sql` →
  `004_uploads_media.sql` → `005_gaps.sql`, all idempotent, no
  duplicate/overlapping tables or columns between 004 and 005
  (004 = `uploads` + `media_assets`/`albums` object keys;
  005 = `users` profile/2FA/preferences, `notifications.cleared_at`,
  `forum_reactions`, constraint widening). **004 and 005 must run in
  Supabase before this backend build is deployed/restarted** — media
  catalog reads select the 004 columns. (001 already contains the 002
  completion DDL, so 002 is a safe no-op re-run on a fresh database;
  the earlier "run DATABASE_SCHEMA.md then 002" note above is
  superseded by this order.)
- **Env**: `.env.example` is complete for `MEDIAMTX_*`, `STORAGE_*`
  and `CLOUDFLARE_STREAM_ENABLED=false` (Cloudflare Stream stays off;
  MediaMTX is the live path). `render.yaml` now lists the same
  `MEDIAMTX_*` / `STORAGE_*` keys plus `CLOUDFLARE_STREAM_ENABLED=false`.
- **Route conflict found and fixed**: `POST /creator/live/rotate-key`
  was shadowed by liveroom's full-path `POST /creator/live/setup`
  (chi tree conflict). It is now mounted as a full path in
  `internal/creator/routes.go`, like `internal/upload`.
  `admin.TestRouteRegistration` now mounts every route group exactly
  as `cmd/server/main.go` does and asserts the MediaMTX webhooks,
  upload presign/confirm/delete, signed playback, guest, sessions,
  2FA, notifications clear/restore, forum react, bookmarks, reports,
  WebSocket and wallet routes all register.
- **Verified 2026-12-28**: backend `gofmt -l` clean,
  `go vet ./...`, `go test ./...`, `go build ./...` pass (Go 1.23.4);
  frontend esbuild parse 233/233 files, strict `tsc` over the whole
  `src`, and `next build` in external mode
  (`NEXT_PUBLIC_DYNAMIC_DEV_MODE=false`) pass; screenshot spot-check
  (390/768/1280, 0 horizontal overflow) of home, creator profile,
  studio upload (redirects to sign-in when logged out), go-live,
  guest watch (invalid-token state) and wallet against the external
  build with no backend running.
- **Still provider-dependent** (code done, needs Emmanuel's accounts/
  infrastructure): R2 bucket + CORS + keys (`STORAGE_*`); MediaMTX
  VPS with DNS/HTTPS and open 1935/8888/8889 tcp + 8189 udp (see
  `MEDIAMTX.md`); Paystack webhook pointing at the deployed API
  domain; Google OAuth authorized origin/redirect for the deployed
  frontend domain; running migrations 004+005 on the live Supabase;
  real OBS/WHIP/device playback tests. Nothing above was tested
  against live R2, a real MediaMTX server, or Emmanuel's machine in
  this pass.

## Music sections pass (2026-12-29) — migration 006

Run `migrations/006_music.sql` after 001–005 before restarting the
backend (idempotent; additive). It adds `watch_history.play_count` +
`last_counted_at` and music indexes. Before it runs, play counting
and `GET /me/recently-played` answer `501 MIGRATION_REQUIRED` (the
005 pattern); every other music read works without it.
`duration_sec`/`genre`/`play_count`/`saved_tracks`/`watch_history`
already existed in 001 — no new columns for those.

### Audit: what already existed (verified, kept)
- Signed file playback (`GET /media/tracks/{id}/playback` etc.):
  presigned R2/S3 GET, `PLAYBACK_TTL_MINUTES` (default 120), owner/
  subscribers gates, catalog responses strip object keys. **Range
  seeking already works**: the backend never proxies audio, the
  SigV4 signature covers only the host header, and R2/S3 answer
  Range requests on presigned GETs natively. Bucket CORS must allow
  the `Range` header and expose `Content-Range`/`Accept-Ranges`/
  `Content-Length` (`.env.example` updated). `STORAGE_PUBLIC_BASE`
  stays covers-only on purpose (a public base would expose paid
  files); covers resolve via public base or 24h signed GET.
- Play endpoint existed but counted every call, wrote no history.
- Liked/saved existed as `saved_tracks` (`POST /me/saved/{id}`
  toggle, `GET /me/saved`, library) plus generic bookmarks
  (`user_bookmarks` media_asset) — liked songs reuse `saved_tracks`,
  no second like table.
- History existed (`watch_history`, `GET /me/history`, progress).
- Charts existed (`GET /charts/weekly` by play_count/download_count)
  but leaked unlisted assets and had no stable tie-break — fixed.
- Download license already enforced an active subscription, but
  never checked the asset existed/was published and returned no
  file URL — fixed (below).
- Genre + duration persisted on `POST /creator/content`
  (`genre`, `duration_sec`); `duration_seconds` is now accepted as
  an alias. Genre is trimmed, empty becomes NULL.
- `GET /music` returned `{tracks, albums, artists, playlists}`;
  artist detail (`GET /artists/{handle}`), album/playlist detail,
  playlists create/set-tracks already existed. Missing were: track
  detail, latest albums, trending/new-release rails with full cards,
  genres, artists list, public/featured playlists list, music
  search, related, recommendations, liked list, recently played,
  own-playlists list, playlist edit/delete.

### Added / changed
- **Counted plays**: `POST /tracks/{id}/play` (legacy
  `/media/tracks/{id}/play`, `/media/videos/{id}/play` kept, now
  type-checked) upserts listening history and increments
  `play_count` once per user per track per 30s window (row-locked,
  so concurrent calls cannot double-count). Response
  `{message, track_id, counted, play_count}`. Auth required.
- **Recently played**: `GET /me/recently-played?limit=&offset=` —
  full track cards + `played_at`/`times_played`/`progress_sec`/
  `completed`, newest first.
- **Liked songs**: `POST|DELETE /tracks/{id}/like` (idempotent,
  `{track_id, liked, like_count}`), `GET /me/liked-songs`.
- **Sections**: `GET /music` now also returns `latest_albums`
  (created_at DESC), `trending` (play_count DESC), `new_releases`,
  `featured` (is_featured), `genres` (counts + total plays),
  `recommendations` + `recommendations_based_on`
  (`personal` when signed in with liked/recent signals, else
  `trending`). Album/playlist summaries gained `track_count`;
  album/playlist/history/download covers now resolve object keys
  to display URLs instead of leaking bare keys.
- **Dedicated endpoints** (all `?limit=&offset=`, clamped 1–100):
  `GET /tracks?genre=&artist=&sort=new|trending`,
  `GET /tracks/{id}` `{track, related, liked, like_count}`,
  `GET /tracks/{id}/related` (same artist/genre, trending top-up),
  `GET /music/trending`, `GET /music/new-releases`,
  `GET /music/latest-albums`, `GET /albums?genre=&sort=latest|release`,
  `GET /music/genres`, `GET /music/genres/{genre}` (tracks+albums),
  `GET /music/artists`, `GET /playlists` + `GET /music/playlists`
  (`?sort=featured|latest`; featured = most published tracks, no
  editorial flag exists), `GET /music/search?q=` (full cards),
  `GET /music/recommendations`, `GET /me/playlists`,
  `PATCH|DELETE /playlists/{id}` (owner only).
- **Download**: asset must exist/be published (or own); subscription
  still required for everyone except the owner; response adds
  `asset_id`, `size_bytes`, and a presigned `download_url` +
  `download_url_expires_at` when the asset has an uploaded file.
- **Cache headers**: guest catalog/section responses
  `public, max-age=60` (search 30); per-user responses and signed
  playback/download URLs `private, no-store`. Playback response
  adds `supports_range` (true for presigned files).
- **Tests**: play-window decision, related merge/dedupe,
  limit/offset clamping, LIKE escaping, catalog shape with new
  sections, duration alias, route registration for every new
  endpoint. `gofmt`, `go vet ./...`, `go test ./...`,
  `go build ./...` pass (Go 1.23.4). No live DB/R2 was available:
  new SQL is compile-checked only — run 006 in Supabase and
  smoke-test play → recently-played → trending, like → liked-songs,
  genre page, and seeking in a signed track.

## Image URLs from uploads (2026-12-30)

All API image fields now come from user file uploads; dead Stitch
(`lh3…/aida-public/…`) URLs are filtered to null/omitted everywhere.

- **Canonical storage**: `users.avatar_url/banner_url`,
  `creator_profiles.banner_url`, `events.poster_url`,
  `media_assets.cover_url` (+`cover_object_key`), `albums.cover_url`
  (+`cover_object_key`), `playlists.cover_url` and
  `gift_catalog.icon_url` store the upload **object key**, never a
  public/signed URL. The one external value kept as-is is a Google
  OAuth avatar (`lh3…/a/…`, server-set at sign-in).
- **Resolution** (`internal/storage/image.go`, wired into every
  repository in `main.go`): key → `STORAGE_PUBLIC_BASE` URL when set
  (works without R2 credentials), else 24h signed GET, else field
  omitted. Stored public/signed URLs from older code are re-resolved;
  external https passes; bare keys, relative paths and dead aida
  URLs never go out. Covers event poster/host avatar, creator
  avatar/banner, discovery cards/detail/venues, media
  cover/creator_avatar/artist avatar+banner/genre/playlist/history/
  downloads/playback cover, liveroom host_avatar/poster/image/chat
  avatar, forum avatars, studio profile/broadcasts/audience/blocked,
  admin lists, guest event, gift catalog + `gift.sent` `icon_url`.
  Bookmark/notification/subscription/stream responses carry no image
  fields.
- **Upload kinds**: `poster` (event/track/video artwork), `avatar`
  (5 MiB), `banner` (10 MiB), `album_cover`, `playlist_cover`
  (20 MiB), `gift_icon` (2 MiB, admin only) — jpeg/png/webp/gif, no
  SVG. Aliases: `cover/artwork/thumbnail/event_poster`,
  `profile_picture`, `cover_photo`, etc. Run
  `migrations/007_image_urls.sql` (kind CHECK + dead-URL cleanup);
  before it runs, new-kind presigns degrade to stateless HEAD checks.
- **Endpoints**: creator `POST /creator/uploads/{presign,confirm}` +
  `DELETE /creator/uploads` (unchanged); any signed-in user
  `POST /uploads/{presign,confirm}` + `DELETE /uploads` (image kinds
  only — avatar/banner/playlist cover); admin
  `POST /admin/uploads/{presign,confirm}` (gift icons),
  `GET /admin/gifts`, `POST /admin/gifts`,
  `PUT|PATCH /admin/gifts/{code}`. Confirm returns `object_key` +
  `image_url` preview; attach with the key.
- **Attach**: `PATCH /me` (`avatar_url`/`avatar_object_key`,
  `banner_url`/`banner_object_key`), `PATCH /creator/profile`
  (same), `POST|PATCH /creator/events` (`poster_url`/
  `poster_object_key`), `POST /creator/content` + `POST
  /creator/albums` (`cover_url`/`cover_object_key`),
  `POST|PATCH /playlists` (`cover_url`/`cover_object_key`),
  admin gift upsert (`icon_url`/`icon_object_key`). Only the
  caller's own HEAD-verified upload is accepted; external/dead URLs
  are rejected (`400 INVALID_IMAGE`), echoing the current display
  URL is a no-op, `""` clears. Gift `icon_url` is omitted when no
  icon is uploaded (column stays NOT NULL with `''`) so the frontend
  bundled-artwork fallback applies.
- **Env**: no new vars. `STORAGE_PUBLIC_BASE` now covers all images;
  `STORAGE_MAX_POSTER_BYTES` caps image kinds as documented in
  `.env.example`.

## Journey 2 (2026-12-30, migration 008)
- **Migration**: run `migrations/008_journey2.sql` (idempotent) after
  007. Adds `event_reactions` (per-user like/dislike),
  `event_shares` (per-user share state), `creator_blocked_users.reason`,
  re-asserts `events.trailer_url`/share/waitlist counters and the
  waitlist/bookmark/follow/like/moderation tables, calendar indexes,
  and resyncs `waitlist_count`. Before it runs, reaction endpoints
  answer `501 MIGRATION_REQUIRED` and event detail reaction state is
  zeroed; everything else keeps working.
- **Events**: detail/list/calendar/my-events/replays rows carry
  `trailer_url` (always present, null when none), `joined`/`waitlisted`,
  `has_pass`, `bookmarked`, `share_count`; detail adds `entitled`,
  `is_free`, reaction state + counts. `GET /events/{slug}/entitlement`,
  `GET|POST /events/{id}/reactions` (+ `POST|DELETE .../like|dislike|share|bookmark`),
  waitlist by id-or-slug answering `{joined, waitlist_count}`,
  `GET /events/calendar?from=&to=` and `GET /events?from=&to=&sort=&status=`.
- **Live**: comments are public to read
  (`GET /live-rooms/{id}/chat|comments`, `GET /events/{slug}/comments`;
  posting `POST .../chat|comments`, `POST /events/{id}/comments` with
  the policy/blocked/keyword gates). `POST|DELETE /live-rooms/{id}/like`
  and `/follow` (creator follow from the viewer; room view carries
  `liked`/`following`/`share_count`), `DELETE /streams/{id}/like`
  (stream like is now idempotent per viewer, works on the ended room).
- **Moderation**: delete chat message (room creator or author) at
  `DELETE /live-rooms/{id}/chat/{msgID}` and `.../comments/{commentID}`;
  block/unblock from the room (`POST|DELETE /live-rooms/{id}/blocked-users`,
  `{user_id|handle, reason}` persisted); `PATCH /creator/audience/comments/{id}`
  `{status}`; keyword filter `GET|PUT|POST|DELETE /creator/moderation-keywords`
  answering the persisted list; creator block accepts handle + reason.
- **Video/replay**: `POST|DELETE /videos/{id}/like` (+ `/media/...`
  spellings, replay assets included, persisted in `saved_tracks` with
  `like_count`/`liked` on detail/list), `GET /videos?type=replay|all`,
  signed download `POST /videos/{id}/download` (presigned GET +
  license; subscription, owner, or event-pass holder for a replay;
  strict `409 DOWNLOAD_NOT_AVAILABLE` when there is no file).
- **Checkout**: `tier_id` respected exactly (optional `event_id` must
  own the tier, `400 TIER_EVENT_MISMATCH`); amount is the tier/plan/
  bundle price in the chosen currency, unsupported currency or a
  client-sent `amount_minor` that differs is rejected
  (`CURRENCY_NOT_SUPPORTED` / `AMOUNT_MISMATCH`, no NGN fallback);
  responses echo `purpose/currency/amount_minor/tier_id/event_id`.
  Same rules on guest checkout. `purpose=coin_bundle` also works on
  `POST /checkout/sessions`.
