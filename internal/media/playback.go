package media

import (
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
)

// stripPublicURLs removes storage keys and raw playback references
// from an asset leaving through a public catalog endpoint. Playback
// is only ever handed out by the playback endpoint, after the
// entitlement check — a catalog response must not be a side door
// around it (especially with STORAGE_PUBLIC_BASE set, where a leaked
// key is a readable file).
// StripPublicURLs is stripPublicURLs for other packages serving
// public catalog assets (discovery artist page).
func StripPublicURLs(assets []Asset) { stripPublicURLsAll(assets) }

func stripPublicURLs(a *Asset) {
	a.ObjectKey = nil
	a.CoverObjectKey = nil
	a.HLSMasterURL = nil
}

func stripPublicURLsAll(assets []Asset) {
	for i := range assets {
		stripPublicURLs(&assets[i])
	}
}

// callerID extracts the optional-auth user, if any.
func callerID(r *http.Request) (uuid.UUID, bool) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	return userID, ok
}

// entitledToPlay is the paid-media gate: public/unlisted assets play
// for anyone, subscribers-only assets need the owner or an active
// subscription. This is the check the old playback handler described
// in its comment but never actually performed.
func (h *Handler) entitledToPlay(r *http.Request, asset *Asset) bool {
	userID, hasUser := callerID(r)
	hasSubscription := false
	if hasUser && asset.Visibility == "subscribers" && h.Subscriptions != nil {
		_, err := h.Subscriptions.FindActiveForUser(r.Context(), userID)
		hasSubscription = err == nil
	}
	return playbackAllowed(asset, userID, hasUser, hasSubscription)
}

// playbackAllowed is the pure gate behind entitledToPlay (unit-tested
// without a database): owner always, subscribers-only needs an active
// subscription, everything else is open.
func playbackAllowed(asset *Asset, userID uuid.UUID, hasUser, hasSubscription bool) bool {
	if hasUser && userID == asset.CreatorID {
		return true
	}
	if asset.Visibility != "subscribers" {
		return true
	}
	return hasUser && hasSubscription
}

// visibleForPlayback: published assets are public; drafts/processing
// only exist for their owner (studio preview).
func visibleForPlayback(asset *Asset, userID uuid.UUID, hasUser bool) bool {
	if asset.Status == "published" {
		return true
	}
	return hasUser && userID == asset.CreatorID
}

type playbackResponse struct {
	PlaybackURL string     `json:"playback_url"`
	Signed      bool       `json:"signed"` // false = raw external URL, no signing configured
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	// SupportsRange: the URL serves HTTP Range requests, so the
	// player can seek. True for presigned R2/S3 file URLs (storage
	// answers Range natively and the signature only covers the host,
	// so a Range header never breaks it); false for external HLS,
	// where seeking is the HLS player's segment business.
	SupportsRange bool      `json:"supports_range"`
	AssetID       uuid.UUID `json:"asset_id"`
	MediaType     string    `json:"media_type"`
	Title         string    `json:"title"`
	CreatorName   string    `json:"creator_name,omitempty"`
	CoverURL      *string   `json:"cover_url,omitempty"`
	DurationSec   *int      `json:"duration_sec,omitempty"`
	ContentType   *string   `json:"content_type,omitempty"`
}

// TrackPlayback backs GET /media/tracks/{id}/playback.
func (h *Handler) TrackPlayback(w http.ResponseWriter, r *http.Request) {
	h.servePlayback(w, r, TypeTrack)
}

// VideoPlayback backs GET /media/videos/{id}/playback and
// GET /videos/{id}/playback.
func (h *Handler) VideoPlayback(w http.ResponseWriter, r *http.Request) {
	h.servePlayback(w, r, TypeVideo, TypeReplay)
}

// Playback backs GET /media/{id}/playback for either file kind.
func (h *Handler) Playback(w http.ResponseWriter, r *http.Request) {
	h.servePlayback(w, r, TypeTrack, TypeVideo, TypeReplay)
}

