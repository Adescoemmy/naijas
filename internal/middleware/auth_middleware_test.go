package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"naija-stream-auth/internal/token"
)

func TestRequireMFA(t *testing.T) {
	m := token.NewJWTManager("test-secret", time.Minute)
	id := uuid.New()
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	handler := RequireAuth(m)(RequireRole("moderator", "finance_admin", "super_admin")(RequireMFA()(ok)))

	plain, _ := m.GenerateAccessToken(id, "super_admin")
	req := httptest.NewRequest(http.MethodGet, "/admin/overview", nil)
	req.Header.Set("Authorization", "Bearer "+plain)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("plain admin-role token: got %d, want 403", rec.Code)
	}

	admin, _ := m.GenerateAccessTokenWithMFA(id, "super_admin", true)
	req = httptest.NewRequest(http.MethodGet, "/admin/overview", nil)
	req.Header.Set("Authorization", "Bearer "+admin)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("mfa token: got %d, want 200", rec.Code)
	}

	// Finance scoping: a moderator with MFA still cannot refund.
	financeOnly := RequireRole("finance_admin", "super_admin")(ok)
	req = httptest.NewRequest(http.MethodPost, "/admin/transactions/x/refund", nil)
	req = req.WithContext(context.WithValue(req.Context(), ContextKeyRole, "moderator"))
	rec = httptest.NewRecorder()
	financeOnly.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("moderator refund: got %d, want 403", rec.Code)
	}
}

func TestRequireAuthErrorCodes(t *testing.T) {
	m := token.NewJWTManager("test-secret", time.Minute)
	expired := token.NewJWTManager("test-secret", -time.Minute)
	id := uuid.New()
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	handler := RequireAuth(m)(ok)

	cases := []struct {
		name   string
		header string
		code   string
	}{
		{"missing header", "", "UNAUTHORIZED"},
		{"wrong scheme", "Basic abc", "UNAUTHORIZED"},
		{"empty bearer", "Bearer ", "UNAUTHORIZED"},
		{"literal null", "Bearer null", "UNAUTHORIZED"},
		{"garbage token", "Bearer not-a-jwt", "UNAUTHORIZED"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/me", nil)
		if tc.header != "" {
			req.Header.Set("Authorization", tc.header)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"`+tc.code+`"`) {
			t.Fatalf("%s: got %d %s, want 401 %s", tc.name, rec.Code, rec.Body.String(), tc.code)
		}
		if strings.Contains(rec.Body.String(), "malformed") {
			t.Fatalf("%s: raw header complaint leaked: %s", tc.name, rec.Body.String())
		}
	}

	stale, _ := expired.GenerateAccessToken(id, "viewer")
	req := httptest.NewRequest(http.MethodGet, "/me", nil)
	req.Header.Set("Authorization", "Bearer "+stale)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"TOKEN_EXPIRED"`) {
		t.Fatalf("expired token: got %d %s, want 401 TOKEN_EXPIRED", rec.Code, rec.Body.String())
	}

	// Lowercase scheme + stray whitespace still authenticates.
	fresh, _ := m.GenerateAccessToken(id, "viewer")
	req = httptest.NewRequest(http.MethodGet, "/me", nil)
	req.Header.Set("Authorization", "bearer  "+fresh+" ")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("lowercase bearer: got %d, want 200", rec.Code)
	}
}

func TestOptionalAuthGuestOnBadHeader(t *testing.T) {
	m := token.NewJWTManager("test-secret", time.Minute)
	expired := token.NewJWTManager("test-secret", -time.Minute)
	stale, _ := expired.GenerateAccessToken(uuid.New(), "viewer")
	handler := OptionalAuth(m)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := UserID(r); ok {
			t.Error("guest request must not carry a user id")
		}
		w.WriteHeader(http.StatusOK)
	}))
	for _, header := range []string{"", "Basic abc", "Bearer null", "Bearer garbage", "Bearer " + stale} {
		req := httptest.NewRequest(http.MethodGet, "/events", nil)
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("header %q: got %d, want 200 guest", header, rec.Code)
		}
	}
}
