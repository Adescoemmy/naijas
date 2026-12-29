package middleware

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/token"
)

type contextKey string

const (
	ContextKeyUserID contextKey = "user_id"
	ContextKeyRole   contextKey = "role"
	ContextKeyMFA    contextKey = "mfa"
)

// RequireAuth reads the "Authorization: Bearer <token>" header, verifies the
// JWT, and attaches user_id/role to the request context. Not used by the
// auth endpoints themselves — only by every route that needs to know who's calling.
func RequireAuth(jwtManager *token.JWTManager) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rawToken, ok := bearerToken(r)
			if !ok {
				// No usable credential at all. UNAUTHORIZED (not a raw
				// header complaint) so the frontend can try its refresh
				// cookie once, then send the user to sign in.
				httputil.ErrorCode(w, http.StatusUnauthorized, "UNAUTHORIZED", "sign in to continue")
				return
			}

			claims, err := jwtManager.ParseAccessToken(rawToken)
			if err != nil {
				if errors.Is(err, token.ErrTokenExpired) {
					// TOKEN_EXPIRED: the frontend catches this, calls
					// POST /auth/refresh once and retries the request.
					httputil.ErrorCode(w, http.StatusUnauthorized, "TOKEN_EXPIRED", "your session has expired")
					return
				}
				httputil.ErrorCode(w, http.StatusUnauthorized, "UNAUTHORIZED", "sign in to continue")
				return
			}

			ctx := context.WithValue(r.Context(), ContextKeyUserID, claims.UserID)
			ctx = context.WithValue(ctx, ContextKeyRole, claims.Role)
			ctx = context.WithValue(ctx, ContextKeyMFA, claims.MFA)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RequireRole wraps RequireAuth's output to additionally check the caller's
// role is one of the allowed values — use for creator/admin-only routes later.
func RequireRole(allowed ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			role, _ := r.Context().Value(ContextKeyRole).(string)
			for _, a := range allowed {
				if role == a {
					next.ServeHTTP(w, r)
					return
				}
			}
			httputil.Error(w, http.StatusForbidden, "you do not have permission to perform this action")
		})
	}
}

// RequireCreator matches the spec's RequireCreator middleware exactly:
// every /creator/* route (and Go Live) must have role == 'creator' AND
// kyc_status == 'approved'. An unapproved or never-applied user gets
// 403 CREATOR_REQUIRED with action_url pointing them at /studio/apply —
// not a generic 403, since the frontend needs that specific shape to know
// to redirect to the apply flow rather than just showing an error.
// Mount this AFTER RequireAuth (it reads the user id RequireAuth sets).
// CreatorChecker is satisfied by creator.Repository; an interface here
// avoids an import cycle (creator routes import this middleware).
type CreatorChecker interface {
	KYCStatus(ctx context.Context, userID uuid.UUID) (string, error)
}

func RequireCreator(creatorRepo CreatorChecker) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			role, _ := r.Context().Value(ContextKeyRole).(string)
			if role != "creator" {
				httputil.ErrorCodeWithAction(w, http.StatusForbidden, "CREATOR_REQUIRED", "you must be an approved creator to do this", "/studio/apply")
				return
			}

			userID, ok := r.Context().Value(ContextKeyUserID).(uuid.UUID)
			if !ok {
				httputil.ErrorCode(w, http.StatusUnauthorized, "UNAUTHORIZED", "sign in to continue")
				return
			}

			status, err := creatorRepo.KYCStatus(r.Context(), userID)
			if err != nil || status != "approved" {
				httputil.ErrorCodeWithAction(w, http.StatusForbidden, "CREATOR_REQUIRED", "your creator application is not yet approved", "/studio/apply")
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// OptionalAuth attaches user_id/role when a valid Bearer token is present,
// but lets guests through — for public browsing endpoints.
func OptionalAuth(jwtManager *token.JWTManager) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Missing, malformed or expired credentials all mean "guest"
			// here — public endpoints must never 401 over a stale header.
			if rawToken, ok := bearerToken(r); ok {
				if claims, err := jwtManager.ParseAccessToken(rawToken); err == nil {
					ctx := context.WithValue(r.Context(), ContextKeyUserID, claims.UserID)
					ctx = context.WithValue(ctx, ContextKeyRole, claims.Role)
					ctx = context.WithValue(ctx, ContextKeyMFA, claims.MFA)
					r = r.WithContext(ctx)
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// bearerToken extracts the token from "Authorization: Bearer <token>".
// The scheme is case-insensitive per RFC 7235 and stray whitespace is
// trimmed; anything else (missing header, other schemes, empty token,
// literal "null"/"undefined" from sloppy clients) reports not-ok.
func bearerToken(r *http.Request) (string, bool) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	scheme, rawToken, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" || rawToken == "null" || rawToken == "undefined" {
		return "", false
	}
	return rawToken, true
}

// UserID returns the authenticated user id, if any.
func UserID(r *http.Request) (uuid.UUID, bool) {
	id, ok := r.Context().Value(ContextKeyUserID).(uuid.UUID)
	return id, ok
}

// RequireMFA additionally requires the mfa claim that only the admin
// login flow (password + OTP) mints. Mount after RequireAuth+RequireRole
// on /admin/* so a plain /auth/login token for an admin-role account —
// which never proved the second factor — cannot reach the console.
func RequireMFA() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mfa, _ := r.Context().Value(ContextKeyMFA).(bool)
			if !mfa {
				httputil.ErrorCode(w, http.StatusForbidden, "MFA_REQUIRED", "admin access requires signing in through the admin login with MFA")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
