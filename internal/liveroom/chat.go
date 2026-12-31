package liveroom

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/ws"
)

// maxChatBodyRunes caps a single chat message — long enough for a real
// sentence or two, short enough that one message can't flood the feed.
const maxChatBodyRunes = 500

// ContainsBlockedKeyword reports whether body contains any of the creator's
// moderation keywords as a case-insensitive substring. Substring (not
// whole-word) matching is deliberate: it catches keywords glued to other
// characters, at the cost of occasional false positives the creator chose
// by picking that keyword. Empty/whitespace keywords are ignored so a bad
// row can't block every message.
func ContainsBlockedKeyword(body string, keywords []string) bool {
	lowered := strings.ToLower(body)
	for _, kw := range keywords {
		kw = strings.ToLower(strings.TrimSpace(kw))
		if kw == "" {
			continue
		}
		if strings.Contains(lowered, kw) {
			return true
		}
	}
	return false
}

type postChatRequest struct {
	Body string `json:"body"`
	// MessageType is accepted for frontend convenience but only 'chat'
	// (or empty) is allowed here — super chats are paid and go through
	// their own flow, never a free field on this endpoint.
	MessageType string `json:"message_type"`
}

// PostChat posts one message to a live room's chat. Gates, in order, for
// everyone except the room's own creator (who can always speak in their
// own room):
//
//  1. comments switched on for the room (allow_comments)
//  2. not blocked by the creator (creator_blocked_users)
//  3. live-chat policy accepted (policy_acceptances) — 403
//     POLICY_REQUIRED with an action_url to the accept endpoint, so the
//     frontend can show the policy modal and retry
//  4. no creator moderation keyword in the body — 422
//
// On success the message is broadcast as chat.message to the room channel.
func (h *Handler) PostChat(w http.ResponseWriter, r *http.Request) {
	roomID, err := uuid.Parse(chi.URLParam(r, "roomID"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid room id")
		return
	}
	h.postChat(w, r, roomID)
}

// postChat is PostChat with the room already resolved (the event
// comments endpoint resolves event -> room first).
func (h *Handler) postChat(w http.ResponseWriter, r *http.Request, roomID uuid.UUID) {

	var req postChatRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	body := strings.TrimSpace(req.Body)
	if body == "" {
		httputil.Error(w, http.StatusBadRequest, "message body is required")
		return
	}
	if utf8.RuneCountInString(body) > maxChatBodyRunes {
		httputil.Error(w, http.StatusBadRequest, fmt.Sprintf("message must be %d characters or less", maxChatBodyRunes))
		return
	}
	if req.MessageType != "" && req.MessageType != "chat" {
		httputil.Error(w, http.StatusBadRequest, "message_type must be 'chat'")
		return
	}

	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	ctx := r.Context()
	room, err := h.Rooms.FindByID(ctx, roomID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "room not found")
		return
	}

	if room.CreatorID != userID {
		if status, code, msg, action := h.checkChatGates(r, room, userID, body); status != 0 {
			if action != "" {
				httputil.ErrorCodeWithAction(w, status, code, msg, action)
			} else {
				httputil.ErrorCode(w, status, code, msg)
			}
			return
		}
	}

	message, err := h.Rooms.InsertChatMessage(ctx, roomID, userID, body)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	h.Hub.Broadcast(ws.RoomChannel(roomID), "chat.message", message)
	httputil.JSON(w, http.StatusCreated, message)
}

// checkChatGates runs the non-creator chat gates. A zero status means the
// message may proceed; otherwise status/code/msg (and an optional
// action_url) describe the rejection.
func (h *Handler) checkChatGates(r *http.Request, room *LiveRoom, userID uuid.UUID, body string) (status int, code, msg, action string) {
	ctx := r.Context()
	internal := func() (int, string, string, string) {
		return http.StatusInternalServerError, "INTERNAL", "something went wrong, please try again", ""
	}

	allowed, err := h.Rooms.AllowComments(ctx, room.ID)
	if err != nil {
		return internal()
	}
	if !allowed {
		return http.StatusForbidden, "COMMENTS_DISABLED", "comments are turned off for this stream", ""
	}

	blocked, err := h.Rooms.IsBlockedByCreator(ctx, room.CreatorID, userID)
	if err != nil {
		return internal()
	}
	if blocked {
		return http.StatusForbidden, "BLOCKED", "you cannot comment in this stream", ""
	}

	accepted, err := h.Rooms.HasAcceptedPolicy(ctx, userID, room.ID)
	if err != nil {
		return internal()
	}
	if !accepted {
		return http.StatusForbidden, "POLICY_REQUIRED",
			"please accept the live chat policy before commenting",
			fmt.Sprintf("/live-rooms/%s/policy-accept", room.ID)
	}

	keywords, err := h.Rooms.ModerationKeywords(ctx, room.CreatorID)
	if err != nil {
		return internal()
	}
	if ContainsBlockedKeyword(body, keywords) {
		// Don't echo which keyword matched — the list is the creator's
		// moderation tool, not something to help people probe around.
		return http.StatusUnprocessableEntity, "KEYWORD_BLOCKED",
			"your message contains a word that is not allowed in this stream", ""
	}

	return 0, "", "", ""
}

