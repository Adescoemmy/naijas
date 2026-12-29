package auth

import (
	"testing"
	"time"

	"naija-stream-auth/internal/token"
)

// Refresh rotation verdicts: a live token rotates, an expired one asks
// for a fresh login, and an already-revoked one is replay — the
// handler revokes the whole family on that verdict. The atomic
// claim (token.RevokeIfActive) covers the concurrent-presentation
// race in SQL; it needs a live database to exercise end to end.
func TestClassifyRefresh(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	revokedAt := now.Add(-time.Hour)
	cases := []struct {
		name string
		tok  *token.RefreshToken
		want refreshVerdict
	}{
		{"live", &token.RefreshToken{ExpiresAt: now.Add(time.Hour)}, refreshOK},
		{"expired", &token.RefreshToken{ExpiresAt: now.Add(-time.Hour)}, refreshExpired},
		{"revoked (reuse)", &token.RefreshToken{ExpiresAt: now.Add(time.Hour), RevokedAt: &revokedAt}, refreshReuse},
		{"revoked and expired is still reuse", &token.RefreshToken{ExpiresAt: now.Add(-time.Hour), RevokedAt: &revokedAt}, refreshReuse},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyRefresh(tc.tok, now); got != tc.want {
				t.Errorf("classifyRefresh = %v, want %v", got, tc.want)
			}
		})
	}
}
