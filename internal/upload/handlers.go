package upload

import (
	"errors"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/security"
)

// Handler serves the creator upload endpoints. Until storage is
// configured they answer 501 STORAGE_NOT_CONFIGURED instead of
// minting URLs that can't work.
type Handler struct {
	Service *Service
	// PresignTTL is how long the PUT URL stays valid; zero means 15m.
	PresignTTL time.Duration
	// ImageOnly restricts presign to image kinds. The generic
	// /uploads routes (any signed-in user: avatar, banner, playlist
	// cover) set it — audio/video uploads stay creator-only.
	ImageOnly bool
	// AllowGiftIcon permits kind=gift_icon. Only the admin upload
	// routes set it; gift icons are catalog artwork, not user media.
	AllowGiftIcon bool
}

func (h *Handler) configured() bool {
	return h != nil && h.Service.Configured()
}

// WriteError maps an upload validation failure onto HTTP. Exported
// for the attach flows in other packages (event poster, profile
// avatar/banner, playlist cover, admin gift icon) so every image
// field answers with the same codes.
func WriteError(w http.ResponseWriter, err error) { writeValidationError(w, err) }

func writeValidationError(w http.ResponseWriter, err error) {
	var ve *ValidationError
	if errors.As(err, &ve) {
		status := http.StatusBadRequest
		switch {
		case ve.TooLarge:
			status = http.StatusRequestEntityTooLarge
		case ve.Code == "STORAGE_NOT_CONFIGURED":
			status = http.StatusNotImplemented
		case ve.Code == "UPLOAD_NOT_FOUND":
			status = http.StatusNotFound
		case ve.Code == "ALREADY_REGISTERED" || ve.Code == "UPLOAD_DELETED":
			status = http.StatusConflict
		}
		httputil.ErrorCode(w, status, ve.Code, ve.Message)
		return
	}
	httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
}

func creatorIDFrom(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	creatorID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return uuid.Nil, false
	}
	return creatorID, true
}

type presignRequest struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	// Kind is audio|video|poster|avatar|banner|album_cover|
	// playlist_cover|gift_icon (music/track/cover aliases accepted).
	// Optional: inferred from content_type when omitted, but when sent
	// it must agree with the file — that is what stops a video file
	// being published through the music tab and vice versa.
	Kind string `json:"kind"`
}

type presignResponse struct {
	UploadURL    string            `json:"upload_url"`
	Method       string            `json:"method"`
	Headers      map[string]string `json:"headers"` // must be sent exactly as-is on the PUT
	ObjectKey    string            `json:"object_key"`
	Kind         string            `json:"kind"`
	ContentType  string            `json:"content_type"`
	SizeBytes    int64             `json:"size_bytes"`
	PublicURL    string            `json:"public_url,omitempty"` // image kinds only
	ExpiresAt    time.Time         `json:"expires_at"`
	MaxSizeBytes int64             `json:"max_size_bytes"`
}

