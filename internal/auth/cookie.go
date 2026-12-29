package auth

import (
	"net/http"
	"strings"
	"time"
)

// refreshCookieName / refreshCookiePath: the cookie is scoped to the auth
// endpoints only, so the browser never sends the refresh token to ordinary
// API calls — only to /auth/refresh and /auth/logout, which need it.
const (
	refreshCookieName = "refresh_token"
	refreshCookiePath = "/api/v1/auth"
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

// setRefreshCookie stores the raw refresh token in an HttpOnly cookie so
// the frontend does not have to keep it in JS-readable storage. The token
// is still returned in the JSON body too, for non-browser clients.
func (h *Handler) setRefreshCookie(w http.ResponseWriter, rawRefresh string) {
	secure := h.CookieSecure
	// Browsers reject SameSite=None cookies without Secure, so force it on
	// rather than silently issuing a cookie that will never be stored.
	if h.sameSiteMode() == http.SameSiteNoneMode {
		secure = true
	}
	cookie := &http.Cookie{
		Name:     refreshCookieName,
		Value:    rawRefresh,
		Path:     refreshCookiePath,
		HttpOnly: true,
		Secure:   secure,
		SameSite: h.sameSiteMode(),
	}
	if h.RefreshTokenTTL > 0 {
		cookie.MaxAge = int(h.RefreshTokenTTL / time.Second)
		cookie.Expires = time.Now().Add(h.RefreshTokenTTL)
	}
	http.SetCookie(w, cookie)
}

// clearRefreshCookie expires the cookie immediately (logout, or a refresh
// token that turned out to be invalid/revoked/expired).
func (h *Handler) clearRefreshCookie(w http.ResponseWriter) {
	secure := h.CookieSecure
	if h.sameSiteMode() == http.SameSiteNoneMode {
		secure = true
	}
	http.SetCookie(w, &http.Cookie{
		Name:     refreshCookieName,
		Value:    "",
		Path:     refreshCookiePath,
		HttpOnly: true,
		Secure:   secure,
		SameSite: h.sameSiteMode(),
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
	})
}

// refreshTokenFromCookie returns the cookie's refresh token, or "".
func refreshTokenFromCookie(r *http.Request) string {
	cookie, err := r.Cookie(refreshCookieName)
	if err != nil {
		return ""
	}
	return cookie.Value
}
