package middleware

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"naija-stream-auth/internal/httputil"
)

// RateLimitConfig configures one fixed-window rate limiter.
//
// KeyByEmail buckets by IP+email (the email is peeked from the JSON
// body and the body is restored untouched for the handler) — right for
// credential endpoints, where one attacker IP hammering many accounts
// and many IPs hammering one account both matter, and where a shared
// NAT IP (common on Nigerian mobile networks) must not lock out every
// user behind it because one of them mistyped a password.
//
// SkipPathPrefixes exempts paths entirely (payment webhooks: already
// signature-verified, and dropping one costs a real payment).
type RateLimitConfig struct {
	Limit            int           // requests per window; <= 0 disables
	Window           time.Duration // <= 0 disables
	TrustProxy       bool
	KeyByEmail       bool
	SkipPathPrefixes []string
}

type rateBucket struct {
	count   int
	resetAt time.Time
}

// rateLimiter is an in-memory fixed-window limiter.
//
// Single-instance only, like the stream lock and the WebSocket hub:
// buckets live in this process, so running N API instances multiplies
// every limit by N and a restart resets all windows. That is fine for
// the current one-instance deployment; moving to Redis (INCR + EXPIRE
// per key) is the scale-out step, and only this type needs to change.
type rateLimiter struct {
	cfg     RateLimitConfig
	mu      sync.Mutex
	buckets map[string]*rateBucket
	now     func() time.Time
}

// RateLimit returns middleware enforcing cfg. A disabled config
// (Limit or Window <= 0) is a pass-through, which is how
// RATE_LIMIT_ENABLED=false and per-limiter 0s turn limiting off.
func RateLimit(cfg RateLimitConfig) func(http.Handler) http.Handler {
	if cfg.Limit <= 0 || cfg.Window <= 0 {
		return func(next http.Handler) http.Handler { return next }
	}
	l := &rateLimiter{cfg: cfg, buckets: make(map[string]*rateBucket), now: time.Now}
	return l.middleware
}

func (l *rateLimiter) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, prefix := range l.cfg.SkipPathPrefixes {
			if strings.HasPrefix(r.URL.Path, prefix) {
				next.ServeHTTP(w, r)
				return
			}
		}
		key := ClientIP(r, l.cfg.TrustProxy)
		if l.cfg.KeyByEmail {
			if email := peekEmail(r); email != "" {
				key += "|" + email
			}
		}
		if retryAfter, limited := l.allow(key); limited {
			w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
			httputil.ErrorCode(w, http.StatusTooManyRequests, "RATE_LIMITED",
				"too many requests — please wait a moment and try again")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// allow records one request against key's window. When the window is
// already full it reports limited=true and the whole seconds until the
// window resets (at least 1, for the Retry-After header).
func (l *rateLimiter) allow(key string) (retryAfterSeconds int, limited bool) {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()

	b, ok := l.buckets[key]
	if !ok || !now.Before(b.resetAt) {
		b = &rateBucket{resetAt: now.Add(l.cfg.Window)}
		l.buckets[key] = b
		// Opportunistic sweep so one-off keys (scanners, rotating IPs)
		// cannot grow the map without bound.
		if len(l.buckets) > 4096 {
			for k, other := range l.buckets {
				if !now.Before(other.resetAt) {
					delete(l.buckets, k)
				}
			}
		}
	}
	if b.count >= l.cfg.Limit {
		seconds := int(math.Ceil(b.resetAt.Sub(now).Seconds()))
		if seconds < 1 {
			seconds = 1
		}
		return seconds, true
	}
	b.count++
	return 0, false
}

// peekEmail reads the request body to find a top-level "email" field,
// then restores the body byte-for-byte so the handler decodes exactly
// what the client sent. Any failure (no body, not JSON, no email)
// returns "" and the caller buckets by IP alone — the handler still
// gets its chance to reject the body properly. The body has already
// been capped by MaxBodyBytes upstream, so reading it whole is safe.
func peekEmail(r *http.Request) string {
	if r.Body == nil || r.Method == http.MethodGet || r.Method == http.MethodHead {
		return ""
	}
	raw, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.ContentLength = int64(len(raw))
	r.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(raw)), nil
	}
	if err != nil || len(raw) == 0 {
		return ""
	}
	var body struct {
		Email string `json:"email"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return ""
	}
	email := strings.ToLower(strings.TrimSpace(body.Email))
	if len(email) > 254 {
		email = email[:254]
	}
	return email
}
