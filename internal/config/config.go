package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Config holds every value the app needs from the environment.
// Nothing here talks to the database or network — it just reads and parses.
type Config struct {
	Port string

	DatabaseURL string

	JWTSecret             string
	AccessTokenTTLMinutes int
	RefreshTokenTTLDays   int

	OTPTTLMinutes  int
	OTPMaxAttempts int

	SMTPHost     string
	SMTPPort     string
	SMTPUsername string
	SMTPPassword string
	SMTPFrom     string

	// Public base URL of this API — used to build gateway callback/redirect URLs.
	AppBaseURL string

	PaystackSecretKey string
	// PaystackEnabled is PAYSTACK_ENABLED. Default: on only when the
	// secret key is present and not a placeholder. Explicit false
	// disables Paystack even with a real key (Paystack-only / Flutterwave-
	// only deployments).
	PaystackEnabled bool

	FlutterwaveSecretKey  string
	FlutterwaveSecretHash string // configured in the Flutterwave dashboard, used to verify webhooks
	// FlutterwaveEnabled is FLUTTERWAVE_ENABLED, same rules as
	// PaystackEnabled. FLUTTERWAVE_ENABLED=false + empty keys is the
	// supported Paystack-only setup — no startup failure.
	FlutterwaveEnabled bool

	// Optional integrations — features stay disabled (clear 501-style
	// error) until Emmanuel supplies these provider credentials.
	GoogleClientID     string
	GoogleClientSecret string
	GoogleRedirectURL  string

	FrontendBaseURL string // for magic watch links / OAuth redirects
	CookieSameSite  string // Lax | Strict | None
	CookieSecure    bool

	// Security hardening (see STATUS.md "Security hardening").
	// CORSAllowedOrigins is CORS_ALLOWED_ORIGINS: extra exact origins
	// (comma-separated) on top of FRONTEND_BASE_URL + localhost dev.
	// Wildcards are dropped, never honoured.
	CORSAllowedOrigins string
	// TrustProxy: only true behind a proxy that overwrites
	// X-Forwarded-For; otherwise client IPs (rate limiting, audit)
	// come from the TCP peer and cannot be spoofed.
	TrustProxy bool
	// MaxBodyBytes caps JSON request bodies (uploads are presigned
	// straight to storage and never pass through here).
	MaxBodyBytes int64
	// PasswordMinLength applies to register/reset only, never login.
	PasswordMinLength int
	// Rate limiting (in-memory, single-instance). RateLimitEnabled
	// false turns every limiter off; a per-limiter limit of 0 turns
	// just that one off.
	RateLimitEnabled            bool
	AuthRateLimit               int // per IP+email, credential endpoints
	AuthRateLimitWindowMinutes  int
	APIRateLimit                int // per IP, general API
	APIRateLimitWindowMinutes   int
	AdminRateLimit              int // per IP, /admin/*
	AdminRateLimitWindowMinutes int

	PlaybackSigningSecret string // HMAC fallback signing for raw HLS URLs
	PlaybackTTLMinutes    int

	// Cloudflare Stream is optional and OFF unless
	// CLOUDFLARE_STREAM_ENABLED=true — Naija Stream's live ingest is
	// self-hosted MediaMTX (below). Keys alone no longer enable it.
	CloudflareStreamEnabled       bool
	CloudflareAccountID           string
	CloudflareAPIToken            string
	CloudflareStreamSigningKeyID  string
	CloudflareStreamSigningKeyPEM string // base64 or PEM, for signed playback JWTs
	CloudflareCustomerSubdomain   string // e.g. customer-xxxx.cloudflarestream.com

	// MediaMTX live streaming (see MEDIAMTX.md). Base URLs include
	// the /live app segment, e.g. rtmp://stream.example.com:1935/live.
	// MediaMTXEnabled: MEDIAMTX_ENABLED unset = on when the RTMP
	// publish URL, HLS base and auth secret are all set.
	MediaMTXEnabled                   bool
	MediaMTXRTMPPublishURL            string
	MediaMTXWHIPBaseURL               string
	MediaMTXHLSBaseURL                string
	MediaMTXAPIURL                    string // private control API, e.g. http://mediamtx:9997
	MediaMTXAuthSecret                string
	MediaMTXRecordingEnabled          bool
	MediaMTXRecordingPrefix           string // R2/S3 prefix, default "recordings"
	MediaMTXReplayBaseURL             string // defaults to STORAGE_PUBLIC_BASE
	MediaMTXViewerSyncIntervalSeconds int

	StorageEndpoint   string // S3/R2 endpoint, e.g. https://<account>.r2.cloudflarestorage.com
	StorageRegion     string
	StorageBucket     string
	StorageAccessKey  string
	StorageSecretKey  string
	StoragePublicBase string // public CDN base for posters/covers only
	// StoragePresignTTLMinutes is how long a presigned upload PUT URL
	// stays valid (default 15). Signed playback GETs reuse
	// PLAYBACK_TTL_MINUTES.
	StoragePresignTTLMinutes int
	// Per-kind upload size caps in bytes; 0 = built-in defaults
	// (audio 200 MiB, video 2 GiB, poster 20 MiB — internal/upload).
	StorageMaxAudioBytes  int64
	StorageMaxVideoBytes  int64
	StorageMaxPosterBytes int64
}

