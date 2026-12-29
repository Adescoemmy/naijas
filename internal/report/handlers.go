package report

import (
	"net/http"

	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
)

type Handler struct {
	Reports *Repository
}

type createRequest struct {
	TargetType string  `json:"target_type"`
	TargetID   string  `json:"target_id"`
	Reason     string  `json:"reason"`
	Notes      *string `json:"notes"`
}

func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	var req createRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	targetID, err := uuid.Parse(req.TargetID)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid target_id")
		return
	}
	if req.Reason == "" {
		httputil.Error(w, http.StatusBadRequest, "reason is required")
		return
	}
	switch req.TargetType {
	case TargetEvent, TargetLiveRoom, TargetMediaAsset, TargetComment, TargetChatMessage, TargetUser, TargetForumPost:
	default:
		httputil.Error(w, http.StatusBadRequest, "invalid target_type")
		return
	}

	reporterID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	id, err := h.Reports.Create(r.Context(), reporterID, req.TargetType, targetID, req.Reason, req.Notes)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusCreated, map[string]string{"id": id.String()})
}
