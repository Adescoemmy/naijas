package stream

import (
	"github.com/go-chi/chi/v5"

	appmw "naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/token"
)

// RegisterRoutes mounts the three "Events & Streams" endpoints that need a
// live-stream lock/entitlement check, matching the spec's exact paths:
// GET /streams/:id/playback, POST /streams/:id/heartbeat, POST /streams/:id/like.
func RegisterRoutes(r chi.Router, h *Handler, jwtManager *token.JWTManager) {
	r.Route("/streams/{id}", func(r chi.Router) {
		r.Use(appmw.RequireAuth(jwtManager))
		r.Get("/playback", h.Playback)
		r.Post("/heartbeat", h.Heartbeat)
		r.Post("/like", h.Like)
		r.Delete("/like", h.Unlike)
	})
}
