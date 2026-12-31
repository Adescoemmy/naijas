package stream

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/event"
	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/liveroom"
	"naija-stream-auth/internal/mediamtx"
	"naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/playback"
	"naija-stream-auth/internal/security"
	"naija-stream-auth/internal/storage"
	"naija-stream-auth/internal/streamlock"
	"naija-stream-auth/internal/subscription"
	"naija-stream-auth/internal/ws"
)

// LockTTL matches the spec's 45-second concurrent-stream lock.
const LockTTL = 45 * time.Second

type Handler struct {
	Events        *event.Repository
	Rooms         *liveroom.Repository
	Subscriptions *subscription.Repository
	Locks         *streamlock.Hub
	// Signer turns stored HLS URLs into expiring signed ones. Nil-safe:
	// without it, URLs go out raw with signed=false in the response.
	Signer *playback.Signer
	// Hub broadcasts stream.likes to the room channel. Optional —
	// Broadcast is nil-safe. (Not to confuse with Locks above.)
	Hub *ws.Hub
	// MediaMTX identifies self-hosted HLS URLs so playback can add
	// cookieCheck=1 before signing and flag credentialed playback.
	MediaMTX mediamtx.Config
	// Storage presigns replay files in the private R2 bucket
	// (recording object keys). Optional: without it, object-key
	// replays answer 501 STORAGE_NOT_CONFIGURED.
	Storage     *storage.Client
	PlaybackTTL time.Duration
}

type playbackResponse struct {
	PlaybackURL      string     `json:"playback_url"`
	SessionID        string     `json:"session_id"`
	ExpiresInSeconds int        `json:"expires_in_seconds"`   // stream-lock TTL; heartbeat inside this
	Signed           bool       `json:"signed"`               // false = raw URL, no signing configured
	ExpiresAt        *time.Time `json:"expires_at,omitempty"` // when the signed URL itself expires
	IsReplay         bool       `json:"is_replay"`
	// Provider is mediamtx for self-hosted HLS (player must send
	// credentials so the MediaMTX HLS session cookie sticks),
	// otherwise direct.
	Provider            string `json:"provider"`
	RequiresCredentials bool   `json:"requires_credentials"`
	RoomID              string `json:"room_id,omitempty"`
}

