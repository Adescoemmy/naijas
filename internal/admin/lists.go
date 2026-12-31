package admin

import (
	"net/http"
	"time"

	"github.com/google/uuid"

	"naija-stream-auth/internal/creator"
	"naija-stream-auth/internal/event"
	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/liveroom"
	"naija-stream-auth/internal/media"
	"naija-stream-auth/internal/subscription"
)

// The admin console tab lists. All bare arrays (never null), newest or
// most-relevant first. Nil repo (unwired) answers [] rather than crashing.
// Journey 7 enrichment (inspection fields, stream kind/health, media
// featured/rights) is joined here so the console never has to invent it.

// adminCreatorView is a creator application plus the inspection detail
// the Creator Approvals screen needs: studio type, whether identity
// documents are on file (never the encrypted doc itself), and the
// applicant's latest broadcast / content counts as sample evidence.
type adminCreatorView struct {
	creator.CreatorApplication
	StudioType            *string    `json:"studio_type,omitempty"`
	HasKYCDocument        bool       `json:"has_kyc_document"`
	MediaCount            int        `json:"media_count"`
	EventCount            int        `json:"event_count"`
	LatestBroadcast       *string    `json:"latest_broadcast_title,omitempty"`
	LatestBroadcastAt     *time.Time `json:"latest_broadcast_at,omitempty"`
	LatestBroadcastStatus *string    `json:"latest_broadcast_status,omitempty"`
}

// ListCreators backs GET /admin/creators: pending applications first,
// then every other creator profile, with user fields joined.
func (h *Handler) ListCreators(w http.ResponseWriter, r *http.Request) {
	apps, err := h.Creators.ListApplications(r.Context(), 200)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if apps == nil {
		apps = []creator.CreatorApplication{}
	}
	views := make([]adminCreatorView, 0, len(apps))
	extras := map[uuid.UUID]adminCreatorView{}
	if pool := h.pool(); pool != nil && len(apps) > 0 {
		ids := make([]uuid.UUID, 0, len(apps))
		for _, app := range apps {
			ids = append(ids, app.UserID)
		}
		rows, err := pool.Query(r.Context(), `
			SELECT cp.user_id, cp.studio_type, cp.kyc_doc_url_enc IS NOT NULL,
				(SELECT count(*) FROM media_assets m WHERE m.creator_id = cp.user_id),
				(SELECT count(*) FROM events e WHERE e.creator_id = cp.user_id),
				lr.title, lr.started_at, lr.status
			FROM creator_profiles cp
			LEFT JOIN LATERAL (
				SELECT title, started_at, status FROM live_rooms
				WHERE creator_id = cp.user_id
				ORDER BY created_at DESC LIMIT 1
			) lr ON true
			WHERE cp.user_id = ANY($1)`, ids)
		if err == nil {
			for rows.Next() {
				var id uuid.UUID
				var extra adminCreatorView
				if rows.Scan(&id, &extra.StudioType, &extra.HasKYCDocument,
					&extra.MediaCount, &extra.EventCount, &extra.LatestBroadcast,
					&extra.LatestBroadcastAt, &extra.LatestBroadcastStatus) == nil {
					extras[id] = extra
				}
			}
			rows.Close()
		}
	}
	for _, app := range apps {
		extra := extras[app.UserID]
		extra.CreatorApplication = app
		views = append(views, extra)
	}
	httputil.JSON(w, http.StatusOK, views)
}

// adminStreamView is a live room plus its console classification:
// kind is 'event' only when the room is linked to a scheduled event,
// otherwise 'creator'. Health is claimed only from MediaMTX publisher
// readiness; without it, health is 'unknown' (never invented).
type adminStreamView struct {
	liveroom.RoomView
	Type           string  `json:"type"`
	Health         string  `json:"health"`
	Venue          *string `json:"venue,omitempty"`
	EventTitle     *string `json:"event_title,omitempty"`
	PublisherReady *bool   `json:"publisher_ready,omitempty"`
	IngestReaders  *int    `json:"ingest_readers,omitempty"`
}

