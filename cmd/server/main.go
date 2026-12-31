package main

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	"naija-stream-auth/internal/admin"
	"naija-stream-auth/internal/audit"
	"naija-stream-auth/internal/auth"
	"naija-stream-auth/internal/bookmark"
	"naija-stream-auth/internal/cloudflare"
	"naija-stream-auth/internal/config"
	"naija-stream-auth/internal/creator"
	"naija-stream-auth/internal/db"
	"naija-stream-auth/internal/discovery"
	"naija-stream-auth/internal/event"
	"naija-stream-auth/internal/forum"
	"naija-stream-auth/internal/gift"
	"naija-stream-auth/internal/guest"
	"naija-stream-auth/internal/liveroom"
	"naija-stream-auth/internal/mailer"
	"naija-stream-auth/internal/media"
	"naija-stream-auth/internal/mediamtx"
	appmw "naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/notification"
	"naija-stream-auth/internal/otp"
	"naija-stream-auth/internal/payment"
	"naija-stream-auth/internal/playback"
	"naija-stream-auth/internal/report"
	"naija-stream-auth/internal/storage"
	"naija-stream-auth/internal/stream"
	"naija-stream-auth/internal/streamlock"
	"naija-stream-auth/internal/subscription"
	"naija-stream-auth/internal/token"
	"naija-stream-auth/internal/upload"
	"naija-stream-auth/internal/user"
	"naija-stream-auth/internal/wallet"
	"naija-stream-auth/internal/ws"
)

