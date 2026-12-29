package middleware

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/cors"
)

// AllowedOrigins builds the exact CORS origin allowlist: the configured
// frontend origin, the two local-dev origins, and any extra exact
// origins from CORS_ALLOWED_ORIGINS (comma-separated, e.g. a Vercel
// preview URL).
//
// There is deliberately no wildcard — not even "*.vercel.app", which
// the old config allowed: with credentials enabled, any site anyone
// deploys to a shared preview domain could then make credentialed
// calls to this API from a signed-in user's browser. Preview origins
// must be listed one by one in CORS_ALLOWED_ORIGINS instead. Entries
// containing "*" are dropped rather than honoured.
func AllowedOrigins(frontendBaseURL, extraCSV string) []string {
	seen := make(map[string]bool)
	var origins []string
	add := func(raw string) {
		origin := normalizeOrigin(raw)
		if origin == "" || seen[origin] {
			return
		}
		seen[origin] = true
		origins = append(origins, origin)
	}
	add(frontendBaseURL)
	add("http://localhost:3000")
	add("http://127.0.0.1:3000")
	for _, extra := range strings.Split(extraCSV, ",") {
		add(extra)
	}
	return origins
}

// normalizeOrigin reduces a configured URL to scheme://host[:port],
// or "" when it is not a usable exact origin (missing scheme/host, or
// a wildcard).
func normalizeOrigin(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.Contains(raw, "*") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// CORS is the credentialed CORS middleware for the exact origins in
// AllowedOrigins. go-chi/cors echoes an allowed Origin back (never
// "*"), sends Vary: Origin, and answers preflights itself.
func CORS(frontendBaseURL, extraCSV string) func(http.Handler) http.Handler {
	return cors.Handler(cors.Options{
		AllowedOrigins:   AllowedOrigins(frontendBaseURL, extraCSV),
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type"},
		AllowCredentials: true,
		MaxAge:           300,
	})
}