// AcceptChatPolicy records that the caller accepted the live-chat policy
// for this room, unlocking PostChat. Idempotent.
func (h *Handler) AcceptChatPolicy(w http.ResponseWriter, r *http.Request) {
	roomID, err := uuid.Parse(chi.URLParam(r, "roomID"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid room id")
		return
	}
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if _, err := h.Rooms.FindByID(r.Context(), roomID); err != nil {
		httputil.Error(w, http.StatusNotFound, "room not found")
		return
	}
	if err := h.Rooms.AcceptPolicy(r.Context(), userID, roomID); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"message":         "policy accepted",
		"room_id":         roomID,
		"policy_accepted": true,
	})
}

// ListChat returns chat history: ?mode=all (default, chronological) or
// ?mode=top (pinned, then super chats, then newest). ?limit= caps the
// page (default 50, max 200).
// ListChat is public: live comments are readable without signing in
// (posting still requires auth + the policy/blocked/keyword gates).
func (h *Handler) ListChat(w http.ResponseWriter, r *http.Request) {
	roomID, err := uuid.Parse(chi.URLParam(r, "roomID"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid room id")
		return
	}
	h.listChat(w, r, roomID)
}

func (h *Handler) listChat(w http.ResponseWriter, r *http.Request, roomID uuid.UUID) {

	mode := r.URL.Query().Get("mode")
	if mode == "" {
		mode = "all"
	}
	if mode != "all" && mode != "top" {
		httputil.Error(w, http.StatusBadRequest, "mode must be 'all' or 'top'")
		return
	}

	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			httputil.Error(w, http.StatusBadRequest, "invalid limit")
			return
		}
		limit = parsed
		if limit > 200 {
			limit = 200
		}
	}

	if _, err := h.Rooms.FindByID(r.Context(), roomID); err != nil {
		httputil.Error(w, http.StatusNotFound, "room not found")
		return
	}

	messages, err := h.Rooms.ListChatMessages(r.Context(), roomID, mode == "top", limit)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, messages)
}

// PinChat pins one chat message (room owner only), unpinning any previous
// pin, and broadcasts chat.pin. ?pinned=false unpins instead.
func (h *Handler) PinChat(w http.ResponseWriter, r *http.Request) {
	roomID, err := uuid.Parse(chi.URLParam(r, "roomID"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid room id")
		return
	}
	rawMsgID := chi.URLParam(r, "msgID")
	if rawMsgID == "" {
		rawMsgID = chi.URLParam(r, "commentID")
	}
	messageID, err := uuid.Parse(rawMsgID)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid message id")
		return
	}
	if status, msg, err := h.checkOwnership(r, roomID); err != nil {
		httputil.Error(w, status, msg)
		return
	}

	ctx := r.Context()
	if r.URL.Query().Get("pinned") == "false" {
		if err := h.Rooms.UnpinChatMessage(ctx, roomID, messageID); err != nil {
			if errors.Is(err, ErrNotFound) {
				httputil.Error(w, http.StatusNotFound, "message not found")
				return
			}
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
		h.Hub.Broadcast(ws.RoomChannel(roomID), "chat.pin", map[string]interface{}{
			"room_id":    roomID,
			"message_id": messageID,
			"is_pinned":  false,
		})
		httputil.Message(w, http.StatusOK, "message unpinned")
		return
	}

	message, err := h.Rooms.PinChatMessage(ctx, roomID, messageID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			httputil.Error(w, http.StatusNotFound, "message not found")
			return
		}
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	h.Hub.Broadcast(ws.RoomChannel(roomID), "chat.pin", map[string]interface{}{
		"room_id":    roomID,
		"message_id": messageID,
		"is_pinned":  true,
		"message":    message,
	})
	httputil.JSON(w, http.StatusOK, message)
}
