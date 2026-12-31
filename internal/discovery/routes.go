package discovery

import (
	"github.com/go-chi/chi/v5"

	appmw "naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/token"
)

func RegisterRoutes(r chi.Router, h *Handler, jwtManager *token.JWTManager) {
	// Public browsing: OptionalAuth lets guests in while still attaching
	// the caller's identity when they happen to be signed in.
	r.With(appmw.OptionalAuth(jwtManager)).Get("/home", h.Home)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/charts/weekly", h.WeeklyCharts)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/search", h.Search)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/creators", h.ListCreators)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/creators/{handle}", h.CreatorDetail)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/creators/{handle}/posts", h.CreatorPosts)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/venues", h.Venues)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/landing", h.Landing)
	r.Post("/newsletter/subscribe", h.SubscribeNewsletter)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/artists/{handle}", h.Artist)

	r.Group(func(r chi.Router) {
		r.Use(appmw.RequireAuth(jwtManager))
		r.Get("/me/following", h.Following)
		r.Post("/creators/{id}/follow", h.Follow)
		r.Delete("/creators/{id}/follow", h.Unfollow)
		r.Post("/shares/redirect", h.ShareRedirect)
	})
}
