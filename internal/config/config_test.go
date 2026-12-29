package config

import "testing"

func TestGatewayEnabled(t *testing.T) {
	cases := []struct {
		name string
		flag string // "" means unset
		key  string
		want bool
	}{
		{"unset with real key", "", "sk_test_realkey123", true},
		{"unset with empty key", "", "", false},
		{"unset with placeholder key", "", "sk_test_replace_me", false},
		{"explicit false with real key", "false", "sk_test_realkey123", false},
		{"explicit true with real key", "true", "sk_test_realkey123", true},
		{"explicit true with empty key stays off", "true", "", false},
		{"explicit true with placeholder stays off", "true", "FLWSECK_TEST-replace_me", false},
		{"zero disables", "0", "sk_test_realkey123", false},
		{"off disables", "off", "sk_test_realkey123", false},
		{"typo disables safely", "flase", "sk_test_realkey123", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.flag == "" {
				t.Setenv("FLUTTERWAVE_ENABLED", "")
			} else {
				t.Setenv("FLUTTERWAVE_ENABLED", tc.flag)
			}
			if got := gatewayEnabled("FLUTTERWAVE_ENABLED", tc.key); got != tc.want {
				t.Errorf("gatewayEnabled(%q, key) = %v, want %v", tc.flag, got, tc.want)
			}
		})
	}
}

// Paystack-only setup: Flutterwave flag off + empty keys must load fine.
func TestLoadPaystackOnly(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgresql://postgres.abc:secret@aws-0.pooler.supabase.com:5432/postgres")
	t.Setenv("JWT_SECRET", "test-jwt-secret-that-is-long-enough-0123456789")
	t.Setenv("PAYSTACK_SECRET_KEY", "sk_test_realkey123")
	t.Setenv("FLUTTERWAVE_ENABLED", "false")
	t.Setenv("FLUTTERWAVE_SECRET_KEY", "")
	t.Setenv("FLUTTERWAVE_SECRET_HASH", "")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.PaystackEnabled {
		t.Error("Paystack should be enabled")
	}
	if cfg.FlutterwaveEnabled {
		t.Error("Flutterwave should be disabled")
	}
}

// Security defaults must be safe with no new env vars set, and a
// placeholder JWT_SECRET must refuse to start.
func TestLoadSecurityDefaults(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgresql://postgres.abc:secret@aws-0.pooler.supabase.com:5432/postgres")
	t.Setenv("JWT_SECRET", "test-jwt-secret-that-is-long-enough-0123456789")
	for _, key := range []string{
		"RATE_LIMIT_ENABLED", "AUTH_RATE_LIMIT", "API_RATE_LIMIT",
		"ADMIN_RATE_LIMIT", "TRUST_PROXY", "MAX_BODY_BYTES", "PASSWORD_MIN_LENGTH",
	} {
		t.Setenv(key, "")
	}
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.RateLimitEnabled || cfg.AuthRateLimit != 20 || cfg.APIRateLimit != 600 || cfg.AdminRateLimit != 120 {
		t.Errorf("rate limit defaults wrong: %+v", cfg)
	}
	if cfg.TrustProxy {
		t.Error("TRUST_PROXY must default off")
	}
	if cfg.MaxBodyBytes != 1<<20 || cfg.PasswordMinLength != 10 {
		t.Errorf("body/password defaults wrong: %d %d", cfg.MaxBodyBytes, cfg.PasswordMinLength)
	}
}

func TestLoadRejectsPlaceholderJWTSecret(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgresql://postgres.abc:secret@aws-0.pooler.supabase.com:5432/postgres")
	for _, secret := range []string{"", "replace_with_a_long_random_secret"} {
		t.Setenv("JWT_SECRET", secret)
		if _, err := Load(); err == nil {
			t.Errorf("Load with JWT_SECRET=%q should fail", secret)
		}
	}
}
