package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Plain-http LAN (phone at http://10.x.x.x:3000): even with production
// COOKIE_SECURE=true / SameSite=None config, the refresh cookie must be
// storable by the browser or stay-signed-in silently breaks.
func TestRefreshCookiePlainHttpLAN(t *testing.T) {
	h := &Handler{CookieSameSite: "None", CookieSecure: true, RefreshTokenTTL: time.Hour}
	for _, host := range []string{"10.69.191.32:8080", "192.168.1.5:8080", "172.16.0.9:8080", "localhost:8080", "mymac.local:8080"} {
		req := httptest.NewRequest(http.MethodPost, "http://"+host+"/api/v1/auth/login", nil)
		rec := httptest.NewRecorder()
		h.setRefreshCookieFor(rec, req, "raw-token", true)
		cookie := rec.Result().Cookies()[0]
		if cookie.Secure {
			t.Fatalf("%s: Secure cookie would be dropped on plain http", host)
		}
		if cookie.SameSite != http.SameSiteLaxMode {
			t.Fatalf("%s: SameSite = %v, want Lax downgrade from None", host, cookie.SameSite)
		}
		if cookie.MaxAge <= 0 {
			t.Fatalf("%s: persistent cookie lost MaxAge", host)
		}
	}
}

// Public https keeps the configured Secure + SameSite=None attributes.
func TestRefreshCookiePublicHttpsKeepsConfig(t *testing.T) {
	h := &Handler{CookieSameSite: "None", CookieSecure: true, RefreshTokenTTL: time.Hour}
	req := httptest.NewRequest(http.MethodPost, "https://api.naijastream.example/api/v1/auth/login", nil)
	rec := httptest.NewRecorder()
	h.setRefreshCookieFor(rec, req, "raw-token", true)
	cookie := rec.Result().Cookies()[0]
	if !cookie.Secure || cookie.SameSite != http.SameSiteNoneMode {
		t.Fatalf("https cookie = %+v, want Secure SameSite=None", cookie)
	}
	// Behind a TLS-terminating proxy the forwarded proto also wins.
	req = httptest.NewRequest(http.MethodPost, "http://10.0.0.5:8080/api/v1/auth/login", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	rec = httptest.NewRecorder()
	h.setRefreshCookieFor(rec, req, "raw-token", true)
	cookie = rec.Result().Cookies()[0]
	if !cookie.Secure || cookie.SameSite != http.SameSiteNoneMode {
		t.Fatalf("proxied https cookie = %+v, want Secure SameSite=None", cookie)
	}
}
