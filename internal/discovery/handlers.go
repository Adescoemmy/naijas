package discovery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"strings"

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

// enrichPrices fills is_free + cheapest-tier prices (minor units) on
// summaries so landing/home cards can show a real pass price or a
// Free Pass badge instead of guessing from a missing price.
func (h *Handler) enrichPrices(ctx context.Context, summaries []event.EventSummary) {
	for i := range summaries {
		tiers, err := h.Events.ListTiersForEvent(ctx, summaries[i].ID)
		if err != nil {
			continue
		}
		if len(tiers) == 0 {
			summaries[i].IsFree = true
			continue
		}
		ngn, usd, gbp := tiers[0].PriceNGN, tiers[0].PriceUSD, tiers[0].PriceGBP
		for _, tier := range tiers[1:] {
			if tier.PriceNGN > 0 && (ngn == 0 || tier.PriceNGN < ngn) {
				ngn = tier.PriceNGN
			}
			if tier.PriceUSD > 0 && (usd == 0 || tier.PriceUSD < usd) {
				usd = tier.PriceUSD
			}
			if tier.PriceGBP > 0 && (gbp == 0 || tier.PriceGBP < gbp) {
				gbp = tier.PriceGBP
			}
		}
		summaries[i].PriceNGN, summaries[i].PriceUSD, summaries[i].PriceGBP = &ngn, &usd, &gbp
	}
}

// Home is a simple combined feed — upcoming events plus featured creators.
// A real "home" would likely be more curated/personalized; this is a
// reasonable starting point, not a final design.
func (h *Handler) Home(w http.ResponseWriter, r *http.Request) {
	events, err := h.Events.ListUpcoming(r.Context(), 10)
	if err != nil {
		httputil.ServerError(w, r, err)
		return
	}
	summaries := make([]event.EventSummary, 0, len(events))
	for i := range events {
		summaries = append(summaries, events[i].ToSummary())
	}

	h.enrichPrices(r.Context(), summaries)
	creators, err := h.Discovery.ListCreators(r.Context(), 10)
	if err != nil {
		httputil.ServerError(w, r, err)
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
		httputil.ServerError(w, r, err)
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
		httputil.ServerError(w, r, err)
		return
	}
	httputil.JSON(w, http.StatusOK, results)
}

func (h *Handler) ListCreators(w http.ResponseWriter, r *http.Request) {
	var viewerID *uuid.UUID
	if id, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID); ok {
		viewerID = &id
	}
	creators, err := h.Discovery.ListCreatorsForViewer(r.Context(), viewerID, 50)
	if err != nil {
		httputil.ServerError(w, r, err)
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
		httputil.ServerError(w, r, err)
		return
	}
	if viewerID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID); ok {
		c.Followed = h.Discovery.IsFollowing(r.Context(), viewerID, c.UserID)
		for i := range c.SuggestedCreators {
			c.SuggestedCreators[i].Followed = h.Discovery.IsFollowing(r.Context(), viewerID, c.SuggestedCreators[i].UserID)
		}
	}
	httputil.JSON(w, http.StatusOK, c)
}