// Playback is the entitlement gate the whole PPV model depends on:
// it only hands back a stream URL if the caller owns a pass for this
// event or the event is free (no ticket tiers) — otherwise 403 NO_PASS.
// Then it takes the per-pass concurrent-stream lock so the same pass
// can't be used to watch from two devices at once.
//
// The URL handed back is signed (Cloudflare Stream JWT or HMAC exp/sig,
// see internal/playback) when signing is configured; signed=false in the
// response means it went out raw. Ended events with a replay still inside
// its window serve the recording under the same entitlement + lock.
func (h *Handler) Playback(w http.ResponseWriter, r *http.Request) {
	eventID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid event id")
		return
	}

	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	ctx := r.Context()

	// The id is normally an event id. Creator live rooms without an
	// event are watched by room id (the live-room screens do this),
	// so fall back to a room lookup before giving up.
	e, err := h.Events.FindByID(ctx, eventID)
	lockTargetID := eventID
	roomID := ""
	var rawURL string
	var isReplay bool
	if err != nil {
		room, roomErr := h.Rooms.FindByID(ctx, eventID)
		if roomErr != nil {
			httputil.Error(w, http.StatusNotFound, "event not found")
			return
		}
		if room.EventID != nil {
			// Event room addressed by room id: same entitlement
			// and replay rules as addressing it by event id.
			e, err = h.Events.FindByID(ctx, *room.EventID)
			if err != nil {
				httputil.Error(w, http.StatusNotFound, "event not found")
				return
			}
			lockTargetID = e.ID
			roomID = room.ID.String()
		} else {
			entitled, entErr := h.checkRoomEntitlement(ctx, userID, room)
			if entErr != nil {
				httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
				return
			}
			if !entitled {
				httputil.ErrorCode(w, http.StatusForbidden, "NO_PASS", "you need to follow or subscribe to watch this live room")
				return
			}
			if room.Status != liveroom.StatusLive {
				httputil.Error(w, http.StatusConflict, "this live room is not currently live")
				return
			}
			if room.PlaybackHLSURL == nil || *room.PlaybackHLSURL == "" {
				httputil.Error(w, http.StatusConflict, "stream is not ready yet")
				return
			}
			rawURL = *room.PlaybackHLSURL
			roomID = room.ID.String()
		}
	}
	if e != nil && rawURL == "" {
		entitled, err := h.checkEntitlement(ctx, userID, e.ID)
		if err != nil {
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
		if !entitled {
			httputil.ErrorCode(w, http.StatusForbidden, "NO_PASS", "you need a pass (or an active subscription) to watch this event")
			return
		}
		var status int
		var msg string
		rawURL, isReplay, status, msg = h.resolvePlaybackURL(ctx, e)
		if rawURL == "" {
			httputil.Error(w, status, msg)
			return
		}
	}

	// Replay recordings live in the private R2 bucket under an
	// object key (recordings/live/<room>/<segment>.mp4): presign a
	// GET instead of HMAC-signing. Live HLS and external URLs keep
	// the signer path below.
	var signed playback.Result
	provider := "direct"
	if isReplay && !isHTTPURL(rawURL) {
		if h.Storage == nil || !h.Storage.Configured() {
			httputil.ErrorCode(w, http.StatusNotImplemented, "STORAGE_NOT_CONFIGURED",
				"replay playback is not configured yet — storage credentials are missing")
			return
		}
		ttl := h.PlaybackTTL
		if ttl <= 0 {
			ttl = 2 * time.Hour
		}
		presigned, err := h.Storage.PresignGet(rawURL, ttl)
		if err != nil {
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
		signed = playback.Result{URL: presigned, Signed: true, ExpiresAt: time.Now().UTC().Add(ttl)}
		provider = "r2"
	} else {
		var err error
		signed, err = h.Signer.SignURL(h.playbackURLToSign(rawURL), userID.String())
		if err != nil {
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
		if h.MediaMTX.IsHLSURL(rawURL) {
			provider = "mediamtx"
		}
	}

	sessionID, err := security.RandomToken(16)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	lockKey := passLockKey(userID, lockTargetID)
	if !h.Locks.Acquire(lockKey, sessionID) {
		httputil.ErrorCode(w, http.StatusConflict, "STREAM_LOCKED", "this pass is already being used to watch on another device")
		return
	}

	resp := playbackResponse{
		PlaybackURL:         signed.URL,
		SessionID:           sessionID,
		ExpiresInSeconds:    int(LockTTL.Seconds()),
		Signed:              signed.Signed,
		IsReplay:            isReplay,
		Provider:            provider,
		RequiresCredentials: provider == "mediamtx",
		RoomID:              roomID,
	}
	if signed.Signed {
		resp.ExpiresAt = &signed.ExpiresAt
	}
	httputil.JSON(w, http.StatusOK, resp)
}

func isHTTPURL(raw string) bool {
	return strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://")
}

// playbackURLToSign adds cookieCheck=1 to MediaMTX HLS URLs before
// signing. MediaMTX otherwise answers the first playlist request with
// a cookieCheck redirect that can drop the signature query; with the
// parameter already present (and covered by the signature, which the
// auth webhook reconstructs) the session starts directly.
func (h *Handler) playbackURLToSign(rawURL string) string {
	if !h.MediaMTX.IsHLSURL(rawURL) {
		return rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	query := u.Query()
	query.Set("cookieCheck", "1")
	u.RawQuery = query.Encode()
	return u.String()
}

// checkRoomEntitlement gates spontaneous (non-event) live rooms by
// audience: public = any signed-in viewer, followers = followers,
// subscribers = active subscription. The creator always passes.
func (h *Handler) checkRoomEntitlement(ctx context.Context, userID uuid.UUID, room *liveroom.LiveRoom) (bool, error) {
	if room.CreatorID == userID {
		return true, nil
	}
	switch room.Audience {
	case liveroom.AudienceFollowers:
		return h.Rooms.IsFollowing(ctx, userID, room.CreatorID)
	case liveroom.AudienceSubscribers:
		if _, err := h.Subscriptions.FindActiveForUser(ctx, userID); err == nil {
			return true, nil
		} else if errors.Is(err, subscription.ErrNotFound) {
			return false, nil
		} else {
			return false, err
		}
	default: // public
		return true, nil
	}
}

// resolvePlaybackURL picks the stored URL to sign: the live room's HLS
// while the event is live, or the recording once it has ended and the
// replay window is still open. Returns an HTTP status/message to send
// when there's nothing playable.
func (h *Handler) resolvePlaybackURL(ctx context.Context, e *event.Event) (rawURL string, isReplay bool, status int, msg string) {
	if e.Status == event.StatusReplayAvailable || e.Status == event.StatusEnded {
		if e.ReplayExpiresAt != nil && time.Now().After(*e.ReplayExpiresAt) {
			return "", true, http.StatusGone, "the replay window for this event has closed"
		}
		src, err := h.Rooms.FindReplayByEventID(ctx, e.ID)
		if err != nil {
			return "", true, http.StatusConflict, "replay is not available for this event"
		}
		// Prefer the recorded asset; fall back to the room's playback URL.
		if src.RecordingHLSURL != nil && *src.RecordingHLSURL != "" {
			return *src.RecordingHLSURL, true, 0, ""
		}
		if src.PlaybackHLSURL != nil && *src.PlaybackHLSURL != "" {
			return *src.PlaybackHLSURL, true, 0, ""
		}
		return "", true, http.StatusConflict, "replay is not ready yet"
	}

	room, err := h.Rooms.FindLiveByEventID(ctx, e.ID)
	if err != nil {
		return "", false, http.StatusConflict, "this event is not currently live"
	}
	if room.PlaybackHLSURL == nil || *room.PlaybackHLSURL == "" {
		return "", false, http.StatusConflict, "stream is not ready yet"
	}
	return *room.PlaybackHLSURL, false, 0, ""
}

type heartbeatRequest struct {
	SessionID string `json:"session_id"`
}

// Heartbeat renews the concurrent-stream lock. The frontend should call
// this roughly every 20-30 seconds while actively playing — well inside
// the 45s TTL — so a brief network hiccup doesn't lose the lock to another device.
func (h *Handler) Heartbeat(w http.ResponseWriter, r *http.Request) {
	eventID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid event id")
		return
	}

	var req heartbeatRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}

	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	lockKey := passLockKey(userID, eventID)
	if !h.Locks.Heartbeat(lockKey, req.SessionID) {
		httputil.ErrorCode(w, http.StatusConflict, "STREAM_LOCKED", "your stream session is no longer active — request playback again")
		return
	}

	httputil.Message(w, http.StatusOK, "ok")
}

type likeResponse struct {
	LikeCount int64      `json:"like_count"`
	Liked     bool       `json:"liked"`
	RoomID    uuid.UUID  `json:"room_id"`
	EventID   *uuid.UUID `json:"event_id"`
}

// Like/Unlike back POST|DELETE /streams/{id}/like, where id is the
// event id or the room id. Idempotent per viewer (live_room_likes):
// liking twice counts once, unliking removes it. Works while live
// and on the ended room afterwards (replay likes), preferring the
// live room when the event has one.
func (h *Handler) Like(w http.ResponseWriter, r *http.Request) {
	h.setLike(w, r, true)
}

func (h *Handler) Unlike(w http.ResponseWriter, r *http.Request) {
	h.setLike(w, r, false)
}

func (h *Handler) setLike(w http.ResponseWriter, r *http.Request, like bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid event id")
		return
	}
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	ctx := r.Context()

	// Room id first, then event id (live room preferred, else the
	// most recent room so replay likes land somewhere real).
	room, err := h.Rooms.FindByID(ctx, id)
	if err != nil {
		room, err = h.Rooms.FindLiveByEventID(ctx, id)
		if err != nil {
			if src, srcErr := h.Rooms.FindReplayByEventID(ctx, id); srcErr == nil {
				room, err = h.Rooms.FindByID(ctx, src.RoomID)
			}
		}
	}
	if err != nil || room == nil {
		httputil.Error(w, http.StatusNotFound, "live room not found for this event")
		return
	}

	count, err := h.Rooms.SetLike(ctx, userID, room.ID, like)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	h.Hub.Broadcast(ws.RoomChannel(room.ID), "stream.likes", map[string]interface{}{
		"room_id":    room.ID,
		"event_id":   room.EventID,
		"like_count": count,
	})
	httputil.JSON(w, http.StatusOK, likeResponse{
		LikeCount: count, Liked: like, RoomID: room.ID, EventID: room.EventID,
	})
}

// checkEntitlement is true if the user holds an event pass, has an active
// Naija Stream Plus subscription, or the event is free (no ticket tiers at all).
func (h *Handler) checkEntitlement(ctx context.Context, userID, eventID uuid.UUID) (bool, error) {
	hasPass, err := h.Events.HasPass(ctx, userID, eventID)
	if err != nil {
		return false, err
	}
	if hasPass {
		return true, nil
	}

	if _, err := h.Subscriptions.FindActiveForUser(ctx, userID); err == nil {
		return true, nil // has an active subscription — plans currently don't differentiate per-event access
	} else if !errors.Is(err, subscription.ErrNotFound) {
		return false, err
	}

	tiers, err := h.Events.ListTiersForEvent(ctx, eventID)
	if err != nil {
		return false, err
	}
	return len(tiers) == 0, nil // no tiers defined at all => treated as free
}

func passLockKey(userID, eventID uuid.UUID) string {
	return fmt.Sprintf("%s:%s", userID, eventID)
}
