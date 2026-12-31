package admin

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	appmw "naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/token"
)

// RegisterRoutes mounts POST /admin/login (no auth — it's how you get
// tokens in the first place) plus every other admin endpoint behind
// RequireAuth + RequireRole(moderator, finance_admin, super_admin) +
// RequireMFA. The mfa claim is only minted by the admin login's OTP step
// (and preserved across refresh), so a regular /auth/login token for an
// admin-role account cannot reach the console.
//
// Scoping inside the console: money/settings/role changes (refund,
// settings, PATCH user) are finance_admin/super_admin only; moderation
// resolve is moderator and above (all three admin roles).
func RegisterRoutes(r chi.Router, h *Handler, jwtManager *token.JWTManager) {
	// Login is a credential endpoint: same per-IP+email limiter as
	// /auth/login. The console itself gets the stricter per-IP admin
	// limiter on top of the general API limiter.
	login := h.Login
	if h.AuthRateLimit != nil {
		login = h.AuthRateLimit(http.HandlerFunc(h.Login)).ServeHTTP
	}
	r.Post("/admin/login", login)

	financeOrSuper := appmw.RequireRole("finance_admin", "super_admin")
	moderatorPlus := appmw.RequireRole(adminRoles...)

	r.Route("/admin", func(r chi.Router) {
		if h.AdminRateLimit != nil {
			r.Use(h.AdminRateLimit)
		}
		r.Use(appmw.RequireAuth(jwtManager))
		r.Use(appmw.RequireRole(adminRoles...))
		r.Use(appmw.RequireMFA())

		r.Get("/overview", h.Overview)
		r.Get("/users", h.ListUsers)
		r.Get("/users/{id}", h.GetUser)
		r.With(financeOrSuper).Patch("/users/{id}", h.UpdateUser)
		r.Get("/creators", h.ListCreators)
		r.Post("/creators/{id}/review", h.ReviewCreator)
		r.Get("/streams", h.ListStreams)
		r.Get("/streams/{id}/diagnostics", h.StreamDiagnostics)
		r.Post("/streams/{id}/terminate", h.TerminateStream)
		r.Get("/events", h.ListEvents)
		r.With(moderatorPlus).Patch("/events/{id}", h.UpdateEvent)
		r.Get("/music", h.ListMusic)
		r.With(moderatorPlus).Patch("/music/{id}", h.UpdateMusic)
		r.Get("/videos", h.ListVideos)
		r.Get("/videos/{id}/log", h.VideoLog)
		r.With(moderatorPlus).Patch("/videos/{id}", h.UpdateVideo)
		r.Get("/subscriptions", h.ListSubscriptions)
		r.Get("/subscription-plans", h.ListSubscriptionPlans)
		r.With(financeOrSuper).Post("/subscription-plans", h.CreateSubscriptionPlan)
		r.With(financeOrSuper).Patch("/subscription-plans/{code}", h.UpdateSubscriptionPlan)
		// Gift catalog + icon uploads: reads for moderators, writes
		// and uploads finance/super only (catalog pricing is money).
		r.Get("/gifts", h.ListGifts)
		r.With(financeOrSuper).Post("/gifts", h.UpsertGift)
		r.With(financeOrSuper).Put("/gifts/{code}", h.UpsertGift)
		r.With(financeOrSuper).Patch("/gifts/{code}", h.UpsertGift)
		r.With(financeOrSuper).Post("/uploads/presign", h.PresignGiftUpload)
		r.With(financeOrSuper).Post("/uploads/confirm", h.ConfirmGiftUpload)
		r.Get("/moderation", h.ListModeration)
		r.Get("/moderation/keywords", h.GetKeywords)
		r.With(moderatorPlus).Post("/moderation/keywords", h.AddKeyword)
		r.With(moderatorPlus).Put("/moderation/keywords", h.SetKeywords)
		r.With(moderatorPlus).Delete("/moderation/keywords/{keyword}", h.RemoveKeyword)
		r.With(moderatorPlus).Post("/moderation/{id}/resolve", h.ResolveModeration)
		r.Get("/transactions/export", h.ExportTransactions)
		r.With(financeOrSuper).Post("/transactions/{id}/refund", h.RefundTransaction)
		r.With(financeOrSuper).Get("/settings", h.GetSettings)
		r.With(financeOrSuper).Patch("/settings", h.UpdateSettings)
	})
}