// Venues backs GET /venues: distinct public-event venues with real
// counts (creator directory "Iconic Stages & Venues" shelf). Empty
// array until an event names a venue — no sample stages.
func (h *Handler) Venues(w http.ResponseWriter, r *http.Request) {
	venues, err := h.Discovery.ListVenues(r.Context(), 12)
	if err != nil {
		httputil.ServerError(w, r, err)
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
		httputil.ServerError(w, r, err)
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
	Replays          []event.ReplayView   `json:"replays"`
}

// Landing backs GET /landing (the public front page payload).
func (h *Handler) Landing(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	events, err := h.Events.ListUpcoming(ctx, 10)
	if err != nil {
		httputil.ServerError(w, r, err)
		return
	}
	summaries := make([]event.EventSummary, 0, len(events))
	for i := range events {
		summaries = append(summaries, events[i].ToSummary())
	}
	creators, err := h.Discovery.ListCreators(ctx, 10)
	if err != nil {
		httputil.ServerError(w, r, err)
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
	h.enrichPrices(ctx, summaries)
	replays := []event.ReplayView{}
	if rows, err := h.Events.ListReplays(ctx, nil, 20); err == nil && rows != nil {
		replays = rows
		replaySummaries := make([]event.EventSummary, len(replays))
		for i := range replays {
			replaySummaries[i] = replays[i].EventSummary
		}
		h.enrichPrices(ctx, replaySummaries)
		for i := range replays {
			replays[i].EventSummary = replaySummaries[i]
		}
	}
	httputil.JSON(w, http.StatusOK, landingResponse{
		UpcomingEvents: summaries, FeaturedCreators: creators, LiveRooms: rooms, Replays: replays,
	})
}

type newsletterRequest struct {
	Email  string `json:"email"`
	Source string `json:"source"`
}

// SubscribeNewsletter backs POST /newsletter/subscribe (landing
// "Never miss a live drop" banner). Public; idempotent per email.
func (h *Handler) SubscribeNewsletter(w http.ResponseWriter, r *http.Request) {
	var req newsletterRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if addr, err := mail.ParseAddress(email); err != nil || addr.Address != email || len(email) > 254 {
		httputil.Error(w, http.StatusBadRequest, "enter a valid email address")
		return
	}
	source := strings.TrimSpace(req.Source)
	if source == "" || len(source) > 64 {
		source = "landing"
	}
	if err := h.Discovery.SubscribeNewsletter(r.Context(), email, source); err != nil {
		httputil.ServerError(w, r, err)
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]any{"subscribed": true, "email": email})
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
		httputil.ServerError(w, r, err)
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
		httputil.ServerError(w, r, err)
		return
	}
	if creators == nil {
		creators = []CreatorSummary{}
	}
	httputil.JSON(w, http.StatusOK, creators)
}

// Follow/Unfollow accept the creator id or handle and answer
// {creator_id, followed, follower_count} so the button state and
// count update from the response.
func (h *Handler) Follow(w http.ResponseWriter, r *http.Request) {
	h.setFollow(w, r, true)
}

func (h *Handler) Unfollow(w http.ResponseWriter, r *http.Request) {
	h.setFollow(w, r, false)
}

func (h *Handler) setFollow(w http.ResponseWriter, r *http.Request, follow bool) {
	followerID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	creatorID, err := h.Discovery.ResolveCreatorRef(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "creator not found")
		return
	}
	var count int64
	if follow {
		count, err = h.Discovery.Follow(r.Context(), followerID, creatorID)
	} else {
		count, err = h.Discovery.Unfollow(r.Context(), followerID, creatorID)
	}
	if errors.Is(err, ErrSelfFollow) {
		httputil.Error(w, http.StatusBadRequest, "you cannot follow yourself")
		return
	}
	if err != nil {
		httputil.ServerError(w, r, err)
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"creator_id": creatorID, "followed": follow, "follower_count": count,
	})
}

type shareRedirectRequest struct {
	EntityType string `json:"entity_type"` // event, live_room, media_asset, forum_post
	EntityID   string `json:"entity_id"`
	// Dev-mode spellings, accepted as aliases.
	Entity string `json:"entity"`
	ID     string `json:"id"`
}

type shareRedirectResponse struct {
	URL        string    `json:"url"`
	ShortURL   string    `json:"short_url"`
	EntityType string    `json:"entity_type"`
	EntityID   uuid.UUID `json:"entity_id"`
	ShareCount int64     `json:"share_count"`
	Shared     bool      `json:"shared"`
}

// ShareRedirect returns a canonical /r/:entity/:id link and bumps the
// entity share_count, answering the new total. Event shares record
// the viewer (event_shares) so repeat shares do not double-count.
func (h *Handler) ShareRedirect(w http.ResponseWriter, r *http.Request) {
	var req shareRedirectRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.EntityType == "" {
		req.EntityType = req.Entity
	}
	if req.EntityID == "" {
		req.EntityID = req.ID
	}
	switch req.EntityType {
	case "live":
		req.EntityType = "live_room"
	case "video", "track", "replay":
		req.EntityType = "media_asset"
	}
	entityID, err := uuid.Parse(req.EntityID)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid entity_id")
		return
	}
	userID, _ := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	count, err := h.Discovery.Share(r.Context(), userID, req.EntityType, entityID)
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "that "+req.EntityType+" was not found")
		return
	}
	if err != nil {
		httputil.ServerError(w, r, err)
		return
	}
	url := fmt.Sprintf("/r/%s/%s", req.EntityType, req.EntityID)
	httputil.JSON(w, http.StatusOK, shareRedirectResponse{
		URL: url, ShortURL: url, EntityType: req.EntityType,
		EntityID: entityID, ShareCount: count, Shared: true,
	})
}
