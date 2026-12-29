package auth

import (
	"testing"
	"time"

	"naija-stream-auth/internal/otp"
)

func TestShouldSendVerificationOTP(t *testing.T) {
	now := time.Date(2026, 12, 27, 23, 30, 0, 0, time.UTC)
	consumedAt := now.Add(-time.Minute)

	cases := []struct {
		name   string
		latest *otp.Code
		want   bool
	}{
		{"no code yet", nil, true},
		{"code sent 10s ago is reused", &otp.Code{CreatedAt: now.Add(-10 * time.Second), ExpiresAt: now.Add(10 * time.Minute)}, false},
		{"code sent 59s ago is reused", &otp.Code{CreatedAt: now.Add(-59 * time.Second), ExpiresAt: now.Add(10 * time.Minute)}, false},
		{"code sent 61s ago allows a fresh one", &otp.Code{CreatedAt: now.Add(-61 * time.Second), ExpiresAt: now.Add(10 * time.Minute)}, true},
		{"expired code allows a fresh one", &otp.Code{CreatedAt: now.Add(-11 * time.Minute), ExpiresAt: now.Add(-time.Minute)}, true},
		{"consumed code allows a fresh one", &otp.Code{CreatedAt: now.Add(-10 * time.Second), ExpiresAt: now.Add(10 * time.Minute), ConsumedAt: &consumedAt}, true},
	}
	for _, tc := range cases {
		if got := shouldSendVerificationOTP(tc.latest, now); got != tc.want {
			t.Errorf("%s: shouldSendVerificationOTP = %v, want %v", tc.name, got, tc.want)
		}
	}
}
