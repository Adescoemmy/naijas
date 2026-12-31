package media

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/upload"
)

// This file is the HTTP layer for the music sections: track
// detail/related, trending, new releases, latest albums, genres,
// artists, public playlists, music search, recommendations, liked
// songs, recently played and playlist editing. Every list response
// is an object with a named array plus the limit/offset actually
// used, e.g. {tracks: [...], limit: 20, offset: 0} — arrays are []
// when empty, never null. Asset objects are the same shape as the
// /music tracks section, with raw storage keys stripped.

// parseLimitOffset reads ?limit=&offset= leniently: missing or
// invalid values fall back to the default, and both are clamped so a
// client cannot ask for the whole catalog in one response.
func parseLimitOffset(q url.Values, defaultLimit int) (limit, offset int) {
	limit = defaultLimit
	if raw := q.Get("limit"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil {
			limit = n
		}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 100 {
		limit = 100
	}
	if raw := q.Get("offset"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			offset = n
		}
	}
	if offset > 10000 {
		offset = 10000
	}
	return limit, offset
}

// publicCache marks a guest-identical catalog response cacheable for
// a short window (CDN/browser). Signed cover URLs inside live far
// longer than this, so nothing stale-but-broken can be served.
func publicCache(w http.ResponseWriter, seconds int) {
	w.Header().Set("Cache-Control", "public, max-age="+strconv.Itoa(seconds))
}

// privateNoStore marks a per-user response (liked, history,
// recommendations, signed URLs) as never cacheable.
func privateNoStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "private, no-store")
}

func serverError(w http.ResponseWriter) {
	httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
}

func requireUserID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return uuid.Nil, false
	}
	return userID, true
}

type trackListResponse struct {
	Tracks []Asset `json:"tracks"`
	Limit  int     `json:"limit"`
	Offset int     `json:"offset"`
}

func writeTrackList(w http.ResponseWriter, tracks []Asset, limit, offset int) {
	if tracks == nil {
		tracks = []Asset{}
	}
	stripPublicURLsAll(tracks)
	httputil.JSON(w, http.StatusOK, trackListResponse{Tracks: tracks, Limit: limit, Offset: offset})
}

// ListTracks backs GET /tracks?genre=&artist=&sort=new|trending&
// limit=&offset= — the paginated/filterable track list behind genre
// pages, artist pages and "see all" rails.
func (h *Handler) ListTracks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := parseLimitOffset(q, 20)
	tracks, err := h.Media.ListTracks(r.Context(), TrackListFilter{
		Genre:        q.Get("genre"),
		ArtistHandle: q.Get("artist"),
		Sort:         q.Get("sort"),
		Limit:        limit,
		Offset:       offset,
	})
	if err != nil {
		serverError(w)
		return
	}
	publicCache(w, 60)
	writeTrackList(w, tracks, limit, offset)
}

// TrendingTracks backs GET /music/trending?genre=&limit=&offset=:
// full track cards in charts order (play_count DESC).
func (h *Handler) TrendingTracks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := parseLimitOffset(q, 20)
	tracks, err := h.Media.TrendingTracks(r.Context(), q.Get("genre"), limit, offset)
	if err != nil {
		serverError(w)
		return
	}
	publicCache(w, 60)
	writeTrackList(w, tracks, limit, offset)
}

// NewReleaseTracks backs GET /music/new-releases?genre=&limit=&
// offset=: newest published tracks first.
func (h *Handler) NewReleaseTracks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := parseLimitOffset(q, 20)
	tracks, err := h.Media.NewReleaseTracks(r.Context(), q.Get("genre"), limit, offset)
	if err != nil {
		serverError(w)
		return
	}
	publicCache(w, 60)
	writeTrackList(w, tracks, limit, offset)
}

type trackDetailResponse struct {
	Track     *Asset  `json:"track"`
	Related   []Asset `json:"related"`
	Liked     bool    `json:"liked"`
	LikeCount int64   `json:"like_count"`
}