// Load reads configuration from environment variables, first loading a
// local .env file if one exists (see dotenv.go — real environment
// variables take precedence over .env values).
// Call this once at startup (see cmd/server/main.go).
func Load() (*Config, error) {
	if err := loadDotEnv(); err != nil {
		return nil, err
	}
	if err := checkDatabaseURL(os.Getenv("DATABASE_URL")); err != nil {
		return nil, err
	}
	cfg := &Config{
		Port:         getEnv("PORT", "8080"),
		DatabaseURL:  os.Getenv("DATABASE_URL"),
		JWTSecret:    os.Getenv("JWT_SECRET"),
		SMTPHost:     os.Getenv("SMTP_HOST"),
		SMTPPort:     getEnv("SMTP_PORT", "587"),
		SMTPUsername: os.Getenv("SMTP_USERNAME"),
		SMTPPassword: os.Getenv("SMTP_PASSWORD"),
		SMTPFrom:     os.Getenv("SMTP_FROM"),

		AppBaseURL: strings.TrimRight(strings.TrimSpace(getEnv("APP_BASE_URL", "http://localhost:8080")), "/"),

		PaystackSecretKey: strings.TrimSpace(os.Getenv("PAYSTACK_SECRET_KEY")),

		FlutterwaveSecretKey:  os.Getenv("FLUTTERWAVE_SECRET_KEY"),
		FlutterwaveSecretHash: os.Getenv("FLUTTERWAVE_SECRET_HASH"),

		GoogleClientID:     strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID")),
		GoogleClientSecret: strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_SECRET")),
		GoogleRedirectURL:  strings.TrimSpace(os.Getenv("GOOGLE_REDIRECT_URL")),

		FrontendBaseURL: strings.TrimRight(strings.TrimSpace(getEnv("FRONTEND_BASE_URL", "http://localhost:3000")), "/"),
		CookieSameSite:  getEnv("COOKIE_SAMESITE", "Lax"),
		CookieSecure:    os.Getenv("COOKIE_SECURE") == "true",

		CORSAllowedOrigins: os.Getenv("CORS_ALLOWED_ORIGINS"),
		TrustProxy:         getEnvBool("TRUST_PROXY", false),
		RateLimitEnabled:   getEnvBool("RATE_LIMIT_ENABLED", true),

		PlaybackSigningSecret: os.Getenv("PLAYBACK_SIGNING_SECRET"),

		CloudflareStreamEnabled:       getEnvBool("CLOUDFLARE_STREAM_ENABLED", false),
		CloudflareAccountID:           os.Getenv("CLOUDFLARE_ACCOUNT_ID"),
		CloudflareAPIToken:            os.Getenv("CLOUDFLARE_API_TOKEN"),
		CloudflareStreamSigningKeyID:  os.Getenv("CLOUDFLARE_STREAM_SIGNING_KEY_ID"),
		CloudflareStreamSigningKeyPEM: os.Getenv("CLOUDFLARE_STREAM_SIGNING_KEY_PEM"),
		CloudflareCustomerSubdomain:   os.Getenv("CLOUDFLARE_CUSTOMER_SUBDOMAIN"),

		MediaMTXRTMPPublishURL:   os.Getenv("MEDIAMTX_RTMP_PUBLISH_URL"),
		MediaMTXWHIPBaseURL:      os.Getenv("MEDIAMTX_WHIP_BASE_URL"),
		MediaMTXHLSBaseURL:       os.Getenv("MEDIAMTX_HLS_BASE_URL"),
		MediaMTXAPIURL:           os.Getenv("MEDIAMTX_API_URL"),
		MediaMTXAuthSecret:       os.Getenv("MEDIAMTX_AUTH_SECRET"),
		MediaMTXRecordingEnabled: getEnvBool("MEDIAMTX_RECORDING_ENABLED", true),
		MediaMTXRecordingPrefix:  getEnv("MEDIAMTX_RECORDING_R2_PREFIX", "recordings"),
		MediaMTXReplayBaseURL:    os.Getenv("MEDIAMTX_REPLAY_BASE_URL"),

		StorageEndpoint:   os.Getenv("STORAGE_ENDPOINT"),
		StorageRegion:     getEnv("STORAGE_REGION", "auto"),
		StorageBucket:     os.Getenv("STORAGE_BUCKET"),
		StorageAccessKey:  os.Getenv("STORAGE_ACCESS_KEY"),
		StorageSecretKey:  os.Getenv("STORAGE_SECRET_KEY"),
		StoragePublicBase: os.Getenv("STORAGE_PUBLIC_BASE"),
	}

	var err error
	cfg.AccessTokenTTLMinutes, err = getEnvInt("ACCESS_TOKEN_TTL_MINUTES", 15)
	if err != nil {
		return nil, err
	}
	cfg.RefreshTokenTTLDays, err = getEnvInt("REFRESH_TOKEN_TTL_DAYS", 30)
	if err != nil {
		return nil, err
	}
	cfg.OTPTTLMinutes, err = getEnvInt("OTP_TTL_MINUTES", 10)
	if err != nil {
		return nil, err
	}
	cfg.OTPMaxAttempts, err = getEnvInt("OTP_MAX_ATTEMPTS", 5)
	if err != nil {
		return nil, err
	}
	cfg.PlaybackTTLMinutes, err = getEnvInt("PLAYBACK_TTL_MINUTES", 120)
	if err != nil {
		return nil, err
	}
	maxBody, err := getEnvInt("MAX_BODY_BYTES", 1<<20)
	if err != nil {
		return nil, err
	}
	cfg.MaxBodyBytes = int64(maxBody)
	cfg.PasswordMinLength, err = getEnvInt("PASSWORD_MIN_LENGTH", 10)
	if err != nil {
		return nil, err
	}
	// Generous general limit (shared mobile NAT IPs), strict auth
	// limit (per IP+email, so NAT neighbours don't lock each other
	// out), tighter admin limit. All env-tunable; 0 disables one.
	cfg.AuthRateLimit, err = getEnvInt("AUTH_RATE_LIMIT", 20)
	if err != nil {
		return nil, err
	}
	cfg.AuthRateLimitWindowMinutes, err = getEnvInt("AUTH_RATE_LIMIT_WINDOW_MINUTES", 15)
	if err != nil {
		return nil, err
	}
	cfg.APIRateLimit, err = getEnvInt("API_RATE_LIMIT", 600)
	if err != nil {
		return nil, err
	}
	cfg.APIRateLimitWindowMinutes, err = getEnvInt("API_RATE_LIMIT_WINDOW_MINUTES", 1)
	if err != nil {
		return nil, err
	}
	cfg.AdminRateLimit, err = getEnvInt("ADMIN_RATE_LIMIT", 120)
	if err != nil {
		return nil, err
	}
	cfg.AdminRateLimitWindowMinutes, err = getEnvInt("ADMIN_RATE_LIMIT_WINDOW_MINUTES", 1)
	if err != nil {
		return nil, err
	}
	cfg.StoragePresignTTLMinutes, err = getEnvInt("STORAGE_PRESIGN_TTL_MINUTES", 15)
	if err != nil {
		return nil, err
	}
	for _, capEnv := range []struct {
		key string
		dst *int64
	}{
		{"STORAGE_MAX_AUDIO_BYTES", &cfg.StorageMaxAudioBytes},
		{"STORAGE_MAX_VIDEO_BYTES", &cfg.StorageMaxVideoBytes},
		{"STORAGE_MAX_POSTER_BYTES", &cfg.StorageMaxPosterBytes},
	} {
		n, err := getEnvInt(capEnv.key, 0)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			*capEnv.dst = int64(n)
		}
	}
	if err := checkJWTSecret(cfg.JWTSecret); err != nil {
		return nil, err
	}

	cfg.PaystackEnabled = gatewayEnabled("PAYSTACK_ENABLED", cfg.PaystackSecretKey)
	cfg.FlutterwaveEnabled = gatewayEnabled("FLUTTERWAVE_ENABLED", cfg.FlutterwaveSecretKey)

	cfg.MediaMTXViewerSyncIntervalSeconds, err = getEnvInt("MEDIAMTX_VIEWER_SYNC_INTERVAL_SECONDS", 15)
	if err != nil {
		return nil, err
	}
	// MEDIAMTX_ENABLED unset: on only when ingest is actually
	// configured. Explicit false always wins; explicit true still
	// needs the URLs + secret (mediamtx.Config.Configured checks).
	mediaMTXReady := cfg.MediaMTXRTMPPublishURL != "" &&
		cfg.MediaMTXHLSBaseURL != "" &&
		usableSecretKey(cfg.MediaMTXAuthSecret)
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MEDIAMTX_ENABLED"))) {
	case "":
		cfg.MediaMTXEnabled = mediaMTXReady
	case "true", "1", "yes", "on":
		cfg.MediaMTXEnabled = true
	default:
		cfg.MediaMTXEnabled = false
	}
	if cfg.MediaMTXReplayBaseURL == "" {
		cfg.MediaMTXReplayBaseURL = cfg.StoragePublicBase
	}

	return cfg, nil
}

