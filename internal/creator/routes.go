package creator

import (
	"github.com/go-chi/chi/v5"

	appmw "naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/token"
)

// RegisterRoutes mounts /creator/apply (any logged-in viewer) plus the
// KYC-gated creator studio endpoints.
func RegisterRoutes(r chi.Router, h *Handler, jwtManager *token.JWTManager, creatorRepo *Repository) {
	r.With(appmw.RequireAuth(jwtManager)).Post("/creator/apply", h.Apply)
	r.With(appmw.RequireAuth(jwtManager)).Get("/creator/application", h.ApplicationStatus)
	// Full path, not inside the /creator group below: liveroom mounts
	// POST /creator/live/setup as a full path, and a /live/* route
	// inside the /creator subrouter is then shadowed (chi tree
	// conflict, caught by admin.TestRouteRegistration). Same pattern
	// as internal/upload's /creator/uploads/*.
	r.With(appmw.RequireAuth(jwtManager), appmw.RequireCreator(creatorRepo)).
		Post("/creator/live/rotate-key", h.RotateStreamKey)

	r.Route("/creator", func(r chi.Router) {
		r.Use(appmw.RequireAuth(jwtManager))
		r.Use(appmw.RequireCreator(creatorRepo))
		r.Get("/dashboard", h.Dashboard)
		r.Get("/analytics", h.Analytics)
		r.Post("/payouts", h.RequestPayout)
		// Ad campaigns for the creator's own events (owner-checked).
		// Singular and plural spellings both mount, per spec wording.
		r.Post("/events/{id}/ad-campaigns", h.CreateAdCampaign)
		r.Get("/events/{id}/ad-campaigns", h.ListAdCampaigns)
		r.Patch("/events/{id}/ad-campaigns/{campaignID}", h.UpdateAdCampaign)
		r.Post("/events/{id}/ad-campaign", h.CreateAdCampaign)
		r.Get("/events/{id}/ad-campaign", h.ListAdCampaigns)
		r.Patch("/events/{id}/ad-campaign/{campaignID}", h.UpdateAdCampaign)
		r.Get("/profile", h.GetProfile)
		r.Patch("/profile", h.PatchProfile)
		r.Get("/content", h.ListContent)
		r.Post("/content", h.CreateContent)
		r.Patch("/content/{id}", h.PatchContent)
		r.Delete("/content", h.DeleteContent)
		r.Delete("/content/{id}", h.DeleteContent)
		// Music albums (cover = verified poster upload; tracks join
		// via POST /content {album_id}).
		r.Get("/albums", h.ListAlbums)
		r.Post("/albums", h.CreateAlbum)
		r.Delete("/albums/{id}", h.DeleteAlbum)
		r.Get("/broadcasts", h.ListBroadcasts)
		r.Get("/broadcasts/{id}", h.GetBroadcast)
		r.Patch("/broadcasts/{id}/replay", h.PatchBroadcastReplay)
		r.Patch("/broadcasts/{id}/archive", h.PatchBroadcastArchive)
		r.Delete("/broadcasts/{id}", h.DeleteBroadcast)
		r.Get("/audience", h.Audience)
		r.Get("/blocked-users", h.ListBlockedUsers)
		r.Post("/blocked-users", h.BlockUser)
		r.Delete("/blocked-users/{id}", h.UnblockUser)
		r.Get("/moderation-keywords", h.GetModerationKeywords)
		r.Put("/moderation-keywords", h.SetModerationKeywords)
		r.Post("/moderation-keywords", h.AddModerationKeyword)
		r.Delete("/moderation-keywords/{keyword}", h.RemoveModerationKeyword)
		r.Delete("/moderation-keywords", h.RemoveModerationKeyword)
		// Studio moderation action on one chat message.
		r.Patch("/audience/comments/{id}", h.ModerateAudienceComment)
		// POST /creator/uploads/{presign,confirm} and DELETE
		// /creator/uploads live in internal/upload (its own
		// RegisterRoutes) since they need the storage config.
	})
}
