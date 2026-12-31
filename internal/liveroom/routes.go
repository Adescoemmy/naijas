package liveroom

import (
	"github.com/go-chi/chi/v5"

	"naija-stream-auth/internal/creator"
	appmw "naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/token"
)

// RegisterRoutes mounts creator-only room lifecycle endpoints, gated by the
// KYC-checking RequireCreator middleware. Room *creation* lives at
// POST /creator/live/setup per the spec's Creator Studio group; go-live/end
// stay under /live-rooms/{roomID}/... since the spec doesn't define separate
// paths for those — flagged here as an extension rather than silently assumed.
func RegisterRoutes(r chi.Router, h *Handler, mediaMTX *MediaMTXHandler, jwtManager *token.JWTManager, creatorRepo *creator.Repository) {
	// MediaMTX server-to-server webhooks: no user auth, each call
	// carries the MEDIAMTX_AUTH_SECRET (header or ?secret=). They sit
	// under /webhooks/ so the general rate limiter exempts them.
	if mediaMTX != nil {
		r.Post("/webhooks/mediamtx/auth", mediaMTX.Auth)
		r.Post("/webhooks/mediamtx/event", mediaMTX.Event)
		r.Post("/webhooks/mediamtx/recording-complete", mediaMTX.RecordingComplete)
	}

	r.Route("/creator/live", func(r chi.Router) {
		r.Use(appmw.RequireAuth(jwtManager))
		r.Use(appmw.RequireCreator(creatorRepo))
		r.Post("/setup", h.Create)
	})

	// Public room browsing (OptionalAuth so policy_accepted/liked/
	// bookmarked/following can be answered for signed-in callers).
	r.With(appmw.OptionalAuth(jwtManager)).Get("/live-rooms", h.List)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/live-rooms/{roomID}", h.Detail)
	// Live comments are public to read; posting needs auth (below).
	r.With(appmw.OptionalAuth(jwtManager)).Get("/live-rooms/{roomID}/chat", h.ListChat)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/live-rooms/{roomID}/comments", h.ListChat)
	// Event comments: the event's room chat by event id/slug.
	r.With(appmw.OptionalAuth(jwtManager)).Get("/events/{slug}/comments", h.ListEventComments)
	r.With(appmw.RequireAuth(jwtManager)).Post("/events/{id}/comments", h.PostEventComment)

	r.Route("/live-rooms/{roomID}", func(r chi.Router) {
		r.Use(appmw.RequireAuth(jwtManager))

		// Chat is for any authenticated viewer; the handler itself
		// enforces policy/blocked/keyword gates, and pin checks room
		// ownership. It must not sit behind RequireCreator.
		r.Post("/chat", h.PostChat)
		r.Post("/comments", h.PostChat)
		r.Post("/policy-accept", h.AcceptChatPolicy)
		r.Post("/chat/{msgID}/pin", h.PinChat)
		r.Post("/comments/{commentID}/pin", h.PinChat)
		// Like/unlike + follow/unfollow the creator, from the viewer.
		r.Post("/like", h.LikeRoom)
		r.Delete("/like", h.UnlikeRoom)
		r.Post("/follow", h.FollowRoomCreator)
		r.Delete("/follow", h.UnfollowRoomCreator)
		// Moderation: delete a message (room creator or author),
		// block/unblock a viewer (room creator; checked in handler).
		r.Delete("/chat/{msgID}", h.DeleteComment)
		r.Delete("/comments/{commentID}", h.DeleteComment)
		r.Post("/blocked-users", h.BlockRoomUser)
		r.Delete("/blocked-users/{userID}", h.UnblockRoomUser)

		r.Group(func(r chi.Router) {
			r.Use(appmw.RequireCreator(creatorRepo))
			r.Post("/go-live", h.GoLive)
			r.Post("/end", h.End)
		})
	})
}
