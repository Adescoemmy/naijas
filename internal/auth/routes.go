package auth

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	appmw "naija-stream-auth/internal/middleware"
)

// RegisterRoutes mounts all auth endpoints, matching the spec's exact paths.
// RequireAuth needs the handler's own JWT manager, so it's read off h.JWT
// rather than passed separately.
//
// The credential endpoints (register, verify, resend, login, forgot,
// reset, OAuth) sit behind h.AuthRateLimit when main.go wires one —
// per IP+email, so password/OTP guessing and inbox spam are capped
// without locking out everyone behind a shared NAT IP. Refresh and
// logout are not limited there: they present a high-entropy token,
// and the general API limiter still covers them.
func RegisterRoutes(r chi.Router, h *Handler) {
	limited := func(handler http.HandlerFunc) http.HandlerFunc {
		if h.AuthRateLimit == nil {
			return handler
		}
		return h.AuthRateLimit(handler).ServeHTTP
	}

	r.Route("/auth", func(r chi.Router) {
		r.Post("/register", limited(h.Register))
		r.Post("/verify-email", limited(h.VerifyEmail))
		r.Post("/resend-verification", limited(h.ResendVerification))
		r.Post("/login", limited(h.Login))
		r.Post("/refresh", h.Refresh)
		r.Post("/forgot-password", limited(h.ForgotPassword))
		r.Post("/reset-password", limited(h.ResetPassword))
		r.With(appmw.RequireAuth(h.JWT)).Post("/logout", h.Logout)
		r.Post("/oauth/google", limited(h.GoogleOAuth))
		// Sessions live under /auth so the refresh cookie (Path=
		// /api/v1/auth) is sent and the current device is identifiable.
		r.Group(func(r chi.Router) {
			r.Use(appmw.RequireAuth(h.JWT))
			r.Get("/sessions", h.ListSessions)
			r.Delete("/sessions/{id}", h.RevokeSession)
		})
	})

	r.Group(func(r chi.Router) {
		r.Use(appmw.RequireAuth(h.JWT))
		r.Get("/me", h.GetMe)
		r.Patch("/me", h.UpdateMe)
		r.Post("/me/password", h.ChangePassword)
		r.Post("/me/2fa", h.SetTwoFactor)
		r.Patch("/me/preferences", h.UpdatePreferences)
		r.Get("/me/blocked-users", h.ListBlockedUsers)
		r.Post("/me/blocked-users", h.BlockUser)
		r.Delete("/me/blocked-users/{id}", h.UnblockUser)
		r.Get("/me/export", h.ExportData)
		r.Post("/me/export", h.ExportData)
		r.Delete("/me/downloads/{id}", h.DeleteDownload)
	})
}
