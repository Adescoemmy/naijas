package creator

import (
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/media"
	"naija-stream-auth/internal/upload"
)

// This file is the studio catalog write path for uploaded files:
// registering a verified upload as a track/video (CreateContent in
// studio.go delegates here for the storage checks) and deleting
// content together with its storage objects.

// writeUploadError maps upload validation failures onto HTTP the same
// way internal/upload's handlers do.
func writeUploadError(w http.ResponseWriter, err error) {
	var ve *upload.ValidationError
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

// verifiedUpload HEAD-verifies an object key the creator claims to
// have uploaded. Registration never trusts the client's word that the
// bytes landed, are the right kind, or fit the size cap.
func (h *Handler) verifiedUpload(r *http.Request, creatorID uuid.UUID, objectKey, wantKind string) (*upload.Verified, error) {
	if h.Uploads == nil || !h.Uploads.Configured() {
		return nil, &upload.ValidationError{Code: "STORAGE_NOT_CONFIGURED",
			Message: "uploads are not configured yet — storage credentials are missing"}
	}
	return h.Uploads.Verify(r.Context(), creatorID, objectKey, wantKind)
}

// deleteStorageObjects removes the file + poster behind a deleted
// asset/album. Best-effort with an honest result: the DB row is
// already gone, so a storage failure is reported, not hidden, and
// the orphaned key is named for manual cleanup.
func (h *Handler) deleteStorageObjects(r *http.Request, keys ...*string) (deleted bool, failed []string) {
	deleted = true
	for _, key := range keys {
		if key == nil || *key == "" || !strings.HasPrefix(*key, "uploads/") {
			continue
		}
		if h.Uploads == nil {
			deleted = false
			failed = append(failed, *key)
			continue
		}
		if err := h.Uploads.DeleteObject(r.Context(), *key); err != nil {
			deleted = false
			failed = append(failed, *key)
		}
	}
	return deleted, failed
}

// contentInputFromRequest resolves the create-content payload into a
// media.ContentInput, verifying uploaded objects (main file + poster)
// against storage. External http(s) playback URLs (seeded/Cloudflare
// HLS) register without storage, as before.
func (h *Handler) contentInputFromRequest(
	r *http.Request, creatorID uuid.UUID, req createContentRequest, mediaType, access, status string, albumID *uuid.UUID,
) (media.ContentInput, error) {
	in := media.ContentInput{
		Title:       strings.TrimSpace(req.Title),
		Description: req.Description,
		Genre:       req.Genre,
		MediaType:   mediaType,
		Access:      access,
		Status:      status,
		DurationSec: req.durationSec(),
		AlbumID:     albumID,
		TrackNumber: req.TrackNumber,
	}

	objectRef := strings.TrimSpace(req.ObjectKey)
	if objectRef == "" {
		objectRef = strings.TrimSpace(req.URL)
	}
	if objectRef == "" {
		objectRef = strings.TrimSpace(req.HLSMasterURL)
	}
	switch {
	case strings.HasPrefix(objectRef, "uploads/"):
		verified, err := h.verifiedUpload(r, creatorID, objectRef, upload.KindForMediaType(mediaType))
		if err != nil {
			return in, err
		}
		in.ObjectKey = verified.ObjectKey
		in.ContentType = &verified.ContentType
		in.SizeBytes = &verified.SizeBytes
	case strings.HasPrefix(objectRef, "https://") || strings.HasPrefix(objectRef, "http://"):
		in.ExternalURL = objectRef
	default:
		return in, &upload.ValidationError{Code: "INVALID_OBJECT_KEY",
			Message: "object_key must be an uploaded file key or an http(s) playback URL"}
	}

	// Poster/cover: an uploaded image key (verified) or an external
	// artwork URL. A cover_url that is really an object key is
	// treated as the former.
	coverKey := strings.TrimSpace(req.CoverObjectKey)
	if coverKey == "" && req.CoverURL != nil && strings.HasPrefix(*req.CoverURL, "uploads/") {
		coverKey = *req.CoverURL
	}
	if coverKey != "" {
		verified, err := h.verifiedUpload(r, creatorID, coverKey, upload.KindPoster)
		if err != nil {
			return in, err
		}
		in.CoverObjectKey = &verified.ObjectKey
		if verified.PublicURL != "" {
			in.CoverURL = &verified.PublicURL
		}
	} else if req.CoverURL != nil && *req.CoverURL != "" {
		if !strings.HasPrefix(*req.CoverURL, "https://") && !strings.HasPrefix(*req.CoverURL, "http://") {
			return in, &upload.ValidationError{Code: "INVALID_COVER_URL",
				Message: "cover_url must be an http(s) URL or an uploaded poster key"}
		}
		in.CoverURL = req.CoverURL
	}
	return in, nil
}