// TrackDetail backs GET /tracks/{id}: {track, related, liked,
// like_count}. Guests get liked=false. Drafts only exist for their
// owner; subscribers-only tracks are metadata teasers here (the
// file still comes only from the gated playback endpoint).
func (h *Handler) TrackDetail(w http.ResponseWriter, r *http.Request) {
	trackID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid track id")
		return
	}
	asset, err := h.Media.FindByID(r.Context(), trackID)
	if err != nil || asset.MediaType != TypeTrack {
		httputil.Error(w, http.StatusNotFound, "track not found")
		return
	}
	userID, hasUser := callerID(r)
	if !visibleForPlayback(asset, userID, hasUser) {
		httputil.Error(w, http.StatusNotFound, "track not found")
		return
	}
	if !hasUser || userID != asset.CreatorID {
		stripPublicURLs(asset)
	}
	related, err := h.Media.RelatedTracks(r.Context(), asset, 12)
	if err != nil {
		related = []Asset{}
	}
	if related == nil {
		related = []Asset{}
	}
	stripPublicURLsAll(related)
	liked, likeCount, err := h.Media.LikeState(r.Context(), userID, trackID)
	if err != nil {
		liked, likeCount = false, 0
	}
	asset.Liked = liked
	asset.LikeCount = likeCount
	if hasUser {
		privateNoStore(w) // liked is per-user
	} else {
		publicCache(w, 60)
	}
	httputil.JSON(w, http.StatusOK, trackDetailResponse{
		Track: asset, Related: related, Liked: liked, LikeCount: likeCount,
	})
}

// RelatedTracks backs GET /tracks/{id}/related?limit=: same artist/
// genre first (by plays), topped up with trending.
func (h *Handler) RelatedTracks(w http.ResponseWriter, r *http.Request) {
	trackID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid track id")
		return
	}
	asset, err := h.Media.FindByID(r.Context(), trackID)
	if err != nil || asset.MediaType != TypeTrack {
		httputil.Error(w, http.StatusNotFound, "track not found")
		return
	}
	userID, hasUser := callerID(r)
	if !visibleForPlayback(asset, userID, hasUser) {
		httputil.Error(w, http.StatusNotFound, "track not found")
		return
	}
	limit, _ := parseLimitOffset(r.URL.Query(), 12)
	tracks, err := h.Media.RelatedTracks(r.Context(), asset, limit)
	if err != nil {
		serverError(w)
		return
	}
	publicCache(w, 60)
	writeTrackList(w, tracks, limit, 0)
}

type recommendationsResponse struct {
	Tracks  []Asset `json:"tracks"`
	BasedOn string  `json:"based_on"` // "personal" | "trending"
	Limit   int     `json:"limit"`
}

// Recommendations backs GET /music/recommendations?limit=.
// OptionalAuth: signed-in users with listening history get personal
// picks, everyone else gets trending (based_on says which).
func (h *Handler) Recommendations(w http.ResponseWriter, r *http.Request) {
	limit, _ := parseLimitOffset(r.URL.Query(), 20)
	var userID *uuid.UUID
	if id, ok := callerID(r); ok {
		userID = &id
	}
	tracks, basedOn, err := h.Media.Recommendations(r.Context(), userID, limit)
	if err != nil {
		serverError(w)
		return
	}
	if tracks == nil {
		tracks = []Asset{}
	}
	stripPublicURLsAll(tracks)
	if userID != nil {
		privateNoStore(w)
	} else {
		publicCache(w, 60)
	}
	httputil.JSON(w, http.StatusOK, recommendationsResponse{
		Tracks: tracks, BasedOn: basedOn, Limit: limit,
	})
}

type albumListResponse struct {
	Albums []AlbumSummary `json:"albums"`
	Limit  int            `json:"limit"`
	Offset int            `json:"offset"`
}

// ListAlbums backs GET /albums?genre=&sort=latest|release&limit=&
// offset= (default sort=latest: newest added first).
func (h *Handler) ListAlbums(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := parseLimitOffset(q, 20)
	albums, err := h.Media.ListAlbums(r.Context(), AlbumListFilter{
		Genre: q.Get("genre"), Sort: q.Get("sort"), Limit: limit, Offset: offset,
	})
	if err != nil {
		serverError(w)
		return
	}
	if albums == nil {
		albums = []AlbumSummary{}
	}
	publicCache(w, 60)
	httputil.JSON(w, http.StatusOK, albumListResponse{Albums: albums, Limit: limit, Offset: offset})
}

// LatestAlbums backs GET /music/latest-albums?genre=&limit=&offset=:
// albums by created_at DESC (the latest-albums section, paginated).
func (h *Handler) LatestAlbums(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := parseLimitOffset(q, 20)
	albums, err := h.Media.ListAlbums(r.Context(), AlbumListFilter{
		Genre: q.Get("genre"), Sort: "latest", Limit: limit, Offset: offset,
	})
	if err != nil {
		serverError(w)
		return
	}
	if albums == nil {
		albums = []AlbumSummary{}
	}
	publicCache(w, 60)
	httputil.JSON(w, http.StatusOK, albumListResponse{Albums: albums, Limit: limit, Offset: offset})
}

