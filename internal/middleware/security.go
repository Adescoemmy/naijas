package middleware

import (
	"context"
	"net"
	"net/http"
	"strings"

	"naija-stream-auth/internal/httputil"
)

// SecurityHeaders sets the response headers every API response should
// carry. This is a JSON API, not a website: nothing here should ever be
// framed, sniffed as another content type, or load subresources, so the
// CSP can be maximally strict. It does not break the payment callback:
// a Content-Security-Policy on a 302 response does not block the
// redirect itself, and the page the browser lands on is the frontend's,
// governed by the frontend's own headers.
//
// HSTS is only sent when secureCookies is true (COOKIE_SECURE=true).
// Sending it over plain-http local dev would be ignored by browsers at
// best and could pin a developer's localhost to https at worst.
func SecurityHeaders(secureCookies bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "DENY")
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
			if secureCookies {
				h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
			}
			// Auth and admin responses carry tokens / account data and
			// must never sit in a browser or proxy cache.
			if strings.Contains(r.URL.Path, "/auth/") || strings.Contains(r.URL.Path, "/admin/") ||
				strings.HasSuffix(r.URL.Path, "/admin/login") {
				h.Set("Cache-Control", "no-store")
			}
			next.ServeHTTP(w, r)
		})
	}
}

// MaxBodyBytes caps request bodies. Uploads never pass through this API
// (creators PUT straight to storage with a presigned URL), so every
// legitimate body here is small JSON — 1 MiB is generous. A declared
// Content-Length over the cap is rejected up front with 413; chunked
// bodies are cut off by http.MaxBytesReader, which surfaces as a decode
// error in the handler.
func MaxBodyBytes(limit int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if limit > 0 && r.Body != nil {
				if r.ContentLength > limit {
					httputil.ErrorCode(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE",
						"request body is too large")
					return
				}
				r.Body = http.MaxBytesReader(w, r.Body, limit)
			}
			next.ServeHTTP(w, r)
		})
	}
}

type clientIPContextKey struct{}

// ClientIPMiddleware records the client IP in the request context so
// rate limiting and audit logging agree on who the caller is.
//
// trustProxy must only be true when the API sits behind a proxy/load
// balancer that overwrites X-Forwarded-For (Fly/Render/Cloudflare...).
// With it on and no such proxy in front, any caller can spoof their IP
// — and with it, their rate-limit bucket and audit trail. Local dev
// and direct exposure keep it off: RemoteAddr cannot be spoofed.
func ClientIPMiddleware(trustProxy bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), clientIPContextKey{}, ClientIP(r, trustProxy))
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// ClientIP returns the caller's IP: the first X-Forwarded-For entry
// when trustProxy is on and it parses as an IP, otherwise the TCP
// peer address.
func ClientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			first := strings.TrimSpace(strings.Split(xff, ",")[0])
			if ip := net.ParseIP(first); ip != nil {
				return ip.String()
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// ClientIPFromContext returns the IP ClientIPMiddleware recorded, or
// "" when that middleware is not mounted (tests, partial wiring).
func ClientIPFromContext(ctx context.Context) string {
	ip, _ := ctx.Value(clientIPContextKey{}).(string)
	return ip
}
