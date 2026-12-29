package middleware

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func okHandler(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

func TestRateLimitBlocksAfterLimitWithRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	l := &rateLimiter{
		cfg:     RateLimitConfig{Limit: 3, Window: time.Minute},
		buckets: make(map[string]*rateBucket),
		now:     func() time.Time { return now },
	}
	handler := l.middleware(http.HandlerFunc(okHandler))

	for i := 0; i < 3; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{}`))
		req.RemoteAddr = "203.0.113.7:1234"
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("request %d: got %d, want 200", i+1, rec.Code)
		}
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{}`))
	req.RemoteAddr = "203.0.113.7:1234"
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("over-limit request: got %d, want 429", rec.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != "60" {
		t.Errorf("Retry-After = %q, want 60", got)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["code"] != "RATE_LIMITED" || body["error"] == "" {
		t.Errorf("429 body = %s, want {error, code:RATE_LIMITED}", rec.Body.String())
	}

	// A different IP has its own bucket.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{}`))
	req.RemoteAddr = "198.51.100.9:1234"
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("different IP: got %d, want 200", rec.Code)
	}

	// Window reset lets the first IP through again.
	now = now.Add(61 * time.Second)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{}`))
	req.RemoteAddr = "203.0.113.7:1234"
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("after window reset: got %d, want 200", rec.Code)
	}
}

func TestRateLimitKeysByEmailAndRestoresBody(t *testing.T) {
	handler := RateLimit(RateLimitConfig{Limit: 1, Window: time.Minute, KeyByEmail: true})(
		http.HandlerFunc(okHandler))

	post := func(email string) *httptest.ResponseRecorder {
		payload := `{"email":"` + email + `","password":"whatever123"}`
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(payload))
		req.RemoteAddr = "203.0.113.7:1234"
		handler.ServeHTTP(rec, req)
		return rec
	}

	first := post("Ada@Example.com")
	if first.Code != http.StatusOK {
		t.Fatalf("first: got %d", first.Code)
	}
	// Body must reach the handler byte-for-byte.
	if !strings.Contains(first.Body.String(), `"password":"whatever123"`) {
		t.Errorf("handler body was not restored: %s", first.Body.String())
	}
	// Same account (case-insensitive), same IP: limited.
	if rec := post("ada@example.com"); rec.Code != http.StatusTooManyRequests {
		t.Errorf("same email: got %d, want 429", rec.Code)
	}
	// Different account behind the same NAT IP: not limited.
	if rec := post("bola@example.com"); rec.Code != http.StatusOK {
		t.Errorf("different email same IP: got %d, want 200", rec.Code)
	}
}

func TestRateLimitSkipPrefixesAndDisabled(t *testing.T) {
	handler := RateLimit(RateLimitConfig{
		Limit: 1, Window: time.Minute, SkipPathPrefixes: []string{"/api/v1/webhooks/"},
	})(http.HandlerFunc(okHandler))
	for i := 0; i < 5; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/paystack", strings.NewReader(`{}`))
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("webhook %d: got %d, want 200 (exempt)", i, rec.Code)
		}
	}

	disabled := RateLimit(RateLimitConfig{Limit: 0, Window: time.Minute})(http.HandlerFunc(okHandler))
	for i := 0; i < 5; i++ {
		rec := httptest.NewRecorder()
		disabled.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/events", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("disabled limiter request %d: got %d", i, rec.Code)
		}
	}
}
