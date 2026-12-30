package media

import (
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/playback"
	"naija-stream-auth/internal/security"
	"naija-stream-auth/internal/storage"
	"naija-stream-auth/internal/subscription"
	"naija-stream-auth/internal/upload"
)

type Handler struct {
	Media         *Repository
	Subscriptions *subscription.Repository
	// Signer turns stored external HLS URLs into expiring signed ones.
	// Nil-safe: without it, URLs go out raw with signed=false.
	Signer *playback.Signer
	// Storage presigns GETs for uploaded audio/video files and is the
	// same client the upload endpoints use. Nil/unconfigured means
	// file playback answers 501 STORAGE_NOT_CONFIGURED.
	Storage *storage.Client
	// PlaybackTTL is the signed-URL lifetime; zero means 2h.
	PlaybackTTL time.Duration
	// Uploads verifies playlist cover attaches (own uploaded image
	// via POST /uploads/presign+confirm, kind=playlist_cover).
	Uploads *upload.Service
}

// playlistCoverField resolves a cover reference to the stored value
// (verified object key), honouring the echo-current no-op.
func (h *Handler) playlistCoverField(r *http.Request, userID uuid.UUID, ref, current *string) (*string, error) {
	if ref == nil {
		return nil, nil
	}
	if h.Uploads == nil {
		return nil, &upload.ValidationError{Code: "STORAGE_NOT_CONFIGURED",
			Message: "uploads are not configured yet — storage credentials are missing"}
	}
	return h.Uploads.ImageField(r.Context(), userID, ref, current)
}

// ListMusic backs GET /music: every music-home section in one call
// ({tracks, albums, artists, playlists, latest_albums, trending,
// new_releases, featured, genres, recommendations,
// recommendations_based_on} — see MusicCatalog in catalog.go).
// Signed-in callers get personal recommendations; guests get
// trending. Raw storage keys are stripped from every asset section:
// signed playback is the only way to a file.
func (h *Handler) ListMusic(w http.ResponseWriter, r *http.Request) {
	var userID *uuid.UUID
	if id, ok := callerID(r); ok {
		userID = &id
	}
	catalog, err := h.Media.MusicCatalog(r.Context(), 50, userID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	stripPublicURLsAll(catalog.Tracks)
	stripPublicURLsAll(catalog.Trending)
	stripPublicURLsAll(catalog.NewReleases)
	stripPublicURLsAll(catalog.Featured)
	stripPublicURLsAll(catalog.Recommendations)
	if userID != nil {
		// Personal recommendations: never a shared cache's business.
		privateNoStore(w)
	} else {
		publicCache(w, 60)
	}
	httputil.JSON(w, http.StatusOK, catalog)
}

type playResponse struct {
	Message   string    `json:"message"`
	TrackID   uuid.UUID `json:"track_id"`
	Counted   bool      `json:"counted"`
	PlayCount int64     `json:"play_count"`
}

// PlayTrack backs POST /tracks/{id}/play and the legacy
// POST /media/tracks/{id}/play. PlayVideo backs
// POST /media/videos/{id}/play. Play accepts either (kept for any
// older caller).
func (h *Handler) PlayTrack(w http.ResponseWriter, r *http.Request) {
	h.play(w, r, TypeTrack)
}

func (h *Handler) PlayVideo(w http.ResponseWriter, r *http.Request) {
	h.play(w, r, TypeVideo, TypeReplay)
}

func (h *Handler) Play(w http.ResponseWriter, r *http.Request) {
	h.play(w, r, TypeTrack, TypeVideo, TypeReplay)
}

// play logs a play: it upserts the caller's listening history
// (recently played) and increments play_count once per user per
// track per 30s window (RecordPlay), so replay loops cannot inflate
// the counts trending/charts rank by. The frontend calls this after
// ~30s of playback (the royalty rule); the window here is the
// server-side backstop. Response: {message, track_id, counted,
// play_count} — counted=false means the window swallowed a repeat,
// which is not an error. Auth is required (a play needs a user for
// history + anti-spam); guests simply do not call it.
func (h *Handler) play(w http.ResponseWriter, r *http.Request, wantTypes ...string) {
	assetID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid track id")
		return
	}
	// A play only counts for content the caller may actually play:
	// published (or own) and past the subscribers gate.
	asset, err := h.Media.FindByID(r.Context(), assetID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "track not found")
		return
	}
	typeOK := false
	for _, t := range wantTypes {
		if asset.MediaType == t {
			typeOK = true
		}
	}
	userID, hasUser := callerID(r)
	if !typeOK || !visibleForPlayback(asset, userID, hasUser) {
		httputil.Error(w, http.StatusNotFound, "track not found")
		return
	}
	if !h.entitledToPlay(r, asset) {
		httputil.ErrorCode(w, http.StatusForbidden, "SUBSCRIPTION_REQUIRED",
			"an active subscription is required to play this content")
		return
	}
	counted, playCount, err := h.Media.RecordPlay(r.Context(), userID, assetID)
	if errors.Is(err, ErrMigration006) {
		httputil.ErrorCode(w, http.StatusNotImplemented, "MIGRATION_REQUIRED",
			"play counting needs migrations/006_music.sql to be run on the database first")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	privateNoStore(w)
	httputil.JSON(w, http.StatusOK, playResponse{
		Message: "play logged", TrackID: assetID, Counted: counted, PlayCount: playCount,
	})
}

