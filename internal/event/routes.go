package event

import (
	"github.com/go-chi/chi/v5"

	"naija-stream-auth/internal/creator"
	appmw "naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/token"
)

// RegisterRoutes mounts public event-browsing routes, viewer waitlist
// actions, GET /me/events, and creator-only management routes under
// /creator/events (KYC-gated).
func RegisterRoutes(r chi.Router, h *Handler, jwtManager *token.JWTManager, creatorRepo *creator.Repository) {
	r.Route("/events", func(r chi.Router) {
		// Public browsing (see discovery routes): guests allowed,
		// signed-in callers recognised via OptionalAuth.
		r.With(appmw.OptionalAuth(jwtManager)).Get("/", h.List)
		// Static segment before /{slug} so "calendar" is not read
		// as an event slug.
		r.With(appmw.OptionalAuth(jwtManager)).Get("/calendar", h.Calendar)
		r.With(appmw.OptionalAuth(jwtManager)).Get("/{slug}", h.Detail)
		// {slug} spelling on GET subroutes to match the GET tree;
		// the handler accepts a UUID there too.
		r.With(appmw.OptionalAuth(jwtManager)).Get("/{slug}/entitlement", h.Entitlement)
		r.With(appmw.OptionalAuth(jwtManager)).Get("/{slug}/reactions", h.GetReactions)

		r.Group(func(r chi.Router) {
			r.Use(appmw.RequireAuth(jwtManager))
			r.Post("/{id}/waitlist", h.JoinWaitlist)
			r.Delete("/{id}/waitlist", h.LeaveWaitlist)
			// Reactions: POST toggles (or sets with active), the
			// per-action spellings set on/off idempotently. {id}
			// accepts the slug too.
			r.Post("/{id}/reactions", h.PostReaction)
			for _, action := range []string{"like", "dislike", "share", "bookmark"} {
				r.Post("/{id}/"+action, h.SetReactionAction(action, true))
				r.Delete("/{id}/"+action, h.SetReactionAction(action, false))
			}
		})
	})

	r.With(appmw.RequireAuth(jwtManager)).Get("/me/events", h.MyEvents)
	r.With(appmw.RequireAuth(jwtManager)).Get("/me/waitlist", h.MyWaitlist)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/replays", h.ListReplays)

	// No-trailing-slash aliases: chi's Route()+"/" only matches
	// /creator/events/ exactly, and the frontend calls /creator/events.
	r.With(appmw.RequireAuth(jwtManager), appmw.RequireCreator(creatorRepo)).Get("/creator/events", h.ListOwn)
	r.With(appmw.RequireAuth(jwtManager), appmw.RequireCreator(creatorRepo)).Post("/creator/events", h.Create)

	r.Route("/creator/events", func(r chi.Router) {
		r.Use(appmw.RequireAuth(jwtManager))
		r.Use(appmw.RequireCreator(creatorRepo))
		r.Get("/", h.ListOwn)
		r.Post("/", h.Create)
		r.Patch("/{id}", h.PatchOwn)
		r.Delete("/{id}", h.DeleteOwn)
		r.Post("/{id}/tiers", h.AddTier)
	})
}
