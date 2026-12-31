package wallet

import (
	"github.com/go-chi/chi/v5"

	appmw "naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/token"
)

// RegisterRoutes mounts the (authenticated) wallet balance endpoint at
// GET /me/stream-wallet, matching the spec exactly. Bundle listing and
// recharge live in the payment package under /stream-wallet/... since
// they're really checkout flows — see internal/payment/routes.go.
func RegisterRoutes(r chi.Router, h *Handler, jwtManager *token.JWTManager) {
	r.Group(func(r chi.Router) {
		r.Use(appmw.RequireAuth(jwtManager))
		r.Get("/me/stream-wallet", h.Balance)
		r.Get("/me/stream-wallet/history", h.History)
	})
}
