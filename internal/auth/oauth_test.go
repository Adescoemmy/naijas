package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDecideOAuthLink(t *testing.T) {
	cases := []struct {
		name       string
		linked     bool
		emailKnown bool
		want       oauthLinkAction
	}{
		{"already linked wins even if email also known", true, true, oauthUseLinkedUser},
		{"already linked, email changed at google", true, false, oauthUseLinkedUser},
		{"unlinked but email account exists", false, true, oauthLinkToEmailUser},
		{"brand new google user", false, false, oauthCreateUser},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := decideOAuthLink(tc.linked, tc.emailKnown); got != tc.want {
				t.Fatalf("decideOAuthLink(%v, %v) = %v, want %v", tc.linked, tc.emailKnown, got, tc.want)
			}
		})
	}
}

func TestValidateGoogleProfile(t *testing.T) {
	good := googleProfile{Sub: "123", Email: "a@example.com", EmailVerified: true}
	if reason := validateGoogleProfile(good, "my-client", "my-client"); reason != "" {
		t.Fatalf("valid profile rejected: %s", reason)
	}
	// Code/userinfo flow has no audience to check.
	if reason := validateGoogleProfile(good, "", "my-client"); reason != "" {
		t.Fatalf("userinfo profile rejected: %s", reason)
	}

	unverified := good
	unverified.EmailVerified = false
	if reason := validateGoogleProfile(unverified, "", "my-client"); reason == "" {
		t.Fatal("unverified email must be rejected")
	}
	if reason := validateGoogleProfile(good, "other-app", "my-client"); reason == "" {
		t.Fatal("token for a different app must be rejected")
	}
	if reason := validateGoogleProfile(googleProfile{Email: "a@example.com", EmailVerified: true}, "", "c"); reason == "" {
		t.Fatal("missing sub must be rejected")
	}
	if reason := validateGoogleProfile(googleProfile{Sub: "1", EmailVerified: true}, "", "c"); reason == "" {
		t.Fatal("missing email must be rejected")
	}
}

func TestDeriveHandle(t *testing.T) {
	cases := map[string]string{
		"emmanuel.adeyefa@gmail.com":    "emmanuel_adeyefa",
		"a+b@x.com":                     "a_b",
		"ab@x.com":                      "ab", // padded below if needed — see check
		"verylonglocalpartindeed@x.com": "verylonglocalpartind",
		"UPPER.Case@x.com":              "upper_case",
		"...@x.com":                     "user",
	}
	for email, want := range cases {
		got := deriveHandle(email)
		if email == "ab@x.com" {
			// 2 chars is under the 3-char minimum, so it gets the prefix.
			want = "user_ab"
		}
		if got != want {
			t.Errorf("deriveHandle(%q) = %q, want %q", email, got, want)
		}
		if !handleRegex.MatchString(got) {
			t.Errorf("deriveHandle(%q) = %q, does not match handle rules", email, got)
		}
	}
	if got := handleWithSuffix("verylonglocalpartind", 12); len(got) > 20 || !handleRegex.MatchString(got) {
		t.Errorf("handleWithSuffix overflowed: %q", got)
	}
}

func TestFlexBool(t *testing.T) {
	for raw, want := range map[string]bool{`true`: true, `"true"`: true, `false`: false, `"false"`: false} {
		var b flexBool
		if err := json.Unmarshal([]byte(raw), &b); err != nil || bool(b) != want {
			t.Errorf("flexBool %s = %v, %v; want %v", raw, bool(b), err, want)
		}
	}
}

func TestGoogleOAuthNotConfigured(t *testing.T) {
	h := &Handler{} // no client id, no oauth repo
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/auth/oauth/google", strings.NewReader(`{"id_token":"x"}`))
	h.GoogleOAuth(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want 501", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "OAUTH_NOT_CONFIGURED") {
		t.Fatalf("body = %s, want OAUTH_NOT_CONFIGURED code", rec.Body.String())
	}
}

func TestRefreshCookieAttributes(t *testing.T) {
	h := &Handler{CookieSameSite: "None", CookieSecure: false, RefreshTokenTTL: time.Hour}
	rec := httptest.NewRecorder()
	h.setRefreshCookie(rec, "raw-token", true)
	cookie := rec.Result().Cookies()[0]
	if !cookie.HttpOnly || cookie.Path != "/api/v1/auth" || cookie.Value != "raw-token" {
		t.Fatalf("cookie = %+v", cookie)
	}
	// SameSite=None must force Secure or browsers drop the cookie.
	if cookie.SameSite != http.SameSiteNoneMode || !cookie.Secure {
		t.Fatalf("SameSite=None cookie not Secure: %+v", cookie)
	}

	h = &Handler{CookieSameSite: "bogus", RefreshTokenTTL: time.Hour}
	rec = httptest.NewRecorder()
	h.setRefreshCookie(rec, "raw-token", true)
	if got := rec.Result().Cookies()[0].SameSite; got != http.SameSiteLaxMode {
		t.Fatalf("unknown SameSite should fall back to Lax, got %v", got)
	}

	rec = httptest.NewRecorder()
	h.clearRefreshCookie(rec)
	for _, got := range rec.Result().Cookies() {
		if got.MaxAge >= 0 || got.Value != "" {
			t.Fatalf("cleared cookie = %+v", got)
		}
	}
}

// "Keep me signed in": checked/absent = persistent cookie + companion,
// unchecked = browser-session cookie (no Max-Age/Expires) so closing the
// browser ends the session; rotation resolves the choice back from the
// companion cookie.
func TestRefreshCookiePersistenceChoice(t *testing.T) {
	h := &Handler{CookieSameSite: "Lax", RefreshTokenTTL: time.Hour}
	byName := func(rec *httptest.ResponseRecorder) map[string]*http.Cookie {
		out := map[string]*http.Cookie{}
		for _, c := range rec.Result().Cookies() {
			out[c.Name] = c
		}
		return out
	}

	rec := httptest.NewRecorder()
	h.setRefreshCookie(rec, "raw-token", true)
	cookies := byName(rec)
	if cookies[refreshCookieName].MaxAge <= 0 || cookies[refreshCookieName].Expires.IsZero() {
		t.Fatalf("persistent refresh cookie = %+v", cookies[refreshCookieName])
	}
	if got := cookies[persistenceCookieName]; got == nil || got.Value != persistencePersistent || got.MaxAge <= 0 {
		t.Fatalf("persistent companion = %+v", got)
	}

	rec = httptest.NewRecorder()
	h.setRefreshCookie(rec, "raw-token", false)
	cookies = byName(rec)
	if cookies[refreshCookieName].MaxAge != 0 || !cookies[refreshCookieName].Expires.IsZero() {
		t.Fatalf("session refresh cookie must have no Max-Age/Expires: %+v", cookies[refreshCookieName])
	}
	if got := cookies[persistenceCookieName]; got == nil || got.Value != persistenceSession || got.MaxAge != 0 {
		t.Fatalf("session companion = %+v", got)
	}

	// Rotation: companion wins over the body; absent both defaults true.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", nil)
	req.AddCookie(&http.Cookie{Name: persistenceCookieName, Value: persistenceSession})
	yes := true
	if rememberMeForRefresh(req, &yes) {
		t.Fatal("session companion must keep rotation session-only")
	}
	req = httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", nil)
	if !rememberMeForRefresh(req, nil) || rememberMeChoice(nil) != true {
		t.Fatal("absent remember_me must default to persistent")
	}
	no := false
	if rememberMeChoice(&no) || rememberMeForRefresh(req, &no) {
		t.Fatal("explicit remember_me=false must be session-only")
	}
}
