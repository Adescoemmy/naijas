package forum

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
)

type Handler struct {
	Forum *Repository
}

func (h *Handler) ListPosts(w http.ResponseWriter, r *http.Request) {
	topic := r.URL.Query().Get("topic") // "" means all topics
	if topic != "" && topic != TopicGist && topic != TopicPolitics && topic != TopicCulture {
		httputil.Error(w, http.StatusBadRequest, "topic must be gist, politics or culture")
		return
	}
	viewerID, _ := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	posts, err := h.Forum.ListPosts(r.Context(), topic, 50, viewerID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, posts)
}

type createPostRequest struct {
	Topic string `json:"topic"`
	Body  string `json:"body"`
}

func (h *Handler) CreatePost(w http.ResponseWriter, r *http.Request) {
	var req createPostRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Topic != TopicGist && req.Topic != TopicPolitics && req.Topic != TopicCulture {
		httputil.Error(w, http.StatusBadRequest, "topic must be gist, politics or culture")
		return
	}
	if req.Body == "" {
		httputil.Error(w, http.StatusBadRequest, "body is required")
		return
	}

	authorID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	post, err := h.Forum.CreatePost(r.Context(), authorID, req.Topic, req.Body)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusCreated, post)
}

type createReplyRequest struct {
	Body string `json:"body"`
}

func (h *Handler) CreateReply(w http.ResponseWriter, r *http.Request) {
	postID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid post id")
		return
	}

	var req createReplyRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Body == "" {
		httputil.Error(w, http.StatusBadRequest, "body is required")
		return
	}

	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	reply, err := h.Forum.CreateReply(r.Context(), postID, userID, req.Body)
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "post not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusCreated, reply)
}

// GetPost is the detail view: post + replies + counts. Public like
// the list; a signed-in caller also gets their reacted state.
func (h *Handler) GetPost(w http.ResponseWriter, r *http.Request) {
	postID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid post id")
		return
	}
	viewerID, _ := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	post, err := h.Forum.GetPost(r.Context(), postID, viewerID)
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "post not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, post)
}

// React toggles the caller's reaction on a post and returns the new
// count/state so the UI can update without a refetch.
func (h *Handler) React(w http.ResponseWriter, r *http.Request) {
	postID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid post id")
		return
	}
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	count, reacted, err := h.Forum.ToggleReaction(r.Context(), postID, userID)
	switch {
	case errors.Is(err, ErrNotFound):
		httputil.Error(w, http.StatusNotFound, "post not found")
	case errors.Is(err, ErrMigration005):
		httputil.ErrorCode(w, http.StatusNotImplemented, "MIGRATION_REQUIRED",
			"reactions need migrations/005_gaps.sql to be run on the database first")
	case err != nil:
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
	default:
		httputil.JSON(w, http.StatusOK, map[string]interface{}{
			"reactions":      count,
			"reaction_count": count,
			"reacted":        reacted,
		})
	}
}
