package gift

import (
	"github.com/go-chi/chi/v5"

	appmw "naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/token"
)

// RegisterRoutes mounts the public catalog endpoint and the authenticated
// send-gift endpoint at /live-rooms/{roomID}/gifts, matching the spec exactly.
func RegisterRoutes(r chi.Router, h *Handler, jwtManager *token.JWTManager) {
	r.Get("/gifts/catalog", h.ListCatalog)

	r.Route("/live-rooms/{roomID}/gifts", func(r chi.Router) {
		r.Use(appmw.RequireAuth(jwtManager))
		r.Post("/", h.SendGift)
	})
}
