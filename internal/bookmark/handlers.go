package bookmark

import (
	"errors"
	"net/http"

	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
)

type Handler struct {
	Bookmarks *Repository
}

func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	items, err := h.Bookmarks.List(r.Context(), userID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, items)
}

type addRequest struct {
	TargetType string `json:"target_type"`
	TargetID   string `json:"target_id"`
}

func (h *Handler) Add(w http.ResponseWriter, r *http.Request) {
	var req addRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	targetID, err := uuid.Parse(req.TargetID)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid target_id")
		return
	}
	if !ValidTargetType(req.TargetType) {
		httputil.Error(w, http.StatusBadRequest, "invalid target_type")
		return
	}

	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if err := h.Bookmarks.Add(r.Context(), userID, req.TargetType, targetID); err != nil {
		switch {
		case errors.Is(err, ErrTargetNotFound):
			httputil.Error(w, http.StatusNotFound, "that "+req.TargetType+" was not found")
		case errors.Is(err, ErrMigration005):
			httputil.ErrorCode(w, http.StatusNotImplemented, "MIGRATION_REQUIRED",
				"saving albums/playlists needs migrations/005_gaps.sql to be run on the database first")
		default:
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		}
		return
	}
	httputil.JSON(w, http.StatusCreated, map[string]interface{}{
		"message": "bookmarked", "bookmarked": true,
		"target_type": req.TargetType, "target_id": targetID,
	})
}

func (h *Handler) Remove(w http.ResponseWriter, r *http.Request) {
	var req addRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	targetID, err := uuid.Parse(req.TargetID)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid target_id")
		return
	}
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if err := h.Bookmarks.Remove(r.Context(), userID, req.TargetType, targetID); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"message": "bookmark removed", "bookmarked": false,
		"target_type": req.TargetType, "target_id": targetID,
	})
}
