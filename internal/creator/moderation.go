package creator

import (
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
)

// NormalizeKeywords trims, drops empties and dedupes
// case-insensitively, preserving the creator's first spelling. The
// chat gate matches case-insensitively, so "Spam" and "spam" are the
// same keyword and only one row should exist.
func NormalizeKeywords(keywords []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, kw := range keywords {
		kw = strings.TrimSpace(kw)
		if kw == "" || len(kw) > 64 {
			continue
		}
		key := strings.ToLower(kw)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, kw)
		if len(out) >= 100 {
			break
		}
	}
	return out
}

type moderateCommentRequest struct {
	Status string `json:"status"` // visible | approved | pinned | hidden | removed
}

// ModerateAudienceComment backs PATCH
// /creator/audience/comments/{id} {status}: the studio moderation
// action on one chat message (remove/hide/restore/pin), persisted on
// live_chat_messages so the public comment list reflects it at once.
func (h *Handler) ModerateAudienceComment(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	messageID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid comment id")
		return
	}
	var req moderateCommentRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	status := strings.ToLower(strings.TrimSpace(req.Status))
	switch status {
	case "visible", "approved", "pinned", "hidden", "removed":
	default:
		httputil.Error(w, http.StatusBadRequest,
			"status must be visible, approved, pinned, hidden or removed")
		return
	}
	comment, err := h.Creators.ModerateAudienceComment(r.Context(), creatorID, messageID, status)
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "comment not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"comment": comment, "status": comment.Status,
	})
}

type addKeywordRequest struct {
	Keyword string `json:"keyword"`
}

// AddModerationKeyword backs POST /creator/moderation-keywords
// {keyword}; RemoveModerationKeyword backs DELETE
// /creator/moderation-keywords/{keyword} (or a {keyword} body). Both
// answer the full persisted list: {keywords:[...]}.
func (h *Handler) AddModerationKeyword(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	var req addKeywordRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	keywords := NormalizeKeywords([]string{req.Keyword})
	if len(keywords) == 0 {
		httputil.Error(w, http.StatusBadRequest, "keyword is required (max 64 characters)")
		return
	}
	list, err := h.Creators.AddModerationKeyword(r.Context(), creatorID, keywords[0])
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string][]string{"keywords": list})
}

func (h *Handler) RemoveModerationKeyword(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	keyword := strings.TrimSpace(chi.URLParam(r, "keyword"))
	if keyword == "" && r.Body != nil {
		var req addKeywordRequest
		if err := httputil.DecodeLenient(r, &req); err == nil {
			keyword = strings.TrimSpace(req.Keyword)
		}
	}
	if keyword == "" {
		httputil.Error(w, http.StatusBadRequest, "keyword is required")
		return
	}
	list, err := h.Creators.RemoveModerationKeyword(r.Context(), creatorID, keyword)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string][]string{"keywords": list})
}
