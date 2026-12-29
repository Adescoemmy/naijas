package subscription

import (
	"github.com/go-chi/chi/v5"

	appmw "naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/token"
)

func RegisterRoutes(r chi.Router, h *Handler, jwtManager *token.JWTManager) {
	r.Get("/subscriptions/plans", h.ListPlans)
	r.With(appmw.RequireAuth(jwtManager)).Post("/subscriptions/cancel", h.Cancel)
	r.With(appmw.RequireAuth(jwtManager)).Get("/me/subscription", h.Current)
	r.With(appmw.RequireAuth(jwtManager)).Get("/me/subscription/billing", h.Billing)
}