// servePlayback hands out a short-lived signed URL for an uploaded
// audio/video file (presigned R2/S3 GET), or a signed external HLS
// URL for seeded/Cloudflare content. Gates, in order: asset exists
// and is the expected kind, it is published (owner may preview own
// drafts), and subscribers-only assets require an active
// subscription. The raw object key never leaves the server.
//
// Range/seeking: the backend never proxies audio bytes. The browser
// fetches the presigned URL straight from R2/S3, which answers
// Range requests (206 + Content-Range) natively; the SigV4 signature
// covers only the host header (see storage.presign), so sending a
// Range header does not invalidate it. The bucket CORS policy must
// allow the Range request header and expose Content-Range/
// Accept-Ranges/Content-Length for the player to seek cross-origin
// (see .env.example). Signed-URL lifetime is PLAYBACK_TTL_MINUTES
// (default 120 — a listening session, not a shareable link), and
// this response itself is private/no-store so the signed URL never
// sits in a shared cache. STORAGE_PUBLIC_BASE (CDN) is deliberately
// covers-only: a public base would make paid files readable by
// anyone who learns a key, so audio always uses signed URLs.
func (h *Handler) servePlayback(w http.ResponseWriter, r *http.Request, wantTypes ...string) {
	assetID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid media id")
		return
	}
	asset, err := h.Media.FindByID(r.Context(), assetID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "media not found")
		return
	}
	typeOK := false
	for _, t := range wantTypes {
		if asset.MediaType == t {
			typeOK = true
		}
	}
	if !typeOK {
		httputil.Error(w, http.StatusNotFound, "media not found")
		return
	}

	userID, hasUser := callerID(r)
	if !visibleForPlayback(asset, userID, hasUser) {
		// Drafts/processing/failed assets do not exist publicly.
		httputil.Error(w, http.StatusNotFound, "media not found")
		return
	}
	if !h.entitledToPlay(r, asset) {
		httputil.ErrorCode(w, http.StatusForbidden, "SUBSCRIPTION_REQUIRED",
			"an active subscription is required to play this content")
		return
	}

	ttl := h.PlaybackTTL
	if ttl <= 0 {
		ttl = 2 * time.Hour
	}
	resp := playbackResponse{
		AssetID:     asset.ID,
		MediaType:   asset.MediaType,
		Title:       asset.Title,
		CreatorName: asset.CreatorName,
		CoverURL:    asset.CoverURL,
		DurationSec: asset.DurationSec,
		ContentType: asset.ContentType,
	}

	objectKey := ""
	if asset.ObjectKey != nil {
		objectKey = *asset.ObjectKey
	}
	if objectKey != "" {
		if h.Storage == nil || !h.Storage.Configured() {
			httputil.ErrorCode(w, http.StatusNotImplemented, "STORAGE_NOT_CONFIGURED",
				"file playback is not configured yet — storage credentials are missing")
			return
		}
		signedURL, err := h.Storage.PresignGet(objectKey, ttl)
		if err != nil {
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
		expiresAt := time.Now().UTC().Add(ttl)
		resp.PlaybackURL = signedURL
		resp.Signed = true
		resp.ExpiresAt = &expiresAt
		resp.SupportsRange = true
		privateNoStore(w)
		httputil.JSON(w, http.StatusOK, resp)
		return
	}

	// External reference (seeded HLS / Cloudflare): sign it the same
	// way live playback is signed when a signer is configured.
	if asset.HLSMasterURL == nil || !strings.HasPrefix(*asset.HLSMasterURL, "http") {
		httputil.ErrorCode(w, http.StatusConflict, "MEDIA_NOT_READY",
			"this content is not ready to play yet")
		return
	}
	subject := "media:" + asset.ID.String()
	if hasUser {
		subject = userID.String()
	}
	signed, err := h.Signer.SignURL(*asset.HLSMasterURL, subject)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	resp.PlaybackURL = signed.URL
	resp.Signed = signed.Signed
	if signed.Signed {
		resp.ExpiresAt = &signed.ExpiresAt
	}
	privateNoStore(w)
	httputil.JSON(w, http.StatusOK, resp)
}
