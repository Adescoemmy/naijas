package forum

import (
	"github.com/go-chi/chi/v5"

	appmw "naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/token"
)

func RegisterRoutes(r chi.Router, h *Handler, jwtManager *token.JWTManager) {
	r.Route("/forum/posts", func(r chi.Router) {
		// Public browsing (see discovery routes); posting stays auth-only.
		r.With(appmw.OptionalAuth(jwtManager)).Get("/", h.ListPosts)
		r.With(appmw.OptionalAuth(jwtManager)).Get("/{id}", h.GetPost)
		r.Group(func(r chi.Router) {
			r.Use(appmw.RequireAuth(jwtManager))
			r.Post("/", h.CreatePost)
			r.Post("/{id}/replies", h.CreateReply)
			r.Post("/{id}/react", h.React)
		})
	})
}