type genreListResponse struct {
	Genres []GenreSummary `json:"genres"`
}

// ListGenres backs GET /music/genres: genre cards with track/album/
// artist counts and total plays, most played first.
func (h *Handler) ListGenres(w http.ResponseWriter, r *http.Request) {
	genres, err := h.Media.Genres(r.Context())
	if err != nil {
		serverError(w)
		return
	}
	if genres == nil {
		genres = []GenreSummary{}
	}
	publicCache(w, 60)
	httputil.JSON(w, http.StatusOK, genreListResponse{Genres: genres})
}

type genreDetailResponse struct {
	Genre  string         `json:"genre"`
	Tracks []Asset        `json:"tracks"`
	Albums []AlbumSummary `json:"albums"`
	Limit  int            `json:"limit"`
}

// GenreDetail backs GET /music/genres/{genre}?limit=: one genre
// page — its tracks (most played first) and albums (latest first).
// The genre matches case-insensitively; URL-encode it in the path
// (e.g. /music/genres/Afro%20House). An unknown genre is an empty
// page, not a 404, so the frontend can render its empty state.
func (h *Handler) GenreDetail(w http.ResponseWriter, r *http.Request) {
	genre := strings.TrimSpace(chi.URLParam(r, "genre"))
	limit, _ := parseLimitOffset(r.URL.Query(), 20)
	tracks, err := h.Media.TrendingTracks(r.Context(), genre, limit, 0)
	if err != nil {
		serverError(w)
		return
	}
	albums, err := h.Media.ListAlbums(r.Context(), AlbumListFilter{
		Genre: genre, Sort: "latest", Limit: limit,
	})
	if err != nil {
		serverError(w)
		return
	}
	if tracks == nil {
		tracks = []Asset{}
	}
	if albums == nil {
		albums = []AlbumSummary{}
	}
	stripPublicURLsAll(tracks)
	publicCache(w, 60)
	httputil.JSON(w, http.StatusOK, genreDetailResponse{
		Genre: genre, Tracks: tracks, Albums: albums, Limit: limit,
	})
}

type artistListResponse struct {
	Artists []ArtistSummary `json:"artists"`
	Limit   int             `json:"limit"`
	Offset  int             `json:"offset"`
}

// ListArtists backs GET /music/artists?limit=&offset=: creators with
// published tracks, most-followed first. Artist detail stays
// GET /artists/{handle}.
func (h *Handler) ListArtists(w http.ResponseWriter, r *http.Request) {
	limit, offset := parseLimitOffset(r.URL.Query(), 20)
	artists, err := h.Media.ListArtists(r.Context(), "", limit, offset)
	if err != nil {
		serverError(w)
		return
	}
	if artists == nil {
		artists = []ArtistSummary{}
	}
	publicCache(w, 60)
	httputil.JSON(w, http.StatusOK, artistListResponse{Artists: artists, Limit: limit, Offset: offset})
}

type playlistListResponse struct {
	Playlists []PlaylistSummary `json:"playlists"`
	Limit     int               `json:"limit"`
	Offset    int               `json:"offset"`
}

// ListPublicPlaylists backs GET /playlists and GET /music/playlists
// (?sort=featured|latest&limit=&offset=). Featured = most published
// tracks first (there is no editorial flag on playlists).
func (h *Handler) ListPublicPlaylists(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := parseLimitOffset(q, 20)
	playlists, err := h.Media.ListPublicPlaylists(r.Context(), q.Get("sort"), limit, offset)
	if err != nil {
		serverError(w)
		return
	}
	if playlists == nil {
		playlists = []PlaylistSummary{}
	}
	publicCache(w, 60)
	httputil.JSON(w, http.StatusOK, playlistListResponse{Playlists: playlists, Limit: limit, Offset: offset})
}

type musicSearchResponse struct {
	Query   string          `json:"query"`
	Tracks  []Asset         `json:"tracks"`
	Albums  []AlbumSummary  `json:"albums"`
	Artists []ArtistSummary `json:"artists"`
}