// ListStreams backs GET /admin/streams: live rooms first, then the rest.
func (h *Handler) ListStreams(w http.ResponseWriter, r *http.Request) {
	rooms, err := h.Rooms.ListAllViews(r.Context(), 200)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if rooms == nil {
		rooms = []liveroom.RoomView{}
	}
	ctx := r.Context()
	venues := map[uuid.UUID][2]*string{}
	if pool := h.pool(); pool != nil {
		eventIDs := []uuid.UUID{}
		for _, room := range rooms {
			if room.EventID != nil {
				eventIDs = append(eventIDs, *room.EventID)
			}
		}
		if len(eventIDs) > 0 {
			if rows, err := pool.Query(ctx,
				`SELECT id, title, venue FROM events WHERE id = ANY($1)`, eventIDs); err == nil {
				for rows.Next() {
					var id uuid.UUID
					var title, venue *string
					if rows.Scan(&id, &title, &venue) == nil {
						venues[id] = [2]*string{title, venue}
					}
				}
				rows.Close()
			}
		}
	}
	// One MediaMTX paths/list call for every live room's readiness.
	ingest := map[uuid.UUID]struct {
		ready   bool
		readers int
	}{}
	if h.MediaMTX.APIConfigured() {
		liveIDs := []uuid.UUID{}
		for _, room := range rooms {
			if room.Status == liveroom.StatusLive {
				liveIDs = append(liveIDs, room.ID)
			}
		}
		if len(liveIDs) > 0 {
			if states, err := h.MediaMTX.ViewerCounts(ctx, liveIDs); err == nil {
				for id, state := range states {
					ingest[id] = struct {
						ready   bool
						readers int
					}{state.Ready, state.Count}
				}
				// Rooms absent from MediaMTX have no publisher connected.
				for _, id := range liveIDs {
					if _, ok := ingest[id]; !ok {
						ingest[id] = struct {
							ready   bool
							readers int
						}{false, 0}
					}
				}
			}
		}
	}
	views := make([]adminStreamView, 0, len(rooms))
	for _, room := range rooms {
		view := adminStreamView{RoomView: room, Type: "creator", Health: "unknown"}
		if room.EventID != nil {
			view.Type = "event"
			if extra, ok := venues[*room.EventID]; ok {
				view.EventTitle, view.Venue = extra[0], extra[1]
			}
		}
		if room.Status != liveroom.StatusLive {
			view.Health = room.Status
		} else if state, ok := ingest[room.ID]; ok {
			ready, readers := state.ready, state.readers
			view.PublisherReady, view.IngestReaders = &ready, &readers
			if ready {
				view.Health = "healthy"
			} else {
				view.Health = "degraded"
			}
		}
		views = append(views, view)
	}
	httputil.JSON(w, http.StatusOK, views)
}

// ListEvents backs GET /admin/events: all events, newest first.
func (h *Handler) ListEvents(w http.ResponseWriter, r *http.Request) {
	summaries := []event.EventSummary{}
	if h.Events != nil {
		events, err := h.Events.ListAll(r.Context(), 200)
		if err != nil {
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
		for i := range events {
			summaries = append(summaries, events[i].ToSummary())
		}
	}
	httputil.JSON(w, http.StatusOK, summaries)
}

// adminMediaView is a catalog asset plus the console fields the media
// repository does not expose: featured flag and rights-review state
// (rights_status is absent, not invented, before migration 011).
type adminMediaView struct {
	media.Asset
	IsFeatured   bool    `json:"is_featured"`
	RightsStatus *string `json:"rights_status,omitempty"`
}

func (h *Handler) listMedia(w http.ResponseWriter, r *http.Request, mediaTypes []string) {
	assets := []media.Asset{}
	if h.Media != nil {
		for _, mediaType := range mediaTypes {
			rows, err := h.Media.ListAllByType(r.Context(), mediaType, 200)
			if err != nil {
				httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
				return
			}
			assets = append(assets, rows...)
		}
	}
	extras := map[uuid.UUID]adminMediaView{}
	if pool := h.pool(); pool != nil && len(assets) > 0 {
		ids := make([]uuid.UUID, 0, len(assets))
		for _, asset := range assets {
			ids = append(ids, asset.ID)
		}
		rights := "NULL::text"
		if h.columnExists(r.Context(), "media_assets", "rights_status") {
			rights = "rights_status"
		}
		if rows, err := pool.Query(r.Context(), `
			SELECT id, is_featured, `+rights+` FROM media_assets WHERE id = ANY($1)`, ids); err == nil {
			for rows.Next() {
				var id uuid.UUID
				var extra adminMediaView
				if rows.Scan(&id, &extra.IsFeatured, &extra.RightsStatus) == nil {
					extras[id] = extra
				}
			}
			rows.Close()
		}
	}
	views := make([]adminMediaView, 0, len(assets))
	for _, asset := range assets {
		extra := extras[asset.ID]
		extra.Asset = asset
		views = append(views, extra)
	}
	httputil.JSON(w, http.StatusOK, views)
}

// ListMusic backs GET /admin/music (all tracks, any status).
func (h *Handler) ListMusic(w http.ResponseWriter, r *http.Request) {
	h.listMedia(w, r, []string{media.TypeTrack})
}

// ListVideos backs GET /admin/videos (videos and event replays).
func (h *Handler) ListVideos(w http.ResponseWriter, r *http.Request) {
	h.listMedia(w, r, []string{media.TypeVideo, media.TypeReplay})
}

// ListSubscriptions backs GET /admin/subscriptions.
func (h *Handler) ListSubscriptions(w http.ResponseWriter, r *http.Request) {
	subs := []subscription.Subscription{}
	if h.Subscriptions != nil {
		var err error
		subs, err = h.Subscriptions.ListAllAdmin(r.Context(), 200)
		if err != nil {
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
		if subs == nil {
			subs = []subscription.Subscription{}
		}
	}
	httputil.JSON(w, http.StatusOK, subs)
}
