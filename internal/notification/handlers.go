package notification

import (
	"errors"
	"net/http"

	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
)

type Handler struct {
	Notifications *Repository
}

func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	items, err := h.Notifications.ListForUser(r.Context(), userID, 50)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	// Object shape (was a bare array): cleared_count lets the UI offer
	// Restore after a clear. The frontend adapter reads both shapes.
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"items":         items,
		"cleared_count": h.Notifications.ClearedCount(r.Context(), userID),
	})
}

func (h *Handler) clearOrRestore(w http.ResponseWriter, r *http.Request, restore bool) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	var count int
	var err error
	if restore {
		count, err = h.Notifications.Restore(r.Context(), userID)
	} else {
		count, err = h.Notifications.Clear(r.Context(), userID)
	}
	if errors.Is(err, ErrMigration005) {
		httputil.ErrorCode(w, http.StatusNotImplemented, "MIGRATION_REQUIRED",
			"clearing notifications needs migrations/005_gaps.sql to be run on the database first")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	items, err := h.Notifications.ListForUser(r.Context(), userID, 50)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"items":         items,
		"cleared_count": h.Notifications.ClearedCount(r.Context(), userID),
		"affected":      count,
	})
}

// Clear hides all current notifications (restorable).
func (h *Handler) Clear(w http.ResponseWriter, r *http.Request) { h.clearOrRestore(w, r, false) }

// Restore brings cleared notifications back.
func (h *Handler) Restore(w http.ResponseWriter, r *http.Request) { h.clearOrRestore(w, r, true) }

type markReadRequest struct {
	IDs []string `json:"ids"` // empty/omitted means "mark all read"
}

func (h *Handler) MarkRead(w http.ResponseWriter, r *http.Request) {
	var req markReadRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}

	ids := make([]uuid.UUID, 0, len(req.IDs))
	for _, raw := range req.IDs {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			httputil.Error(w, http.StatusBadRequest, "invalid notification id in ids")
			return
		}
		ids = append(ids, parsed)
	}

	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if err := h.Notifications.MarkRead(r.Context(), userID, ids); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.Message(w, http.StatusOK, "marked read")
}

type registerPushTokenRequest struct {
	Platform string `json:"platform"` // ios, android or web
	Token    string `json:"token"`
}

func (h *Handler) RegisterPushToken(w http.ResponseWriter, r *http.Request) {
	var req registerPushTokenRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Platform != "ios" && req.Platform != "android" && req.Platform != "web" {
		httputil.Error(w, http.StatusBadRequest, "platform must be ios, android or web")
		return
	}
	if req.Token == "" {
		httputil.Error(w, http.StatusBadRequest, "token is required")
		return
	}

	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if err := h.Notifications.RegisterPushToken(r.Context(), userID, req.Platform, req.Token); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.Message(w, http.StatusOK, "push token registered")
}