// checkDatabaseURL fails startup with a clear, named error instead of
// letting pgx fall back to host=localhost with the OS username when
// DATABASE_URL is empty or still the .env.example placeholder.
func checkDatabaseURL(raw string) error {
	url := strings.TrimSpace(raw)
	if url == "" {
		return fmt.Errorf("DATABASE_URL is not set: copy .env.example to .env in the naija-stream-auth folder, set DATABASE_URL to your Supabase session-pooler URI (Supabase dashboard > Connect), then run again from that folder — or set the DATABASE_URL environment variable")
	}
	upper := strings.ToUpper(url)
	for _, marker := range []string{"YOUR_PASSWORD", "POSTGRES.XXXX", "REPLACE_ME", "REPLACE-ME"} {
		if strings.Contains(upper, marker) {
			return fmt.Errorf("DATABASE_URL is still a placeholder: replace it in .env with your real Supabase session-pooler URI, including your database password")
		}
	}
	return nil
}

// gatewayEnabled resolves a PAYSTACK_ENABLED / FLUTTERWAVE_ENABLED flag.
// Unset: enabled only when the secret key is present and not a placeholder
// from .env.example. Explicit true/false (also 1/0, yes/no, on/off) wins,
// except that true with an empty/placeholder key still stays off — there
// is no key to charge with.
func gatewayEnabled(envKey, secretKey string) bool {
	if !usableSecretKey(secretKey) {
		return false
	}
	raw := strings.TrimSpace(os.Getenv(envKey))
	if raw == "" {
		return true
	}
	switch strings.ToLower(raw) {
	case "true", "1", "yes", "on":
		return true
	case "false", "0", "no", "off":
		return false
	default:
		// A typo must not silently enable a gateway the operator meant
		// to switch off, nor break startup: treat unknown as disabled.
		return false
	}
}

