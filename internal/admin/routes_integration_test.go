package admin_test

import (
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"naija-stream-auth/internal/admin"
	"naija-stream-auth/internal/auth"
	"naija-stream-auth/internal/bookmark"
	"naija-stream-auth/internal/creator"
	"naija-stream-auth/internal/discovery"
	"naija-stream-auth/internal/event"
	"naija-stream-auth/internal/forum"
	"naija-stream-auth/internal/gift"
	"naija-stream-auth/internal/guest"
	"naija-stream-auth/internal/liveroom"
	"naija-stream-auth/internal/media"
	"naija-stream-auth/internal/notification"
	"naija-stream-auth/internal/payment"
	"naija-stream-auth/internal/report"
	"naija-stream-auth/internal/stream"
	"naija-stream-auth/internal/subscription"
	"naija-stream-auth/internal/token"
	"naija-stream-auth/internal/upload"
	"naija-stream-auth/internal/wallet"
	"naija-stream-auth/internal/ws"
)

// TestRouteRegistration mounts the FE-integration route groups on one
// router the way main.go does (nil repos: registration only) and checks
// the new endpoints exist without chi tree conflicts.
func TestRouteRegistration(t *testing.T) {
	jwtManager := token.NewJWTManager("test-secret", time.Minute)
	creatorRepo := &creator.Repository{}

	r := chi.NewRouter()
	r.Route("/api/v1", func(r chi.Router) {
		auth.RegisterRoutes(r, &auth.Handler{JWT: jwtManager})
		event.RegisterRoutes(r, &event.Handler{}, jwtManager, creatorRepo)
		payment.RegisterRoutes(r, &payment.Handler{}, jwtManager)
		liveroom.RegisterRoutes(r, &liveroom.Handler{}, &liveroom.MediaMTXHandler{}, jwtManager, creatorRepo)
		creator.RegisterRoutes(r, &creator.Handler{}, jwtManager, creatorRepo)
		subscription.RegisterRoutes(r, &subscription.Handler{}, jwtManager)
		discovery.RegisterRoutes(r, &discovery.Handler{}, jwtManager)
		media.RegisterRoutes(r, &media.Handler{}, jwtManager)
		admin.RegisterRoutes(r, &admin.Handler{JWT: jwtManager}, jwtManager)
		// Final-integration groups (MediaMTX / R2 uploads / gap closure),
		// mounted exactly as cmd/server/main.go mounts them.
		ws.RegisterRoutes(r, &ws.Handler{})
		wallet.RegisterRoutes(r, &wallet.Handler{}, jwtManager)
		gift.RegisterRoutes(r, &gift.Handler{}, jwtManager)
		stream.RegisterRoutes(r, &stream.Handler{}, jwtManager)
		bookmark.RegisterRoutes(r, &bookmark.Handler{}, jwtManager)
		notification.RegisterRoutes(r, &notification.Handler{}, jwtManager)
		forum.RegisterRoutes(r, &forum.Handler{}, jwtManager)
		report.RegisterRoutes(r, &report.Handler{}, jwtManager)
		guest.RegisterRoutes(r, &guest.Handler{})
		upload.RegisterRoutes(r, &upload.Handler{}, jwtManager, creatorRepo)
	})

	want := []string{
		"POST /api/v1/auth/resend-verification",
		"GET /api/v1/payments/paystack/callback",
		"GET /api/v1/live-rooms",
		"GET /api/v1/live-rooms/00000000-0000-0000-0000-000000000001",
		"GET /api/v1/videos",
		"GET /api/v1/videos/00000000-0000-0000-0000-000000000001",
		"GET /api/v1/replays",
		"GET /api/v1/landing",
		"GET /api/v1/artists/somehandle",
		"GET /api/v1/playlists/00000000-0000-0000-0000-000000000001",
		"GET /api/v1/me/subscription",
		"GET /api/v1/me/subscription/billing",
		"GET /api/v1/creator/profile",
		"PATCH /api/v1/creator/profile",
		"GET /api/v1/creator/content",
		"POST /api/v1/creator/content",
		"DELETE /api/v1/creator/content",
		"DELETE /api/v1/creator/content/00000000-0000-0000-0000-000000000001",
		"GET /api/v1/creator/broadcasts",
		"PATCH /api/v1/creator/broadcasts/00000000-0000-0000-0000-000000000001/replay",
		"GET /api/v1/creator/audience",
		"GET /api/v1/creator/blocked-users",
		"DELETE /api/v1/creator/blocked-users/00000000-0000-0000-0000-000000000001",
		"GET /api/v1/creator/moderation-keywords",
		"GET /api/v1/creator/events",
		"PATCH /api/v1/creator/events/00000000-0000-0000-0000-000000000001",
		"DELETE /api/v1/creator/events/00000000-0000-0000-0000-000000000001",
		"GET /api/v1/admin/creators",
		"GET /api/v1/admin/streams",
		"GET /api/v1/admin/events",
		"GET /api/v1/admin/music",
		"GET /api/v1/admin/videos",
		"GET /api/v1/admin/subscriptions",
		// Journey 7 admin actions
		"GET /api/v1/admin/users/00000000-0000-0000-0000-000000000001",
		"GET /api/v1/admin/streams/00000000-0000-0000-0000-000000000001/diagnostics",
		"PATCH /api/v1/admin/events/00000000-0000-0000-0000-000000000001",
		"PATCH /api/v1/admin/music/00000000-0000-0000-0000-000000000001",
		"GET /api/v1/admin/videos/00000000-0000-0000-0000-000000000001/log",
		"PATCH /api/v1/admin/videos/00000000-0000-0000-0000-000000000001",
		"GET /api/v1/admin/subscription-plans",
		"POST /api/v1/admin/subscription-plans",
		"PATCH /api/v1/admin/subscription-plans/plus_monthly",
		"GET /api/v1/admin/moderation/keywords",
		"POST /api/v1/admin/moderation/keywords",
		"PUT /api/v1/admin/moderation/keywords",
		"DELETE /api/v1/admin/moderation/keywords/spam",
		// MediaMTX streaming
		"POST /api/v1/webhooks/mediamtx/auth",
		"POST /api/v1/webhooks/mediamtx/event",
		"POST /api/v1/webhooks/mediamtx/recording-complete",
		"POST /api/v1/creator/live/setup",
		"POST /api/v1/creator/live/rotate-key",
		"GET /api/v1/streams/00000000-0000-0000-0000-000000000001/playback",
		"POST /api/v1/streams/00000000-0000-0000-0000-000000000001/heartbeat",
		// R2 uploads + signed file playback (migration 004)
		"POST /api/v1/creator/uploads/presign",
		"POST /api/v1/creator/uploads/confirm",
		"DELETE /api/v1/creator/uploads",
		"GET /api/v1/creator/albums",
		"POST /api/v1/creator/albums",
		"DELETE /api/v1/creator/albums/00000000-0000-0000-0000-000000000001",
		"GET /api/v1/media/tracks/00000000-0000-0000-0000-000000000001/playback",
		"GET /api/v1/media/videos/00000000-0000-0000-0000-000000000001/playback",
		"GET /api/v1/videos/00000000-0000-0000-0000-000000000001/playback",
		// Gap closure (migration 005)
		"GET /api/v1/guest/checkout/txref123/status",
		"GET /api/v1/guest/watch",
		"POST /api/v1/guest/checkout",
		"GET /api/v1/auth/sessions",
		"DELETE /api/v1/auth/sessions/00000000-0000-0000-0000-000000000001",
		"POST /api/v1/me/password",
		"POST /api/v1/me/2fa",
		"PATCH /api/v1/me/preferences",
		"GET /api/v1/me/export",
		"DELETE /api/v1/me/downloads/00000000-0000-0000-0000-000000000001",
		"POST /api/v1/notifications/clear",
		"POST /api/v1/notifications/restore",
		"GET /api/v1/forum/posts/00000000-0000-0000-0000-000000000001",
		"POST /api/v1/forum/posts/00000000-0000-0000-0000-000000000001/react",
		"GET /api/v1/me/bookmarks",
		"POST /api/v1/reports",
		"GET /api/v1/ws",
		"GET /api/v1/me/stream-wallet",
		// Music sections (migration 006)
		"GET /api/v1/music",
		"GET /api/v1/music/trending",
		"GET /api/v1/music/new-releases",
		"GET /api/v1/music/latest-albums",
		"GET /api/v1/music/genres",
		"GET /api/v1/music/genres/Afrobeats",
		"GET /api/v1/music/artists",
		"GET /api/v1/music/playlists",
		"GET /api/v1/music/search",
		"GET /api/v1/music/recommendations",
		"GET /api/v1/tracks",
		"GET /api/v1/tracks/00000000-0000-0000-0000-000000000001",
		"GET /api/v1/tracks/00000000-0000-0000-0000-000000000001/related",
		"POST /api/v1/tracks/00000000-0000-0000-0000-000000000001/play",
		"POST /api/v1/tracks/00000000-0000-0000-0000-000000000001/like",
		"DELETE /api/v1/tracks/00000000-0000-0000-0000-000000000001/like",
		"GET /api/v1/albums",
		"GET /api/v1/playlists",
		"PATCH /api/v1/playlists/00000000-0000-0000-0000-000000000001",
		"DELETE /api/v1/playlists/00000000-0000-0000-0000-000000000001",
		"GET /api/v1/me/liked-songs",
		"GET /api/v1/me/recently-played",
		"GET /api/v1/me/playlists",
		// Audit stream C: venues, creator posts, blocked accounts
		"GET /api/v1/venues",
		"GET /api/v1/creators/somehandle/posts",
		"GET /api/v1/me/blocked-users",
		"POST /api/v1/me/blocked-users",
		"DELETE /api/v1/me/blocked-users/00000000-0000-0000-0000-000000000001",
		// Image uploads (migration 007): generic user image uploads
		// + admin gift catalog/icon uploads
		"POST /api/v1/uploads/presign",
		"POST /api/v1/uploads/confirm",
		"DELETE /api/v1/uploads",
		"GET /api/v1/admin/gifts",
		"POST /api/v1/admin/gifts",
		"PUT /api/v1/admin/gifts/rose",
		"PATCH /api/v1/admin/gifts/rose",
		"POST /api/v1/admin/uploads/presign",
		"POST /api/v1/admin/uploads/confirm",
		// Journey 2 (migration 008): entitlement, reactions,
		// calendar, public comments, moderation, video likes
		"GET /api/v1/events/calendar",
		"GET /api/v1/events/some-slug/entitlement",
		"GET /api/v1/events/some-slug/reactions",
		"POST /api/v1/events/00000000-0000-0000-0000-000000000001/reactions",
		"POST /api/v1/events/00000000-0000-0000-0000-000000000001/like",
		"DELETE /api/v1/events/00000000-0000-0000-0000-000000000001/dislike",
		"POST /api/v1/events/00000000-0000-0000-0000-000000000001/share",
		"DELETE /api/v1/events/00000000-0000-0000-0000-000000000001/bookmark",
		"POST /api/v1/events/00000000-0000-0000-0000-000000000001/waitlist",
		"GET /api/v1/events/some-slug/comments",
		"POST /api/v1/events/00000000-0000-0000-0000-000000000001/comments",
		"GET /api/v1/live-rooms/00000000-0000-0000-0000-000000000001/comments",
		"POST /api/v1/live-rooms/00000000-0000-0000-0000-000000000001/comments",
		"DELETE /api/v1/live-rooms/00000000-0000-0000-0000-000000000001/chat/00000000-0000-0000-0000-000000000002",
		"POST /api/v1/live-rooms/00000000-0000-0000-0000-000000000001/like",
		"DELETE /api/v1/live-rooms/00000000-0000-0000-0000-000000000001/like",
		"POST /api/v1/live-rooms/00000000-0000-0000-0000-000000000001/follow",
		"DELETE /api/v1/live-rooms/00000000-0000-0000-0000-000000000001/follow",
		"POST /api/v1/live-rooms/00000000-0000-0000-0000-000000000001/blocked-users",
		"DELETE /api/v1/live-rooms/00000000-0000-0000-0000-000000000001/blocked-users/somehandle",
		"DELETE /api/v1/streams/00000000-0000-0000-0000-000000000001/like",
		"POST /api/v1/videos/00000000-0000-0000-0000-000000000001/like",
		"DELETE /api/v1/videos/00000000-0000-0000-0000-000000000001/like",
		"POST /api/v1/videos/00000000-0000-0000-0000-000000000001/download",
		"POST /api/v1/media/00000000-0000-0000-0000-000000000001/download",
		"PATCH /api/v1/creator/audience/comments/00000000-0000-0000-0000-000000000001",
		"POST /api/v1/creator/moderation-keywords",
		"DELETE /api/v1/creator/moderation-keywords/spam",
		"POST /api/v1/creators/somehandle/follow",
	}
	for _, w := range want {
		parts := strings.SplitN(w, " ", 2)
		// chi.Walk skips handlers on intermediate tree nodes (e.g.
		// GET /live-rooms/00000000-0000-0000-0000-000000000001 with chat subroutes), so match the
		// way the router itself would.
		if !r.Match(chi.NewRouteContext(), parts[0], parts[1]) {
			t.Errorf("missing route %s", w)
		}
	}
}
