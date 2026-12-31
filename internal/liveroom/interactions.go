package liveroom

import (
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/ws"
)

func callerID(r *http.Request) (uuid.UUID, bool) {
	id, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	return id, ok
}

// LikeRoom/UnlikeRoom back POST|DELETE /live-rooms/{roomID}/like:
// idempotent per viewer, answering {room_id, event_id, liked,
// like_count}. The room detail carries the initial liked/like_count.
func (h *Handler) LikeRoom(w http.ResponseWriter, r *http.Request) {
	h.setRoomLike(w, r, true)
}

func (h *Handler) UnlikeRoom(w http.ResponseWriter, r *http.Request) {
	h.setRoomLike(w, r, false)
}

func (h *Handler) setRoomLike(w http.ResponseWriter, r *http.Request, like bool) {
	roomID, err := uuid.Parse(chi.URLParam(r, "roomID"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid room id")
		return
	}
	userID, ok := callerID(r)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	room, err := h.Rooms.FindByID(r.Context(), roomID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "room not found")
		return
	}
	count, err := h.Rooms.SetLike(r.Context(), userID, roomID, like)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	h.Hub.Broadcast(ws.RoomChannel(roomID), "stream.likes", map[string]interface{}{
		"room_id": roomID, "event_id": room.EventID, "like_count": count,
	})
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"room_id": roomID, "event_id": room.EventID,
		"liked": like, "like_count": count,
	})
}

// FollowRoomCreator/UnfollowRoomCreator back
// POST|DELETE /live-rooms/{roomID}/follow: follow the room's creator
// straight from the live viewer, without resolving the creator id
// first. Answers {room_id, creator_id, followed, follower_count}.
func (h *Handler) FollowRoomCreator(w http.ResponseWriter, r *http.Request) {
	h.setRoomFollow(w, r, true)
}

func (h *Handler) UnfollowRoomCreator(w http.ResponseWriter, r *http.Request) {
	h.setRoomFollow(w, r, false)
}

func (h *Handler) setRoomFollow(w http.ResponseWriter, r *http.Request, follow bool) {
	roomID, err := uuid.Parse(chi.URLParam(r, "roomID"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid room id")
		return
	}
	userID, ok := callerID(r)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	room, err := h.Rooms.FindByID(r.Context(), roomID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "room not found")
		return
	}
	if follow && room.CreatorID == userID {
		httputil.Error(w, http.StatusBadRequest, "you cannot follow yourself")
		return
	}
	count, err := h.Rooms.SetFollowCreator(r.Context(), userID, room.CreatorID, follow)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"room_id": roomID, "creator_id": room.CreatorID,
		"followed": follow, "follower_count": count,
	})
}

// ListEventComments backs GET /events/{slug}/comments (public): the
// live comments of the event's room (live preferred), [] when the
// event has no room yet. Same message shape as the room chat list.
func (h *Handler) ListEventComments(w http.ResponseWriter, r *http.Request) {
	_, room, err := h.Rooms.RoomForEventRef(r.Context(), chi.URLParam(r, "slug"))
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "event not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if room == nil {
		httputil.JSON(w, http.StatusOK, []ChatMessage{})
		return
	}
	h.listChat(w, r, room.ID)
}

// PostEventComment backs POST /events/{id}/comments {body}: post a
// public comment on the live event (same policy/blocked/keyword
// gates as room chat). 409 when the event has no room yet.
func (h *Handler) PostEventComment(w http.ResponseWriter, r *http.Request) {
	ref := chi.URLParam(r, "id")
	if ref == "" {
		ref = chi.URLParam(r, "slug")
	}
	_, room, err := h.Rooms.RoomForEventRef(r.Context(), ref)
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "event not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if room == nil {
		httputil.ErrorCode(w, http.StatusConflict, "NO_LIVE_ROOM",
			"comments open when the live room is created")
		return
	}
	h.postChat(w, r, room.ID)
}

type blockRoomUserRequest struct {
	UserID string `json:"user_id"`
	Handle string `json:"handle"`
	Reason string `json:"reason"`
}

// BlockRoomUser backs POST /live-rooms/{roomID}/blocked-users
// {user_id|handle, reason?} (room creator only): the blocked viewer
// can no longer chat in any of the creator's rooms. Answers the
// restricted entry so the UI can update without a refetch.
func (h *Handler) BlockRoomUser(w http.ResponseWriter, r *http.Request) {
	roomID, err := uuid.Parse(chi.URLParam(r, "roomID"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid room id")
		return
	}
	var req blockRoomUserRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	ref := strings.TrimSpace(req.UserID)
	if ref == "" {
		ref = strings.TrimSpace(req.Handle)
	}
	if ref == "" {
		httputil.Error(w, http.StatusBadRequest, "user_id or handle is required")
		return
	}
	if status, msg, err := h.checkOwnership(r, roomID); err != nil {
		httputil.Error(w, status, msg)
		return
	}
	creatorID, _ := callerID(r)
	blockedID, handle, err := h.Rooms.ResolveUserRef(r.Context(), ref)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "user not found")
		return
	}
	if blockedID == creatorID {
		httputil.Error(w, http.StatusBadRequest, "you cannot block yourself")
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if len(reason) > 280 {
		reason = reason[:280]
	}
	if err := h.Rooms.BlockInRoom(r.Context(), creatorID, blockedID, reason); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"room_id": roomID, "blocked": true,
		"restricted_users": []map[string]interface{}{{
			"user_id": blockedID, "handle": handle, "reason": reason,
		}},
	})
}

// UnblockRoomUser backs DELETE
// /live-rooms/{roomID}/blocked-users/{userID} (room creator only;
// userID may be a handle).
func (h *Handler) UnblockRoomUser(w http.ResponseWriter, r *http.Request) {
	roomID, err := uuid.Parse(chi.URLParam(r, "roomID"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid room id")
		return
	}
	if status, msg, err := h.checkOwnership(r, roomID); err != nil {
		httputil.Error(w, status, msg)
		return
	}
	creatorID, _ := callerID(r)
	blockedID, handle, err := h.Rooms.ResolveUserRef(r.Context(), chi.URLParam(r, "userID"))
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "user not found")
		return
	}
	if err := h.Rooms.UnblockInRoom(r.Context(), creatorID, blockedID); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"room_id": roomID, "blocked": false,
		"user_id": blockedID, "handle": handle,
	})
}
