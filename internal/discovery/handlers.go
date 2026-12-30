package discovery

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/event"
	"naija-stream-auth/internal/forum"
	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/liveroom"
	"naija-stream-auth/internal/media"
	"naija-stream-auth/internal/middleware"
)

type Handler struct {
	Discovery *Repository
	Events    *event.Repository
	Forum     *forum.Repository // only used to bump share_count for forum_post shares
	// Rooms/Media power GET /landing and GET /artists/{handle}; optional
	// until main.go wires them (nil answers empty arrays).
	Rooms *liveroom.Repository
	Media *media.Repository
}

type homeResponse struct {
	UpcomingEvents   []event.EventSummary `json:"upcoming_events"`
	FeaturedCreators []CreatorSummary     `json:"featured_creators"`
}

// Home is a simple combined feed — upcoming events plus featured creators.
// A real "home" would likely be more curated/personalized; this is a
// reasonable starting point, not a final design.
func (h *Handler) Home(w http.ResponseWriter, r *http.Request) {
	events, err := h.Events.ListUpcoming(r.Context(), 10)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	summaries := make([]event.EventSummary, 0, len(events))
	for i := range events {
		summaries = append(summaries, events[i].ToSummary())
	}

	creators, err := h.Discovery.ListCreators(r.Context(), 10)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if creators == nil {
		creators = []CreatorSummary{}
	}

	httputil.JSON(w, http.StatusOK, homeResponse{UpcomingEvents: summaries, FeaturedCreators: creators})
}

func (h *Handler) WeeklyCharts(w http.ResponseWriter, r *http.Request) {
	charts, err := h.Discovery.WeeklyCharts(r.Context())
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, charts)
}

func (h *Handler) Search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	if q == "" {
		httputil.Error(w, http.StatusBadRequest, "q query parameter is required")
		return
	}
	results, err := h.Discovery.Search(r.Context(), q)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, results)
}

func (h *Handler) ListCreators(w http.ResponseWriter, r *http.Request) {
	creators, err := h.Discovery.ListCreators(r.Context(), 50)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if creators == nil {
		creators = []CreatorSummary{}
	}
	httputil.JSON(w, http.StatusOK, creators)
}

// CreatorDetail backs GET /creators/{handle}: profile fields plus
// following_count, is_live/live_room_id, stats and the events /
// broadcasts (+live_rooms alias) / tracks / albums / videos /
// suggested_creators sections. Guests get followed=false; a signed-in
// caller gets their real follow state (OptionalAuth, unchanged).
func (h *Handler) CreatorDetail(w http.ResponseWriter, r *http.Request) {
	handle := chi.URLParam(r, "handle")
	c, err := h.Discovery.FindCreatorByHandle(r.Context(), handle)
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "creator not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if viewerID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID); ok {
		c.Followed = h.Discovery.IsFollowing(r.Context(), viewerID, c.UserID)
	}
	httputil.JSON(w, http.StatusOK, c)
}

// Venues backs GET /venues: distinct public-event venues with real
// counts (creator directory "Iconic Stages & Venues" shelf). Empty
// array until an event names a venue — no sample stages.
func (h *Handler) Venues(w http.ResponseWriter, r *http.Request) {
	venues, err := h.Discovery.ListVenues(r.Context(), 12)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if venues == nil {
		venues = []VenueSummary{}
	}
	httputil.JSON(w, http.StatusOK, venues)
}

// CreatorPosts backs GET /creators/{handle}/posts: the creator's
// forum posts for the Posts & Blog tab (also embedded as posts[] in
// the profile payload). Empty array when they have not posted.
func (h *Handler) CreatorPosts(w http.ResponseWriter, r *http.Request) {
	posts, err := h.Discovery.CreatorPostsByHandle(r.Context(), chi.URLParam(r, "handle"))
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "creator not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if posts == nil {
		posts = []CreatorPost{}
	}
	httputil.JSON(w, http.StatusOK, posts)
}

type landingResponse struct {
	UpcomingEvents   []event.EventSummary `json:"upcoming_events"`
	FeaturedCreators []CreatorSummary     `json:"featured_creators"`
	LiveRooms        []liveroom.RoomView  `json:"live_rooms"`
}

