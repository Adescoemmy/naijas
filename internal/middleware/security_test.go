package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecurityHeaders(t *testing.T) {
	for _, secure := range []bool{false, true} {
		handler := SecurityHeaders(secure)(http.HandlerFunc(okHandler))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{}`)))
		h := rec.Header()
		for name, want := range map[string]string{
			"X-Content-Type-Options": "nosniff",
			"X-Frame-Options":        "DENY",
			"Referrer-Policy":        "no-referrer",
			"Cache-Control":          "no-store",
		} {
			if got := h.Get(name); got != want {
				t.Errorf("secure=%v %s = %q, want %q", secure, name, got, want)
			}
		}
		if csp := h.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") ||
			!strings.Contains(csp, "frame-ancestors 'none'") {
			t.Errorf("secure=%v CSP = %q", secure, csp)
		}
		if h.Get("Permissions-Policy") == "" {
			t.Errorf("secure=%v Permissions-Policy missing", secure)
		}
		hsts := h.Get("Strict-Transport-Security")
		if secure && !strings.Contains(hsts, "max-age=31536000") {
			t.Errorf("HSTS should be set when COOKIE_SECURE=true, got %q", hsts)
		}
		if !secure && hsts != "" {
			t.Errorf("HSTS must not be sent in plain-http dev, got %q", hsts)
		}
	}

	// Public catalogue responses stay cacheable.
	handler := SecurityHeaders(false)(http.HandlerFunc(okHandler))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/events", nil))
	if got := rec.Header().Get("Cache-Control"); got != "" {
		t.Errorf("public route Cache-Control = %q, want unset", got)
	}
}

func TestMaxBodyBytes(t *testing.T) {
	handler := MaxBodyBytes(16)(http.HandlerFunc(okHandler))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"email":"a@b.co"}`))
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized declared body: got %d, want 413", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "PAYLOAD_TOO_LARGE") {
		t.Errorf("413 body = %s", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{"ok":true}`))
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("small body: got %d, want 200", rec.Code)
	}
}

func TestCORSAllowAndDeny(t *testing.T) {
	handler := CORS("https://app.naijastream.example/", "https://preview-abc.vercel.app, https://*.vercel.app")(
		http.HandlerFunc(okHandler))

	cases := []struct {
		origin string
		allow  bool
	}{
		{"https://app.naijastream.example", true},
		{"http://localhost:3000", true},
		{"http://127.0.0.1:3000", true},
		{"https://preview-abc.vercel.app", true},
		{"https://evil.vercel.app", false}, // no wildcard subdomains
		{"https://attacker.example", false},
		{"http://localhost:4000", false},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/events", nil)
		req.Header.Set("Origin", tc.origin)
		handler.ServeHTTP(rec, req)
		got := rec.Header().Get("Access-Control-Allow-Origin")
		if tc.allow && got != tc.origin {
			t.Errorf("origin %s: ACAO = %q, want echoed origin", tc.origin, got)
		}
		if !tc.allow && got != "" {
			t.Errorf("origin %s: ACAO = %q, want none", tc.origin, got)
		}
		if got == "*" {
			t.Errorf("origin %s: wildcard ACAO with credentials", tc.origin)
		}
		if tc.allow {
			if rec.Header().Get("Access-Control-Allow-Credentials") != "true" {
				t.Errorf("origin %s: credentials not allowed", tc.origin)
			}
			if !strings.Contains(rec.Header().Get("Vary"), "Origin") {
				t.Errorf("origin %s: Vary missing Origin (%q)", tc.origin, rec.Header().Get("Vary"))
			}
		}
	}

	// Preflight from an allowed origin is answered by the middleware.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodOptions, "/api/v1/auth/login", nil)
	req.Header.Set("Origin", "http://localhost:3000")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "content-type,authorization")
	handler.ServeHTTP(rec, req)
	if rec.Header().Get("Access-Control-Allow-Origin") != "http://localhost:3000" {
		t.Errorf("preflight ACAO = %q", rec.Header().Get("Access-Control-Allow-Origin"))
	}
}

func TestAllowedOriginsDropsWildcardsAndDedupes(t *testing.T) {
	got := AllowedOrigins("http://localhost:3000", "https://*.vercel.app,not-a-url,https://x.example/path")
	want := []string{"http://localhost:3000", "http://127.0.0.1:3000", "https://x.example"}
	if len(got) != len(want) {
		t.Fatalf("AllowedOrigins = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("origin[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestClientIPTrustProxy(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.7:1234"
	req.Header.Set("X-Forwarded-For", "198.51.100.9, 10.0.0.1")
	if got := ClientIP(req, false); got != "203.0.113.7" {
		t.Errorf("trustProxy=false: got %q, want RemoteAddr IP (XFF spoofable)", got)
	}
	if got := ClientIP(req, true); got != "198.51.100.9" {
		t.Errorf("trustProxy=true: got %q, want first XFF entry", got)
	}
	req.Header.Set("X-Forwarded-For", "not-an-ip")
	if got := ClientIP(req, true); got != "203.0.113.7" {
		t.Errorf("garbage XFF: got %q, want RemoteAddr fallback", got)
	}
}