func (h *Handler) AlbumDetail(w http.ResponseWriter, r *http.Request) {
	albumID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid album id")
		return
	}
	album, err := h.Media.FindAlbumWithTracks(r.Context(), albumID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "album not found")
		return
	}
	album.CoverObjectKey = nil
	stripPublicURLsAll(album.Tracks)
	httputil.JSON(w, http.StatusOK, album)
}

type createPlaylistRequest struct {
	Title       string  `json:"title"`
	Description *string `json:"description"`
	// CoverURL/CoverObjectKey: the caller's own uploaded cover
	// image (object key or display URL). External/dead URLs are
	// rejected.
	CoverURL       *string `json:"cover_url"`
	CoverObjectKey *string `json:"cover_object_key"`
	IsPublic       bool    `json:"is_public"`
}

func (h *Handler) CreatePlaylist(w http.ResponseWriter, r *http.Request) {
	var req createPlaylistRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Title == "" {
		httputil.Error(w, http.StatusBadRequest, "title is required")
		return
	}
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	coverRef := req.CoverURL
	if req.CoverObjectKey != nil {
		coverRef = req.CoverObjectKey
	}
	cover, err := h.playlistCoverField(r, userID, coverRef, nil)
	if err != nil {
		upload.WriteError(w, err)
		return
	}
	p, err := h.Media.CreatePlaylist(r.Context(), userID, req.Title, req.Description, cover, req.IsPublic)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusCreated, p)
}

type setTracksRequest struct {
	AssetIDs []string `json:"asset_ids"`
}

// SetPlaylistTracks fully replaces the track list, in the given order.
func (h *Handler) SetPlaylistTracks(w http.ResponseWriter, r *http.Request) {
	playlistID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid playlist id")
		return
	}

	var req setTracksRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}

	ctx := r.Context()
	playlist, err := h.Media.FindPlaylistByID(ctx, playlistID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "playlist not found")
		return
	}
	userID, _ := ctx.Value(middleware.ContextKeyUserID).(uuid.UUID)
	if playlist.UserID != userID {
		httputil.Error(w, http.StatusForbidden, "you do not own this playlist")
		return
	}

	assetIDs := make([]uuid.UUID, 0, len(req.AssetIDs))
	for _, raw := range req.AssetIDs {
		id, err := uuid.Parse(raw)
		if err != nil {
			httputil.Error(w, http.StatusBadRequest, "invalid asset id in asset_ids")
			return
		}
		assetIDs = append(assetIDs, id)
	}

	if err := h.Media.SetPlaylistTracks(ctx, playlistID, assetIDs); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.Message(w, http.StatusOK, "playlist updated")
}

type progressRequest struct {
	ProgressSec int  `json:"progress_sec"`
	Completed   bool `json:"completed"`
}

func (h *Handler) UpdateProgress(w http.ResponseWriter, r *http.Request) {
	assetID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid asset id")
		return
	}
	var req progressRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if err := h.Media.UpsertProgress(r.Context(), userID, assetID, req.ProgressSec, req.Completed); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.Message(w, http.StatusOK, "progress saved")
}