// usableSecretKey mirrors payment.IsUsableSecretKey without importing the
// payment package into config.
func usableSecretKey(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	lower := strings.ToLower(key)
	for _, marker := range []string{"replace_me", "replace-me", "replace_with", "placeholder", "your_", "your-", "xxxx", "example"} {
		if strings.Contains(lower, marker) {
			return false
		}
	}
	return true
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// checkJWTSecret refuses to start with an empty or placeholder
// JWT_SECRET: every access token would be forgeable by anyone who has
// seen .env.example. A short-but-real secret still starts (main.go
// warns) so local dev is not blocked, but 32+ random characters is
// the recommendation.
func checkJWTSecret(secret string) error {
	if strings.TrimSpace(secret) == "" {
		return fmt.Errorf("JWT_SECRET is not set: set a long random value in .env (e.g. openssl rand -hex 32)")
	}
	if !usableSecretKey(secret) {
		return fmt.Errorf("JWT_SECRET is still a placeholder: set a long random value in .env (e.g. openssl rand -hex 32)")
	}
	return nil
}

func getEnvBool(key string, fallback bool) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "":
		return fallback
	case "true", "1", "yes", "on":
		return true
	case "false", "0", "no", "off":
		return false
	default:
		return fallback
	}
}

func getEnvInt(key string, fallback int) (int, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback, nil
	}
	return strconv.Atoi(raw)
}