// Landing backs GET /landing (the public front page payload).
func (h *Handler) Landing(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	events, err := h.Events.ListUpcoming(ctx, 10)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	summaries := make([]event.EventSummary, 0, len(events))
	for i := range events {
		summaries = append(summaries, events[i].ToSummary())
	}
	creators, err := h.Discovery.ListCreators(ctx, 10)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if creators == nil {
		creators = []CreatorSummary{}
	}
	rooms := []liveroom.RoomView{}
	if h.Rooms != nil {
		var viewerID *uuid.UUID
		if id, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID); ok {
			viewerID = &id
		}
		if live, err := h.Rooms.ListViews(ctx, viewerID, liveroom.StatusLive, 12); err == nil && live != nil {
			rooms = live
		}
	}
	httputil.JSON(w, http.StatusOK, landingResponse{
		UpcomingEvents: summaries, FeaturedCreators: creators, LiveRooms: rooms,
	})
}

type artistResponse struct {
	Artist        *CreatorDetail      `json:"artist"`
	Tracks        []media.Asset       `json:"tracks"`
	Albums        []media.Album       `json:"albums"`
	UpcomingEvent *event.EventSummary `json:"upcoming_event"`
}

// Artist backs GET /artists/{handle}: {artist, tracks, albums, upcoming_event}.
func (h *Handler) Artist(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	artist, err := h.Discovery.FindCreatorByHandle(ctx, chi.URLParam(r, "handle"))
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "artist not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if viewerID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID); ok {
		artist.Followed = h.Discovery.IsFollowing(ctx, viewerID, artist.UserID)
	}
	tracks := []media.Asset{}
	albums := []media.Album{}
	if h.Media != nil {
		if t, err := h.Media.ListByCreator(ctx, artist.UserID, media.TypeTrack, 50); err == nil && t != nil {
			tracks = t
		}
		if a, err := h.Media.ListAlbumsByCreator(ctx, artist.UserID, 50); err == nil && a != nil {
			albums = a
		}
	}
	// Public catalog: no raw storage keys/playback refs (signed
	// playback endpoint is the only way to the file).
	media.StripPublicURLs(tracks)
	for i := range albums {
		albums[i].CoverObjectKey = nil
	}
	var upcoming *event.EventSummary
	if e, err := h.Events.UpcomingForCreator(ctx, artist.UserID); err == nil {
		summary := e.ToSummary()
		upcoming = &summary
	}
	httputil.JSON(w, http.StatusOK, artistResponse{
		Artist: artist, Tracks: tracks, Albums: albums, UpcomingEvent: upcoming,
	})
}

// Following backs GET /me/following: creators the caller follows, in the
// same CreatorSummary shape as GET /creators (bare array, [] when none).
func (h *Handler) Following(w http.ResponseWriter, r *http.Request) {
	followerID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	creators, err := h.Discovery.ListFollowing(r.Context(), followerID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if creators == nil {
		creators = []CreatorSummary{}
	}
	httputil.JSON(w, http.StatusOK, creators)
}

func (h *Handler) Follow(w http.ResponseWriter, r *http.Request) {
	creatorID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid creator id")
		return
	}
	followerID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if err := h.Discovery.Follow(r.Context(), followerID, creatorID); err != nil {
		httputil.Error(w, http.StatusBadRequest, "could not follow this creator")
		return
	}
	httputil.Message(w, http.StatusOK, "followed")
}

// Unfollow isn't explicitly in the spec's endpoint list but is a necessary
// companion to Follow — added as a reasonable extension (DELETE on the same path).
func (h *Handler) Unfollow(w http.ResponseWriter, r *http.Request) {
	creatorID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid creator id")
		return
	}
	followerID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if err := h.Discovery.Unfollow(r.Context(), followerID, creatorID); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.Message(w, http.StatusOK, "unfollowed")
}

type shareRedirectRequest struct {
	EntityType string `json:"entity_type"` // event, live_room, media_asset, forum_post
	EntityID   string `json:"entity_id"`
}

type shareRedirectResponse struct {
	URL string `json:"url"`
}

// ShareRedirect returns a canonical /r/:entity/:id link and bumps the
// entity share_count (columns added in migrations/002_completion.sql).
func (h *Handler) ShareRedirect(w http.ResponseWriter, r *http.Request) {
	var req shareRedirectRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	entityID, err := uuid.Parse(req.EntityID)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid entity_id")
		return
	}

	_ = h.Discovery.IncrementShareCount(r.Context(), req.EntityType, entityID)

	httputil.JSON(w, http.StatusOK, shareRedirectResponse{URL: fmt.Sprintf("/r/%s/%s", req.EntityType, req.EntityID)})
}