func (h *Handler) ListSaved(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	assets, err := h.Media.ListSaved(r.Context(), userID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	stripPublicURLsAll(assets)
	httputil.JSON(w, http.StatusOK, assets)
}

// ToggleSaved — POST /me/saved/:id both saves and unsaves (toggle), since
// the spec defines only one endpoint for this rather than separate save/unsave paths.
func (h *Handler) ToggleSaved(w http.ResponseWriter, r *http.Request) {
	assetID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid asset id")
		return
	}
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if _, err := h.Media.FindByID(r.Context(), assetID); err != nil {
		httputil.Error(w, http.StatusNotFound, "track not found")
		return
	}
	saved, err := h.Media.ToggleSaved(r.Context(), userID, assetID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]bool{"saved": saved})
}

// Library is a combined "your stuff" view: saved tracks, the caller's
// own playlists and their unexpired offline downloads. Followed creators
// live on GET /me/following and history on GET /me/history.
func (h *Handler) Library(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	saved, err := h.Media.ListSaved(r.Context(), userID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	stripPublicURLsAll(saved)
	playlists, err := h.Media.ListOwnPlaylists(r.Context(), userID, 100, 0)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	downloads, err := h.Media.ListDownloads(r.Context(), userID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"saved_tracks": saved,
		"playlists":    playlists,
		"downloads":    downloads,
	})
}

func (h *Handler) ListHistory(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	entries, err := h.Media.ListHistory(r.Context(), userID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, entries)
}

func (h *Handler) ClearHistory(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if err := h.Media.ClearHistory(r.Context(), userID); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.Message(w, http.StatusOK, "history cleared")
}

type downloadLicenseRequest struct {
	AssetID  string `json:"asset_id"`
	DeviceID string `json:"device_id"`
}

type downloadLicenseResponse struct {
	LicenseKey string    `json:"license_key"`
	ExpiresAt  time.Time `json:"expires_at"`
	AssetID    uuid.UUID `json:"asset_id"`
	// DownloadURL is a short-lived presigned GET for the actual file
	// (fetch it promptly and store it offline under the license).
	// Omitted when the asset has no uploaded file (external HLS) or
	// storage is not configured — the license is still issued, as
	// before, but there are no bytes to hand out.
	DownloadURL          string     `json:"download_url,omitempty"`
	DownloadURLExpiresAt *time.Time `json:"download_url_expires_at,omitempty"`
	SizeBytes            int64      `json:"size_bytes"`
}

