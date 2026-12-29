package notification

import (
	"github.com/go-chi/chi/v5"

	appmw "naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/token"
)

func RegisterRoutes(r chi.Router, h *Handler, jwtManager *token.JWTManager) {
	r.Group(func(r chi.Router) {
		r.Use(appmw.RequireAuth(jwtManager))
		r.Get("/notifications", h.List)
		r.Post("/notifications/read", h.MarkRead)
		r.Post("/notifications/clear", h.Clear)
		r.Post("/notifications/restore", h.Restore)
		r.Post("/devices/push-token", h.RegisterPushToken)
	})
}
