package creator

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/media"
	"naija-stream-auth/internal/upload"
)

// Studio albums: a creator groups uploaded tracks into an album whose
// cover is itself a verified poster upload. Tracks join via
// POST /creator/content {album_id} (ownership-checked there).

type createAlbumRequest struct {
	Title          string  `json:"title"`
	Genre          string  `json:"genre"`
	CoverURL       *string `json:"cover_url"`
	CoverObjectKey string  `json:"cover_object_key"`
	ReleaseDate    *string `json:"release_date"` // YYYY-MM-DD
}

// CreateAlbum backs POST /creator/albums.
func (h *Handler) CreateAlbum(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	var req createAlbumRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	title := strings.TrimSpace(req.Title)
	genre := strings.TrimSpace(req.Genre)
	if title == "" || genre == "" {
		httputil.Error(w, http.StatusBadRequest, "title and genre are required")
		return
	}
	if len(title) > 200 {
		httputil.Error(w, http.StatusBadRequest, "title is too long")
		return
	}
	if req.ReleaseDate != nil && *req.ReleaseDate != "" {
		if _, err := time.Parse("2006-01-02", *req.ReleaseDate); err != nil {
			httputil.Error(w, http.StatusBadRequest, "release_date must be YYYY-MM-DD")
			return
		}
	} else {
		req.ReleaseDate = nil
	}
	if h.Media == nil {
		httputil.Error(w, http.StatusInternalServerError, "content store is not configured")
		return
	}

	in := media.AlbumInput{Title: title, Genre: genre, ReleaseDate: req.ReleaseDate}
	coverKey := strings.TrimSpace(req.CoverObjectKey)
	if coverKey == "" && req.CoverURL != nil && strings.HasPrefix(*req.CoverURL, "uploads/") {
		coverKey = *req.CoverURL
	}
	if coverKey != "" {
		verified, err := h.verifiedUpload(r, creatorID, coverKey, upload.KindPoster)
		if err != nil {
			writeUploadError(w, err)
			return
		}
		in.CoverObjectKey = &verified.ObjectKey
		if verified.PublicURL != "" {
			in.CoverURL = &verified.PublicURL
		}
	} else if req.CoverURL != nil && *req.CoverURL != "" {
		if !strings.HasPrefix(*req.CoverURL, "https://") && !strings.HasPrefix(*req.CoverURL, "http://") {
			httputil.Error(w, http.StatusBadRequest, "cover_url must be an http(s) URL or an uploaded poster key")
			return
		}
		in.CoverURL = req.CoverURL
	}

	album, err := h.Media.CreateAlbum(r.Context(), creatorID, in)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if in.CoverObjectKey != nil && h.Uploads != nil {
		h.Uploads.MarkRegisteredAlbum(r.Context(), *in.CoverObjectKey, album.ID)
	}
	httputil.JSON(w, http.StatusCreated, album)
}

// ListAlbums backs GET /creator/albums: the creator's own albums,
// newest first, [] when none (the upload form's album picker and the
// studio content screen read this).
func (h *Handler) ListAlbums(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	if h.Media == nil {
		httputil.JSON(w, http.StatusOK, []media.Album{})
		return
	}
	albums, err := h.Media.ListAlbumsByCreator(r.Context(), creatorID, 100)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if albums == nil {
		albums = []media.Album{}
	}
	httputil.JSON(w, http.StatusOK, albums)
}

// DeleteAlbum backs DELETE /creator/albums/{id}: removes the album
// row (tracks survive with album_id NULL) and its cover object.
func (h *Handler) DeleteAlbum(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	albumID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid album id")
		return
	}
	if h.Media == nil {
		httputil.Error(w, http.StatusInternalServerError, "content store is not configured")
		return
	}
	album, err := h.Media.DeleteAlbum(r.Context(), creatorID, albumID)
	if errors.Is(err, media.ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "album not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	storageDeleted, failed := h.deleteStorageObjects(r, album.CoverObjectKey)
	resp := map[string]interface{}{
		"message":         "album deleted",
		"deleted":         true,
		"storage_deleted": storageDeleted,
	}
	if len(failed) > 0 {
		resp["warning"] = "album deleted but some storage objects could not be removed"
		resp["orphaned_object_keys"] = failed
	}
	httputil.JSON(w, http.StatusOK, resp)
}