// MusicSearch backs GET /music/search?q=&limit=: full track/album/
// artist cards matching title, genre or artist (the generic
// GET /search only returns id/title/score rows).
func (h *Handler) MusicSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		httputil.Error(w, http.StatusBadRequest, "q query parameter is required")
		return
	}
	limit, _ := parseLimitOffset(r.URL.Query(), 20)
	tracks, err := h.Media.ListTracks(r.Context(), TrackListFilter{
		Query: q, Sort: "trending", Limit: limit,
	})
	if err != nil {
		serverError(w)
		return
	}
	albums, err := h.Media.ListAlbums(r.Context(), AlbumListFilter{
		Query: q, Sort: "latest", Limit: limit,
	})
	if err != nil {
		serverError(w)
		return
	}
	artists, err := h.Media.ListArtists(r.Context(), q, limit, 0)
	if err != nil {
		serverError(w)
		return
	}
	if tracks == nil {
		tracks = []Asset{}
	}
	if albums == nil {
		albums = []AlbumSummary{}
	}
	if artists == nil {
		artists = []ArtistSummary{}
	}
	stripPublicURLsAll(tracks)
	publicCache(w, 30)
	httputil.JSON(w, http.StatusOK, musicSearchResponse{
		Query: q, Tracks: tracks, Albums: albums, Artists: artists,
	})
}

// ---------- Liked songs ----------

type likeResponse struct {
	TrackID   uuid.UUID `json:"track_id"`
	AssetID   uuid.UUID `json:"asset_id"`
	VideoID   uuid.UUID `json:"video_id"`
	Liked     bool      `json:"liked"`
	LikeCount int64     `json:"like_count"`
}

// LikeTrack backs POST /tracks/{id}/like (idempotent). Liked songs
// are saved_tracks, the same state as POST /me/saved/{id}.
func (h *Handler) LikeTrack(w http.ResponseWriter, r *http.Request) {
	h.setLiked(w, r, true, TypeTrack)
}

// UnlikeTrack backs DELETE /tracks/{id}/like (idempotent).
func (h *Handler) UnlikeTrack(w http.ResponseWriter, r *http.Request) {
	h.setLiked(w, r, false, TypeTrack)
}

// LikeVideo/UnlikeVideo back POST|DELETE /videos/{id}/like (and the
// /media/videos/{id}/like spelling): replay assets like the same way,
// persisted in saved_tracks with the count on the video detail/list.
func (h *Handler) LikeVideo(w http.ResponseWriter, r *http.Request) {
	h.setLiked(w, r, true, TypeVideo, TypeReplay)
}

func (h *Handler) UnlikeVideo(w http.ResponseWriter, r *http.Request) {
	h.setLiked(w, r, false, TypeVideo, TypeReplay)
}

// LikeMedia/UnlikeMedia back POST|DELETE /media/{id}/like for any
// asset kind.
func (h *Handler) LikeMedia(w http.ResponseWriter, r *http.Request) {
	h.setLiked(w, r, true, TypeTrack, TypeVideo, TypeReplay)
}

func (h *Handler) UnlikeMedia(w http.ResponseWriter, r *http.Request) {
	h.setLiked(w, r, false, TypeTrack, TypeVideo, TypeReplay)
}

func (h *Handler) setLiked(w http.ResponseWriter, r *http.Request, like bool, wantTypes ...string) {
	assetID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid media id")
		return
	}
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	if like {
		// Only a real, visible asset can be liked; unliking never
		// needs the check (removing a stale like always succeeds).
		asset, err := h.Media.FindByID(r.Context(), assetID)
		typeOK := false
		if err == nil {
			for _, t := range wantTypes {
				if asset.MediaType == t {
					typeOK = true
				}
			}
		}
		if err != nil || !typeOK || !visibleForPlayback(asset, userID, true) {
			httputil.Error(w, http.StatusNotFound, "media not found")
			return
		}
		err = h.Media.LikeTrack(r.Context(), userID, assetID)
	} else {
		err = h.Media.UnlikeTrack(r.Context(), userID, assetID)
	}
	if err != nil {
		serverError(w)
		return
	}
	_, likeCount, err := h.Media.LikeState(r.Context(), userID, assetID)
	if err != nil {
		serverError(w)
		return
	}
	privateNoStore(w)
	httputil.JSON(w, http.StatusOK, likeResponse{
		TrackID: assetID, AssetID: assetID, VideoID: assetID,
		Liked: like, LikeCount: likeCount,
	})
}

// LikedSongs backs GET /me/liked-songs?limit=&offset=: the caller's
// liked tracks, most recently liked first.
func (h *Handler) LikedSongs(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	limit, offset := parseLimitOffset(r.URL.Query(), 50)
	tracks, err := h.Media.LikedTracks(r.Context(), userID, limit, offset)
	if err != nil {
		serverError(w)
		return
	}
	privateNoStore(w)
	writeTrackList(w, tracks, limit, offset)
}

