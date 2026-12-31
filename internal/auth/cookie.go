package auth

import (
	"net"
	"net/http"
	"strings"
	"time"
)

// refreshCookieName / refreshCookiePath: the cookie is scoped to the auth
// endpoints only, so the browser never sends the refresh token to ordinary
// API calls — only to /auth/refresh and /auth/logout, which need it.
//
// "Keep me signed in" (remember_me on login / verify-email / Google):
// checked (or absent, for older clients) issues a persistent refresh
// cookie that survives a browser restart for RefreshTokenTTL; unchecked
// issues a browser-session cookie (no Max-Age/Expires), so closing the
// browser ends the session even though the refresh token row itself is
// still within its TTL. A companion cookie records which choice was made
// with the same lifetime as the refresh cookie, so /auth/refresh rotation
// reissues the same kind of cookie instead of silently upgrading a
// session-only login to a persistent one (the browser never tells the
// server whether the cookie it sent was persistent).
const (
	refreshCookieName     = "refresh_token"
	refreshCookiePath     = "/api/v1/auth"
	persistenceCookieName = "session_persistence"
	persistencePersistent = "persistent"
	persistenceSession    = "session"
)

// sameSiteMode maps the COOKIE_SAMESITE config string to net/http's type.
// Unknown values fall back to Lax, the safe default for a first-party app.
func (h *Handler) sameSiteMode() http.SameSite {
	switch strings.ToLower(strings.TrimSpace(h.CookieSameSite)) {
	case "strict":
		return http.SameSiteStrictMode
	case "none":
		return http.SameSiteNoneMode
	default: // "lax" and anything unrecognised
		return http.SameSiteLaxMode
	}
}

// insecureLocalRequest reports a plain-http request to a LAN/loopback
// host (phone testing at http://192.168.x.x:3000 -> :8080). Browsers
// silently drop Secure cookies there, and SameSite=None requires
// Secure, so production cookie settings would break stay-signed-in on
// LAN even though the same config is correct behind HTTPS.
func insecureLocalRequest(r *http.Request) bool {
	if r == nil || r.TLS != nil {
		return false
	}
	if proto := r.Header.Get("X-Forwarded-Proto"); strings.EqualFold(proto, "https") {
		return false
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	if host == "localhost" || strings.HasSuffix(host, ".local") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast())
}

// cookieAttrs resolves Secure/SameSite for this request: config values
// normally, but never Secure (and never SameSite=None, which needs
// Secure) on plain-http LAN, where the browser would drop the cookie.
func (h *Handler) cookieAttrs(r *http.Request) (bool, http.SameSite) {
	if insecureLocalRequest(r) {
		mode := h.sameSiteMode()
		if mode == http.SameSiteNoneMode {
			mode = http.SameSiteLaxMode
		}
		return false, mode
	}
	return h.cookieSecure(), h.sameSiteMode()
}

// cookieSecure resolves the Secure attribute, forcing it on for
// SameSite=None (browsers reject None cookies without Secure, so force it
// rather than silently issuing a cookie that will never be stored).
func (h *Handler) cookieSecure() bool {
	if h.sameSiteMode() == http.SameSiteNoneMode {
		return true
	}
	return h.CookieSecure
}

// setRefreshCookie stores the raw refresh token in an HttpOnly cookie so
// the frontend does not have to keep it in JS-readable storage. The token
// is still returned in the JSON body too, for non-browser clients.
// remember=false makes it (and the persistence companion) a
// browser-session cookie: no Max-Age/Expires, gone when the browser
// closes.
func (h *Handler) setRefreshCookie(w http.ResponseWriter, rawRefresh string, remember bool) {
	h.setRefreshCookieFor(w, nil, rawRefresh, remember)
}

func (h *Handler) setRefreshCookieFor(w http.ResponseWriter, r *http.Request, rawRefresh string, remember bool) {
	secure, sameSite := h.cookieAttrs(r)
	cookie := &http.Cookie{
		Name:     refreshCookieName,
		Value:    rawRefresh,
		Path:     refreshCookiePath,
		HttpOnly: true,
		Secure:   secure,
		SameSite: sameSite,
	}
	companion := &http.Cookie{
		Name:     persistenceCookieName,
		Path:     refreshCookiePath,
		HttpOnly: true,
		Secure:   secure,
		SameSite: sameSite,
	}
	if remember {
		companion.Value = persistencePersistent
		if h.RefreshTokenTTL > 0 {
			cookie.MaxAge = int(h.RefreshTokenTTL / time.Second)
			cookie.Expires = time.Now().Add(h.RefreshTokenTTL)
			companion.MaxAge = cookie.MaxAge
			companion.Expires = cookie.Expires
		}
	} else {
		companion.Value = persistenceSession
	}
	http.SetCookie(w, cookie)
	http.SetCookie(w, companion)
}

// clearRefreshCookie expires the cookies immediately (logout, or a refresh
// token that turned out to be invalid/revoked/expired).
func (h *Handler) clearRefreshCookie(w http.ResponseWriter) {
	h.clearRefreshCookieFor(w, nil)
}

func (h *Handler) clearRefreshCookieFor(w http.ResponseWriter, r *http.Request) {
	secure, sameSite := h.cookieAttrs(r)
	for _, name := range []string{refreshCookieName, persistenceCookieName} {
		http.SetCookie(w, &http.Cookie{
			Name:     name,
			Value:    "",
			Path:     refreshCookiePath,
			HttpOnly: true,
			Secure:   secure,
			SameSite: sameSite,
			MaxAge:   -1,
			Expires:  time.Unix(0, 0),
		})
	}
}

// refreshTokenFromCookie returns the cookie's refresh token, or "".
func refreshTokenFromCookie(r *http.Request) string {
	cookie, err := r.Cookie(refreshCookieName)
	if err != nil {
		return ""
	}
	return cookie.Value
}

// rememberMeChoice resolves an explicit remember_me from a login-style
// request body; absent means the historical default, persistent.
func rememberMeChoice(requested *bool) bool {
	if requested != nil {
		return *requested
	}
	return true
}

// rememberMeForRefresh resolves the persistence choice during rotation:
// the companion cookie first (set alongside the refresh cookie, so it is
// the browser-session truth — a stale companion must never override a
// fresh login choice, which is why login uses rememberMeChoice), then an
// explicit remember_me in the refresh body, then persistent.
func rememberMeForRefresh(r *http.Request, requested *bool) bool {
	if cookie, err := r.Cookie(persistenceCookieName); err == nil {
		switch cookie.Value {
		case persistenceSession:
			return false
		case persistencePersistent:
			return true
		}
	}
	if requested != nil {
		return *requested
	}
	return true
}