// Presign validates the declared file (kind/type/extension/size),
// records the upload, then returns a short-lived PUT URL scoped to
// one fresh object key under the creator's own prefix. The browser
// PUTs bytes straight to storage, then calls Confirm.
func (h *Handler) Presign(w http.ResponseWriter, r *http.Request) {
	if !h.configured() {
		httputil.ErrorCode(w, http.StatusNotImplemented, "STORAGE_NOT_CONFIGURED",
			"uploads are not configured yet — storage credentials are missing")
		return
	}
	var req presignRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	contentType := normalizeContentType(req.ContentType)
	kind, limit, err := h.Service.Limits.ValidateDeclared(req.Kind, req.Filename, contentType, req.SizeBytes)
	if err != nil {
		writeValidationError(w, err)
		return
	}
	if h.ImageOnly && !IsImageKind(kind) {
		httputil.ErrorCode(w, http.StatusForbidden, "IMAGE_UPLOADS_ONLY",
			"this endpoint only accepts image uploads (avatar, banner, cover)")
		return
	}
	if kind == KindGiftIcon && !h.AllowGiftIcon {
		httputil.ErrorCode(w, http.StatusForbidden, "GIFT_ICON_ADMIN_ONLY",
			"gift icons are uploaded from the admin console")
		return
	}
	creatorID, ok := creatorIDFrom(w, r)
	if !ok {
		return
	}

	random, err := security.RandomToken(12)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	// Kind segment + random prefix: two uploads of "track.mp3" never
	// collide, and the creator prefix keeps one creator's objects
	// from another's (ownership checks rely on it).
	objectKey := "uploads/" + creatorID.String() + "/" + kind + "/" +
		random + "-" + sanitizeFilename(req.Filename)

	ttl := h.PresignTTL
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	expiresAt := time.Now().UTC().Add(ttl)
	uploadURL, err := h.Service.Storage.PresignPut(objectKey, contentType, ttl)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	// Record the presign so confirm/registration can check the real
	// object against what was declared. A missing uploads table
	// (migration 004 not run yet) degrades to stateless HEAD checks
	// rather than breaking uploads; any other DB error is real.
	if h.Service.Store != nil {
		err := h.Service.Store.Create(r.Context(), Record{
			CreatorID:         creatorID,
			ObjectKey:         objectKey,
			Kind:              kind,
			Filename:          sanitizeFilename(req.Filename),
			ContentType:       contentType,
			DeclaredSizeBytes: req.SizeBytes,
			ExpiresAt:         expiresAt,
		})
		// IsCheckViolation: migration 007 not run yet, so the old
		// uploads.kind CHECK rejects the new image kinds. Degrade to
		// stateless HEAD verification like a missing table rather
		// than breaking avatar/banner uploads until it runs.
		if err != nil && !IsMissingTable(err) && !IsCheckViolation(err) {
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
	}

	resp := presignResponse{
		UploadURL:    uploadURL,
		Method:       http.MethodPut,
		Headers:      map[string]string{"Content-Type": contentType},
		ObjectKey:    objectKey,
		Kind:         kind,
		ContentType:  contentType,
		SizeBytes:    req.SizeBytes,
		ExpiresAt:    expiresAt,
		MaxSizeBytes: limit,
	}
	if IsImageKind(kind) {
		resp.PublicURL = h.Service.Storage.PublicURL(objectKey)
	}
	httputil.JSON(w, http.StatusOK, resp)
}

type confirmRequest struct {
	ObjectKey string `json:"object_key"`
}

type confirmResponse struct {
	ObjectKey   string `json:"object_key"`
	Kind        string `json:"kind"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	Status      string `json:"status"`
	PublicURL   string `json:"public_url,omitempty"`
	// ImageURL is the displayable URL for an image upload (public
	// base or signed GET) so the client can preview it before
	// attaching. Attach with object_key, not this URL.
	ImageURL string `json:"image_url,omitempty"`
}

// Confirm HEAD-checks the object the browser just PUT: it must exist
// under the creator's prefix with an allowed type and a real size
// inside the kind cap. Only then may it be registered as content.
// Idempotent — confirming twice returns the same verified result.
func (h *Handler) Confirm(w http.ResponseWriter, r *http.Request) {
	if !h.configured() {
		httputil.ErrorCode(w, http.StatusNotImplemented, "STORAGE_NOT_CONFIGURED",
			"uploads are not configured yet — storage credentials are missing")
		return
	}
	var req confirmRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	creatorID, ok := creatorIDFrom(w, r)
	if !ok {
		return
	}
	verified, err := h.Service.Verify(r.Context(), creatorID, req.ObjectKey, "")
	if err != nil {
		writeValidationError(w, err)
		return
	}
	httputil.JSON(w, http.StatusOK, confirmResponse{
		ObjectKey:   verified.ObjectKey,
		Kind:        verified.Kind,
		ContentType: verified.ContentType,
		SizeBytes:   verified.SizeBytes,
		Status:      StatusConfirmed,
		PublicURL:   verified.PublicURL,
		ImageURL:    verified.DisplayURL,
	})
}

// DeleteFile removes one unregistered upload: DELETE
// /creator/uploads?object_key=... (or a JSON body {"object_key":...}).
// Registered files are refused — delete the catalog content instead,
// which removes the DB row and the storage objects together.
func (h *Handler) DeleteFile(w http.ResponseWriter, r *http.Request) {
	if !h.configured() {
		httputil.ErrorCode(w, http.StatusNotImplemented, "STORAGE_NOT_CONFIGURED",
			"uploads are not configured yet — storage credentials are missing")
		return
	}
	objectKey := strings.TrimSpace(r.URL.Query().Get("object_key"))
	if objectKey == "" && r.Body != nil {
		var req confirmRequest
		if err := httputil.DecodeLenient(r, &req); err == nil {
			objectKey = strings.TrimSpace(req.ObjectKey)
		}
	}
	if objectKey == "" {
		httputil.Error(w, http.StatusBadRequest, "object_key is required")
		return
	}
	creatorID, ok := creatorIDFrom(w, r)
	if !ok {
		return
	}
	if err := h.Service.DeleteFile(r.Context(), creatorID, objectKey); err != nil {
		writeValidationError(w, err)
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"message":    "file deleted",
		"object_key": objectKey,
		"deleted":    true,
	})
}

// sanitizeFilename keeps a readable name for the object key but strips
// anything that could escape the prefix or break the URL.
func sanitizeFilename(name string) string {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	var b strings.Builder
	for _, c := range name {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '.', c == '-', c == '_':
			b.WriteRune(c)
		default:
			b.WriteByte('-')
		}
	}
	cleaned := strings.Trim(b.String(), ".-")
	if cleaned == "" {
		return "file"
	}
	if len(cleaned) > 100 {
		cleaned = cleaned[len(cleaned)-100:]
	}
	return cleaned
}