// IssueDownloadLicense backs POST /downloads/license. Downloads are
// a subscription feature, per the spec ("time-limited offline
// licenses tied to active subscriptions"): no active subscription
// means 403 SUBSCRIPTION_REQUIRED, for public tracks too. The one
// exception is the creator downloading their own content. The asset
// must exist and be published (or the caller's own draft).
func (h *Handler) IssueDownloadLicense(w http.ResponseWriter, r *http.Request) {
	var req downloadLicenseRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	assetID, err := uuid.Parse(req.AssetID)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid asset_id")
		return
	}
	if req.DeviceID == "" {
		httputil.Error(w, http.StatusBadRequest, "device_id is required")
		return
	}

	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	ctx := r.Context()
	asset, err := h.Media.FindByID(ctx, assetID)
	if err != nil || !visibleForPlayback(asset, userID, true) {
		httputil.Error(w, http.StatusNotFound, "media not found")
		return
	}

	// License can't outlive the subscription period, whichever is
	// shorter. The owner needs no subscription for their own file;
	// their license is simply the 30-day cap.
	expiresAt := time.Now().Add(30 * 24 * time.Hour)
	if userID != asset.CreatorID {
		sub, err := h.Subscriptions.FindActiveForUser(ctx, userID)
		if errors.Is(err, subscription.ErrNotFound) {
			httputil.ErrorCode(w, http.StatusForbidden, "SUBSCRIPTION_REQUIRED", "an active subscription is required to download for offline viewing")
			return
		}
		if err != nil {
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
		if sub.CurrentPeriodEnd.Before(expiresAt) {
			expiresAt = sub.CurrentPeriodEnd
		}
	}

	licenseKey, err := security.RandomToken(24)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	var sizeBytes int64
	if asset.SizeBytes != nil {
		sizeBytes = *asset.SizeBytes
	}
	if err := h.Media.IssueDownloadLicense(ctx, userID, assetID, req.DeviceID, licenseKey, expiresAt, sizeBytes); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if err := h.Media.IncrementDownloadCount(ctx, assetID); err != nil {
		// Non-fatal — the license was already issued successfully.
		_ = err
	}

	resp := downloadLicenseResponse{
		LicenseKey: licenseKey, ExpiresAt: expiresAt,
		AssetID: assetID, SizeBytes: sizeBytes,
	}
	// Hand out the bytes the same way playback does: a presigned GET
	// straight from R2/S3 (Range-capable, never proxied), with the
	// playback TTL. The license outlives the URL on purpose — the
	// client downloads once, then the license governs offline use.
	if asset.ObjectKey != nil && *asset.ObjectKey != "" &&
		h.Storage != nil && h.Storage.Configured() {
		ttl := h.PlaybackTTL
		if ttl <= 0 {
			ttl = 2 * time.Hour
		}
		if signedURL, err := h.Storage.PresignGet(*asset.ObjectKey, ttl); err == nil {
			urlExpiresAt := time.Now().UTC().Add(ttl)
			resp.DownloadURL = signedURL
			resp.DownloadURLExpiresAt = &urlExpiresAt
		}
	}
	privateNoStore(w)
	httputil.JSON(w, http.StatusCreated, resp)
}

// ListVideos backs GET /videos: a bare array of published public videos.
func (h *Handler) ListVideos(w http.ResponseWriter, r *http.Request) {
	assets, err := h.Media.ListPublishedByType(r.Context(), TypeVideo, 50)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if assets == nil {
		assets = []Asset{}
	}
	stripPublicURLsAll(assets)
	httputil.JSON(w, http.StatusOK, assets)
}

type videoDetailResponse struct {
	Video   *Asset  `json:"video"`
	Related []Asset `json:"related"`
}

// VideoDetail backs GET /videos/{id}: {video, related}.
func (h *Handler) VideoDetail(w http.ResponseWriter, r *http.Request) {
	assetID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid video id")
		return
	}
	asset, err := h.Media.FindByID(r.Context(), assetID)
	if err != nil || asset.MediaType != TypeVideo {
		httputil.Error(w, http.StatusNotFound, "video not found")
		return
	}
	// Metadata is the paywall teaser; the file itself only comes from
	// the playback endpoint after the entitlement check. The owner
	// keeps the keys for studio round-tripping.
	if userID, ok := callerID(r); !ok || userID != asset.CreatorID {
		stripPublicURLs(asset)
	}
	related, err := h.Media.Related(r.Context(), asset, 12)
	if err != nil {
		related = []Asset{}
	}
	if related == nil {
		related = []Asset{}
	}
	stripPublicURLsAll(related)
	httputil.JSON(w, http.StatusOK, videoDetailResponse{Video: asset, Related: related})
}

type playlistDetailResponse struct {
	Playlist *Playlist `json:"playlist"`
	Tracks   []Asset   `json:"tracks"`
}

// PlaylistDetail backs GET /playlists/{id}: {playlist, tracks}. A private
// playlist is only visible to its owner (404 for everyone else).
func (h *Handler) PlaylistDetail(w http.ResponseWriter, r *http.Request) {
	playlistID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid playlist id")
		return
	}
	playlist, err := h.Media.FindPlaylistByID(r.Context(), playlistID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "playlist not found")
		return
	}
	if !playlist.IsPublic {
		userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
		if !ok || userID != playlist.UserID {
			httputil.Error(w, http.StatusNotFound, "playlist not found")
			return
		}
	}
	tracks, err := h.Media.PlaylistTracks(r.Context(), playlistID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if tracks == nil {
		tracks = []Asset{}
	}
	stripPublicURLsAll(tracks)
	httputil.JSON(w, http.StatusOK, playlistDetailResponse{Playlist: playlist, Tracks: tracks})
}