type recentlyPlayedResponse struct {
	Tracks []RecentlyPlayedEntry `json:"tracks"`
	Limit  int                   `json:"limit"`
	Offset int                   `json:"offset"`
}

// RecentlyPlayed backs GET /me/recently-played?limit=&offset=: the
// caller's played tracks, newest first, each with played_at and
// times_played. Needs migration 006 (501 MIGRATION_REQUIRED before
// it runs).
func (h *Handler) RecentlyPlayed(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	limit, offset := parseLimitOffset(r.URL.Query(), 20)
	entries, err := h.Media.RecentlyPlayed(r.Context(), userID, limit, offset)
	if errors.Is(err, ErrMigration006) {
		httputil.ErrorCode(w, http.StatusNotImplemented, "MIGRATION_REQUIRED",
			"recently played needs migrations/006_music.sql to be run on the database first")
		return
	}
	if err != nil {
		serverError(w)
		return
	}
	if entries == nil {
		entries = []RecentlyPlayedEntry{}
	}
	for i := range entries {
		stripPublicURLs(&entries[i].Asset)
	}
	privateNoStore(w)
	httputil.JSON(w, http.StatusOK, recentlyPlayedResponse{
		Tracks: entries, Limit: limit, Offset: offset,
	})
}

// ---------- Own playlists ----------

type myPlaylistsResponse struct {
	Playlists []Playlist `json:"playlists"`
	Limit     int        `json:"limit"`
	Offset    int        `json:"offset"`
}

// MyPlaylists backs GET /me/playlists?limit=&offset=: the caller's
// own playlists including private ones (also inside GET /me/library).
func (h *Handler) MyPlaylists(w http.ResponseWriter, r *http.Request) {
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	limit, offset := parseLimitOffset(r.URL.Query(), 50)
	playlists, err := h.Media.ListOwnPlaylists(r.Context(), userID, limit, offset)
	if err != nil {
		serverError(w)
		return
	}
	if playlists == nil {
		playlists = []Playlist{}
	}
	privateNoStore(w)
	httputil.JSON(w, http.StatusOK, myPlaylistsResponse{
		Playlists: playlists, Limit: limit, Offset: offset,
	})
}

type updatePlaylistRequest struct {
	Title       *string `json:"title"`
	Description *string `json:"description"`
	// CoverURL/CoverObjectKey: own uploaded cover image, as on
	// create. Echoing the current cover URL is a no-op.
	CoverURL       *string `json:"cover_url"`
	CoverObjectKey *string `json:"cover_object_key"`
	IsPublic       *bool   `json:"is_public"`
}

// UpdatePlaylist backs PATCH /playlists/{id} {title?, description?,
// cover_url?/cover_object_key?, is_public?}: owner only, omitted
// fields unchanged. Returns the updated playlist.
func (h *Handler) UpdatePlaylist(w http.ResponseWriter, r *http.Request) {
	playlistID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid playlist id")
		return
	}
	var req updatePlaylistRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Title != nil {
		title := strings.TrimSpace(*req.Title)
		if title == "" {
			httputil.Error(w, http.StatusBadRequest, "title must not be empty")
			return
		}
		req.Title = &title
	}
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	coverRef := req.CoverURL
	if req.CoverObjectKey != nil {
		coverRef = req.CoverObjectKey
	}
	var cover *string
	if coverRef != nil {
		var current *string
		if existing, err := h.Media.FindPlaylistByID(r.Context(), playlistID); err == nil &&
			existing.UserID == userID {
			current = existing.CoverURL
		}
		var err error
		cover, err = h.playlistCoverField(r, userID, coverRef, current)
		if err != nil {
			upload.WriteError(w, err)
			return
		}
	}
	playlist, err := h.Media.UpdatePlaylist(r.Context(), userID, playlistID,
		req.Title, req.Description, cover, req.IsPublic)
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "playlist not found")
		return
	}
	if err != nil {
		serverError(w)
		return
	}
	privateNoStore(w)
	httputil.JSON(w, http.StatusOK, playlist)
}

// DeletePlaylist backs DELETE /playlists/{id}: owner only. The
// tracks themselves are untouched.
func (h *Handler) DeletePlaylist(w http.ResponseWriter, r *http.Request) {
	playlistID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid playlist id")
		return
	}
	userID, ok := requireUserID(w, r)
	if !ok {
		return
	}
	err = h.Media.DeletePlaylist(r.Context(), userID, playlistID)
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "playlist not found")
		return
	}
	if err != nil {
		serverError(w)
		return
	}
	privateNoStore(w)
	httputil.Message(w, http.StatusOK, "playlist deleted")
}