func main() {
	ctx := context.Background()

	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("failed to load config: %v", err)
	}

	// Email failures are invisible to API callers by design (generic
	// responses), so make the effective SMTP config obvious at startup,
	// before anything else can fail.
	mailClient := mailer.NewSMTPMailer(cfg.SMTPHost, cfg.SMTPPort, cfg.SMTPUsername, cfg.SMTPPassword, cfg.SMTPFrom)
	log.Print(mailClient.Describe())
	for _, warning := range mailClient.ConfigWarnings() {
		log.Printf("WARNING %s", warning)
	}

	pool, err := db.New(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("failed to connect to database: %v", err)
	}
	defer pool.Close()

	// ---- Repositories ----
	userRepo := user.NewRepository(pool)
	otpRepo := otp.NewRepository(pool)
	refreshRepo := token.NewRefreshRepository(pool)
	eventRepo := event.NewRepository(pool)
	txRepo := payment.NewRepository(pool)
	coinBundleRepo := payment.NewCoinBundleRepository(pool)
	walletRepo := wallet.NewRepository(pool)
	roomRepo := liveroom.NewRepository(pool)
	giftRepo := gift.NewRepository(pool)
	creatorRepo := creator.NewRepository(pool)
	subscriptionRepo := subscription.NewRepository(pool)
	bookmarkRepo := bookmark.NewRepository(pool)
	notificationRepo := notification.NewRepository(pool)
	forumRepo := forum.NewRepository(pool)
	reportRepo := report.NewRepository(pool)
	discoveryRepo := discovery.NewRepository(pool)
	mediaRepo := media.NewRepository(pool)
	adminSettingsRepo := admin.NewSettingsRepository(pool)
	adminAuditRepo := admin.NewAuditRepository(pool)
	auditRepo := audit.NewRepository(pool)

	if len(cfg.JWTSecret) < 32 {
		log.Printf("WARNING JWT_SECRET is only %d characters — use 32+ random characters (openssl rand -hex 32) before deploying", len(cfg.JWTSecret))
	}

	// Rate limiters (in-memory, single-instance — see
	// internal/middleware/ratelimit.go). RATE_LIMIT_ENABLED=false or a
	// per-limiter limit of 0 disables.
	rateLimit := func(limit, windowMinutes int, keyByEmail bool, skipPrefixes ...string) func(http.Handler) http.Handler {
		if !cfg.RateLimitEnabled {
			limit = 0
		}
		return appmw.RateLimit(appmw.RateLimitConfig{
			Limit:            limit,
			Window:           time.Duration(windowMinutes) * time.Minute,
			TrustProxy:       cfg.TrustProxy,
			KeyByEmail:       keyByEmail,
			SkipPathPrefixes: skipPrefixes,
		})
	}
	authRateLimit := rateLimit(cfg.AuthRateLimit, cfg.AuthRateLimitWindowMinutes, true)
	adminRateLimit := rateLimit(cfg.AdminRateLimit, cfg.AdminRateLimitWindowMinutes, false)
	// Webhooks are exempt from the general limiter: signature-verified
	// already, and a dropped payment notification is worse than a
	// generous bucket.
	apiRateLimit := rateLimit(cfg.APIRateLimit, cfg.APIRateLimitWindowMinutes, false, "/api/v1/webhooks/")
	log.Printf("security: cors origins=%v rate_limit_enabled=%v auth=%d/%dm api=%d/%dm admin=%d/%dm trust_proxy=%v max_body=%d",
		appmw.AllowedOrigins(cfg.FrontendBaseURL, cfg.CORSAllowedOrigins), cfg.RateLimitEnabled,
		cfg.AuthRateLimit, cfg.AuthRateLimitWindowMinutes, cfg.APIRateLimit, cfg.APIRateLimitWindowMinutes,
		cfg.AdminRateLimit, cfg.AdminRateLimitWindowMinutes, cfg.TrustProxy, cfg.MaxBodyBytes)

	jwtManager := token.NewJWTManager(cfg.JWTSecret, time.Duration(cfg.AccessTokenTTLMinutes)*time.Minute)
	paystackClient := payment.NewPaystackClient(cfg.PaystackSecretKey)
	paystackClient.SetEnabled(cfg.PaystackEnabled)
	flutterwaveClient := payment.NewFlutterwaveClient(cfg.FlutterwaveSecretKey, cfg.FlutterwaveSecretHash)
	flutterwaveClient.SetEnabled(cfg.FlutterwaveEnabled)
	// Disabled gateways are a supported setup (e.g. Paystack-only with
	// FLUTTERWAVE_ENABLED=false and no Flutterwave keys) — log, don't fail.
	log.Printf("payment gateways: paystack enabled=%v configured=%v key_mode=%s flutterwave enabled=%v configured=%v key_mode=%s",
		paystackClient.Enabled(), paystackClient.KeyMode() != "unconfigured", paystackClient.KeyMode(),
		flutterwaveClient.Enabled(), flutterwaveClient.KeyMode() != "unconfigured", flutterwaveClient.KeyMode())
	log.Printf("google auth: configured=%v frontend_base_url=%s app_base_url=%s", cfg.GoogleClientID != "", cfg.FrontendBaseURL, cfg.AppBaseURL)
	if paystackClient.Enabled() && paystackClient.KeyMode() == "unknown" {
		log.Printf("WARNING PAYSTACK_SECRET_KEY does not start with sk_test_ or sk_live_ — check it is the secret key, not the public key")
	}
	lockHub := streamlock.NewHub(stream.LockTTL)
	hub := ws.NewHub()
	signer := &playback.Signer{
		Secret: cfg.PlaybackSigningSecret,
		TTL:    time.Duration(cfg.PlaybackTTLMinutes) * time.Minute,
	}
	// Cloudflare Stream is optional and off unless explicitly enabled;
	// live streaming is self-hosted MediaMTX (see MEDIAMTX.md). Keys
	// sitting in the env alone must not turn Cloudflare back on.
	var cfClient *cloudflare.Client
	if cfg.CloudflareStreamEnabled {
		signer.CloudflareCustomerSubdomain = cfg.CloudflareCustomerSubdomain
		signer.CloudflareSigningKeyID = cfg.CloudflareStreamSigningKeyID
		signer.CloudflareSigningKeyPEM = cfg.CloudflareStreamSigningKeyPEM
		cfClient = &cloudflare.Client{AccountID: cfg.CloudflareAccountID, APIToken: cfg.CloudflareAPIToken}
	}
	mediaMTX := mediamtx.Config{
		Enabled:                   cfg.MediaMTXEnabled,
		RTMPPublishURL:            cfg.MediaMTXRTMPPublishURL,
		WHIPBaseURL:               cfg.MediaMTXWHIPBaseURL,
		HLSBaseURL:                cfg.MediaMTXHLSBaseURL,
		APIURL:                    cfg.MediaMTXAPIURL,
		AuthSecret:                cfg.MediaMTXAuthSecret,
		RecordingEnabled:          cfg.MediaMTXRecordingEnabled,
		RecordingPrefix:           cfg.MediaMTXRecordingPrefix,
		ReplayBaseURL:             cfg.MediaMTXReplayBaseURL,
		ViewerSyncIntervalSeconds: cfg.MediaMTXViewerSyncIntervalSeconds,
	}
	if mediaMTX.Configured() {
		log.Printf("mediamtx: configured rtmp=%s whip=%v hls=%s api=%v recording=%v playback_signing=%v",
			mediaMTX.OBSServer(), mediaMTX.WHIPConfigured(), mediaMTX.HLSBaseURL,
			mediaMTX.APIConfigured(), mediaMTX.RecordingEnabled, cfg.PlaybackSigningSecret != "")
		if cfg.PlaybackSigningSecret == "" {
			log.Printf("WARNING PLAYBACK_SIGNING_SECRET is not set — MediaMTX HLS reads for event/follower/subscriber rooms will be denied")
		}
	} else if mediaMTX.Enabled {
		log.Printf("WARNING mediamtx enabled but not configured; missing/invalid: %v (see MEDIAMTX.md)", mediaMTX.Missing())
	} else {
		log.Printf("mediamtx: disabled (set MEDIAMTX_* to enable self-hosted live streaming; see MEDIAMTX.md)")
	}

	// ---- Handlers ----
	authHandler := &auth.Handler{
		Users:              userRepo,
		OTPs:               otpRepo,
		RefreshTokens:      refreshRepo,
		JWT:                jwtManager,
		Mailer:             mailClient,
		OTPTTL:             time.Duration(cfg.OTPTTLMinutes) * time.Minute,
		OTPMaxAttempts:     cfg.OTPMaxAttempts,
		RefreshTokenTTL:    time.Duration(cfg.RefreshTokenTTLDays) * 24 * time.Hour,
		OAuth:              auth.NewOAuthRepository(pool),
		GoogleClientID:     cfg.GoogleClientID,
		GoogleClientSecret: cfg.GoogleClientSecret,
		GoogleRedirectURL:  cfg.GoogleRedirectURL,
		CookieSameSite:     cfg.CookieSameSite,
		CookieSecure:       cfg.CookieSecure,
		FrontendBaseURL:    cfg.FrontendBaseURL,
		Audit:              auditRepo,
		PasswordMinLength:  cfg.PasswordMinLength,
		AuthRateLimit:      authRateLimit,
	}

	eventHandler := &event.Handler{Events: eventRepo}

	guestHandler := &guest.Handler{
		Guests: guest.NewRepository(pool), Events: eventRepo,
		Paystack: paystackClient, Flutterwave: flutterwaveClient,
		Mailer: mailClient, JWTSecret: cfg.JWTSecret,
		AppBaseURL: cfg.AppBaseURL, FrontendBaseURL: cfg.FrontendBaseURL,
		CheckoutTTL: 30 * time.Minute, MagicTTL: 7 * 24 * time.Hour,
	}

	paymentHandler := &payment.Handler{
		Transactions:    txRepo,
		Events:          eventRepo,
		CoinBundles:     coinBundleRepo,
		Subscriptions:   subscriptionRepo,
		Users:           userRepo,
		Wallets:         walletRepo,
		Paystack:        paystackClient,
		Flutterwave:     flutterwaveClient,
		AppBaseURL:      cfg.AppBaseURL,
		FrontendBaseURL: cfg.FrontendBaseURL,
		CheckoutTTL:     30 * time.Minute,
		Guest:           guestHandler,
		Hub:             hub,
	}

	walletHandler := &wallet.Handler{Wallets: walletRepo}
	roomHandler := &liveroom.Handler{Rooms: roomRepo, Hub: hub, Cloudflare: cfClient,
		MediaMTX: mediaMTX, StreamKeys: creatorRepo,
		PlaybackSigningConfigured: cfg.PlaybackSigningSecret != ""}
	mediaMTXHandler := &liveroom.MediaMTXHandler{Rooms: roomRepo, Config: mediaMTX, Signer: signer, Hub: hub}
	if mediaMTX.APIConfigured() && mediaMTX.ViewerSyncIntervalSeconds > 0 {
		go mediaMTXHandler.RunViewerSync(ctx)
		log.Printf("mediamtx: viewer count sync every %ds via control API", mediaMTX.ViewerSyncIntervalSeconds)
	}
	giftHandler := &gift.Handler{Gifts: giftRepo, Rooms: roomRepo, Wallets: walletRepo, Hub: hub}
	streamHandler := &stream.Handler{Events: eventRepo, Rooms: roomRepo, Subscriptions: subscriptionRepo, Locks: lockHub, Hub: hub, Signer: signer, MediaMTX: mediaMTX}
	// One R2/S3 client for creator uploads, poster resolution and
	// signed file playback. Unconfigured (no STORAGE_* env) those
	// endpoints answer 501 STORAGE_NOT_CONFIGURED; everything else runs.
	storageClient := &storage.Client{Endpoint: cfg.StorageEndpoint, Region: cfg.StorageRegion,
		Bucket: cfg.StorageBucket, AccessKey: cfg.StorageAccessKey,
		SecretKey: cfg.StorageSecretKey, PublicBase: cfg.StoragePublicBase}
	uploadService := &upload.Service{Storage: storageClient, Store: upload.NewRepository(pool),
		Limits: upload.Limits{AudioBytes: cfg.StorageMaxAudioBytes,
			VideoBytes: cfg.StorageMaxVideoBytes, PosterBytes: cfg.StorageMaxPosterBytes}}
	// Every repository that returns an image field resolves stored
	// upload keys through this client (public base, else signed
	// GET, else omitted — never a bare key or dead Stitch URL).
	userRepo.Storage = storageClient
	eventRepo.Storage = storageClient
	roomRepo.Storage = storageClient
	giftRepo.Storage = storageClient
	creatorRepo.Storage = storageClient
	discoveryRepo.Storage = storageClient
	forumRepo.Storage = storageClient
	mediaRepo.Storage = storageClient
	streamHandler.Storage = storageClient
	// Image attach flows (avatar/banner, event poster, playlist
	// cover) verify the caller's own upload before storing its key.
	authHandler.Uploads = uploadService
	eventHandler.Uploads = uploadService
	streamHandler.PlaybackTTL = time.Duration(cfg.PlaybackTTLMinutes) * time.Minute
	creatorHandler := &creator.Handler{Creators: creatorRepo, Users: userRepo, Media: mediaRepo, Uploads: uploadService, Paystack: paystackClient, Flutterwave: flutterwaveClient}
	subscriptionHandler := &subscription.Handler{Subscriptions: subscriptionRepo}
	bookmarkHandler := &bookmark.Handler{Bookmarks: bookmarkRepo}
	notificationHandler := &notification.Handler{Notifications: notificationRepo}
	forumHandler := &forum.Handler{Forum: forumRepo}
	reportHandler := &report.Handler{Reports: reportRepo}
	discoveryHandler := &discovery.Handler{Discovery: discoveryRepo, Events: eventRepo, Forum: forumRepo, Rooms: roomRepo, Media: mediaRepo}
	mediaHandler := &media.Handler{Media: mediaRepo, Subscriptions: subscriptionRepo, Signer: signer,
		Storage: storageClient, PlaybackTTL: time.Duration(cfg.PlaybackTTLMinutes) * time.Minute,
		Uploads: uploadService}
	adminHandler := &admin.Handler{
		Users:          userRepo,
		Creators:       creatorRepo,
		Rooms:          roomRepo,
		Transactions:   txRepo,
		Reports:        reportRepo,
		Settings:       adminSettingsRepo,
		Audit:          adminAuditRepo,
		OTPs:           otpRepo,
		RefreshTokens:  refreshRepo,
		JWT:            jwtManager,
		Mailer:         mailClient,
		OTPTTL:         time.Duration(cfg.OTPTTLMinutes) * time.Minute,
		Hub:            hub,
		Paystack:       paystackClient,
		Flutterwave:    flutterwaveClient,
		CookieSameSite: cfg.CookieSameSite,
		CookieSecure:   cfg.CookieSecure,
		OTPMaxAttempts: cfg.OTPMaxAttempts,
		AdminRateLimit: adminRateLimit,
		AuthRateLimit:  authRateLimit,
		Events:         eventRepo,
		Media:          mediaRepo,
		Subscriptions:  subscriptionRepo,
		Gifts:          giftRepo,
		Uploads:        uploadService,
		MediaMTX:       mediaMTX,
	}
	uploadHandler := &upload.Handler{Service: uploadService,
		PresignTTL: time.Duration(cfg.StoragePresignTTLMinutes) * time.Minute}
	wsHandler := &ws.Handler{Hub: hub, JWT: jwtManager,
		AllowedOrigins: appmw.AllowedOrigins(cfg.FrontendBaseURL, cfg.CORSAllowedOrigins)}

	// ---- Router ----
	r := chi.NewRouter()
	r.Use(chimw.Logger)
	r.Use(chimw.Recoverer)
	r.Use(appmw.SecurityHeaders(cfg.CookieSecure))
	r.Use(appmw.ClientIPMiddleware(cfg.TrustProxy))
	// Exact origins only (FRONTEND_BASE_URL + localhost dev +
	// CORS_ALLOWED_ORIGINS) — no wildcard with credentials.
	r.Use(appmw.CORS(cfg.FrontendBaseURL, cfg.CORSAllowedOrigins))
	r.Use(appmw.MaxBodyBytes(cfg.MaxBodyBytes))

	// Health check for Render/hosts: no auth, no rate limit. Pings the
	// database so a dead DB reports unhealthy instead of serving 500s.
	r.Get("/healthz", func(w http.ResponseWriter, req *http.Request) {
		pingCtx, cancel := context.WithTimeout(req.Context(), 3*time.Second)
		defer cancel()
		w.Header().Set("Content-Type", "application/json")
		if err := pool.Ping(pingCtx); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"unhealthy","database":"unreachable"}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"ok","database":"ok"}`))
	})

	// WebSocket first, outside the 30s timeout that would kill sockets.
	r.Route("/api/v1", func(r chi.Router) {
		ws.RegisterRoutes(r, wsHandler)
		r.Group(func(r chi.Router) {
			r.Use(chimw.Timeout(30 * time.Second))
			r.Use(apiRateLimit)
			auth.RegisterRoutes(r, authHandler)
			event.RegisterRoutes(r, eventHandler, jwtManager, creatorRepo)
			payment.RegisterRoutes(r, paymentHandler, jwtManager)
			wallet.RegisterRoutes(r, walletHandler, jwtManager)
			liveroom.RegisterRoutes(r, roomHandler, mediaMTXHandler, jwtManager, creatorRepo)
			gift.RegisterRoutes(r, giftHandler, jwtManager)
			stream.RegisterRoutes(r, streamHandler, jwtManager)
			creator.RegisterRoutes(r, creatorHandler, jwtManager, creatorRepo)
			subscription.RegisterRoutes(r, subscriptionHandler, jwtManager)
			bookmark.RegisterRoutes(r, bookmarkHandler, jwtManager)
			notification.RegisterRoutes(r, notificationHandler, jwtManager)
			forum.RegisterRoutes(r, forumHandler, jwtManager)
			report.RegisterRoutes(r, reportHandler, jwtManager)
			discovery.RegisterRoutes(r, discoveryHandler, jwtManager)
			media.RegisterRoutes(r, mediaHandler, jwtManager)
			admin.RegisterRoutes(r, adminHandler, jwtManager)
			guest.RegisterRoutes(r, guestHandler)
			upload.RegisterRoutes(r, uploadHandler, jwtManager, creatorRepo)
		})
	})

	addr := ":" + cfg.Port
	log.Printf("naija-stream API server listening on %s", addr)
	// ReadHeaderTimeout/IdleTimeout blunt slow-loris style stalls.
	// No Read/WriteTimeout: they would kill long-lived WebSockets.
	server := &http.Server{
		Addr:              addr,
		Handler:           r,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	if err := server.ListenAndServe(); err != nil {
		log.Fatalf("server failed: %v", err)
	}
}
