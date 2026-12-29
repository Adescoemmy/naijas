package bookmark

import (
	"github.com/go-chi/chi/v5"

	appmw "naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/token"
)

func RegisterRoutes(r chi.Router, h *Handler, jwtManager *token.JWTManager) {
	r.Route("/me/bookmarks", func(r chi.Router) {
		r.Use(appmw.RequireAuth(jwtManager))
		r.Get("/", h.List)
		r.Post("/", h.Add)
		r.Delete("/", h.Remove) // extension beyond the spec's listed endpoints
	})
}
