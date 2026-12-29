package admin

import (
	"net/http"

	"naija-stream-auth/internal/creator"
	"naija-stream-auth/internal/event"
	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/liveroom"
	"naija-stream-auth/internal/media"
	"naija-stream-auth/internal/subscription"
)

// The admin console tab lists. All bare arrays (never null), newest or
// most-relevant first. Nil repo (unwired) answers [] rather than crashing.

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
	httputil.JSON(w, http.StatusOK, apps)
}

// ListStreams backs GET /admin/streams: all live rooms, live first.
func (h *Handler) ListStreams(w http.ResponseWriter, r *http.Request) {
	rooms, err := h.Rooms.ListAllViews(r.Context(), 200)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if rooms == nil {
		rooms = []liveroom.RoomView{}
	}
	httputil.JSON(w, http.StatusOK, rooms)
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

func (h *Handler) listMedia(w http.ResponseWriter, r *http.Request, mediaType string) {
	assets := []media.Asset{}
	if h.Media != nil {
		var err error
		assets, err = h.Media.ListAllByType(r.Context(), mediaType, 200)
		if err != nil {
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
		if assets == nil {
			assets = []media.Asset{}
		}
	}
	httputil.JSON(w, http.StatusOK, assets)
}

// ListMusic backs GET /admin/music (all tracks, any status).
func (h *Handler) ListMusic(w http.ResponseWriter, r *http.Request) {
	h.listMedia(w, r, media.TypeTrack)
}

// ListVideos backs GET /admin/videos (all videos, any status).
func (h *Handler) ListVideos(w http.ResponseWriter, r *http.Request) {
	h.listMedia(w, r, media.TypeVideo)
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
