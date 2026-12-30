package liveroom

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/mediamtx"
	"naija-stream-auth/internal/playback"
	"naija-stream-auth/internal/security"
	"naija-stream-auth/internal/ws"
)

// MediaMTXStore is the slice of Repository the MediaMTX webhooks need.
// An interface so the auth logic is unit-testable without a database.
type MediaMTXStore interface {
	FindByID(ctx context.Context, id uuid.UUID) (*LiveRoom, error)
	StreamKeyHash(ctx context.Context, creatorID uuid.UUID) (*string, error)
	EventStatusForRoom(ctx context.Context, roomID uuid.UUID) (string, error)
	MarkLiveFromIngest(ctx context.Context, roomID uuid.UUID, playbackHLSURL string) (bool, error)
	MarkEndedFromIngest(ctx context.Context, roomID uuid.UUID) (bool, error)
	SetViewerCount(ctx context.Context, roomID uuid.UUID, count int) error
	ListLiveRoomIDs(ctx context.Context, limit int) ([]uuid.UUID, error)
	LinkRecording(ctx context.Context, roomID uuid.UUID, objectKey string, durationSec int) (bool, error)
}

// MediaMTXHandler serves the endpoints MediaMTX itself calls:
//
//	POST /webhooks/mediamtx/auth             (authHTTPAddress)
//	POST /webhooks/mediamtx/event            (runOnAvailable/Unavailable hooks)
//	POST /webhooks/mediamtx/recording-complete (upload script after R2)
//
// Every call must carry the shared secret (X-MediaMTX-Secret header, or
// ?secret= for the auth URL, which cannot set headers).
type MediaMTXHandler struct {
	Rooms  MediaMTXStore
	Config mediamtx.Config
	// Signer verifies signed HLS playback URLs on read, the same
	// HMAC scheme the playback endpoint mints with.
	Signer *playback.Signer
	Hub    *ws.Hub
}

func (h *MediaMTXHandler) secretOK(r *http.Request) bool {
	if h == nil || strings.TrimSpace(h.Config.AuthSecret) == "" {
		return false
	}
	provided := r.Header.Get("X-MediaMTX-Secret")
	if provided == "" {
		provided = r.URL.Query().Get("secret")
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(h.Config.AuthSecret)) == 1
}

// authRequest is MediaMTX's HTTP-auth payload.
type authRequest struct {
	User     string `json:"user"`
	Password string `json:"password"`
	Token    string `json:"token"`
	IP       string `json:"ip"`
	Action   string `json:"action"`   // publish|read|playback|api|metrics|pprof|ui
	Path     string `json:"path"`     // e.g. live/<room-uuid>
	Protocol string `json:"protocol"` // rtsp|rtmp|hls|webrtc|srt
	ID       string `json:"id"`
	Query    string `json:"query"` // raw query string from the client URL
}

func deny(w http.ResponseWriter, status int, message string) {
	httputil.Error(w, status, message)
}

func allow(w http.ResponseWriter) {
	httputil.Message(w, http.StatusOK, "ok")
}

// credentials pulls the effective user/password out of an auth payload.
// Clients present them in different places: RTMP puts user/pass in the
// stream-key query, WHIP uses HTTP Basic (user/password fields) or a
// bearer token ("<creator>:<key>" or just the key), HLS read carries
// the signed-playback query instead.
func (a authRequest) credentials() (user, password string) {
	user, password = a.User, a.Password
	if query, err := url.ParseQuery(a.Query); err == nil {
		if user == "" {
			user = query.Get("user")
		}
		if password == "" {
			password = query.Get("pass")
		}
		if password == "" {
			password = query.Get("password")
		}
	}
	token := a.Token
	if token == "" {
		if query, err := url.ParseQuery(a.Query); err == nil {
			token = query.Get("token")
		}
	}
	if token != "" && password == "" {
		if tokenUser, tokenPass, ok := strings.Cut(token, ":"); ok {
			if user == "" {
				user = tokenUser
			}
			password = tokenPass
		} else {
			password = token
		}
	}
	return user, password
}

// Auth is MediaMTX's external HTTP authentication endpoint. A 20x
// response allows the action; anything else denies it. Publish also
// marks the room (and tied event) live — the encoder connecting is
// what makes a room live, not a button press.
func (h *MediaMTXHandler) Auth(w http.ResponseWriter, r *http.Request) {
	if h == nil || !h.Config.Configured() {
		deny(w, http.StatusServiceUnavailable, "mediamtx is not configured")
		return
	}
	if !h.secretOK(r) {
		deny(w, http.StatusUnauthorized, "invalid mediamtx secret")
		return
	}
	var req authRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		deny(w, http.StatusBadRequest, "invalid auth payload")
		return
	}

	switch req.Action {
	case "api", "metrics", "pprof", "ui":
		// Control API / metrics: only the backend itself, with the
		// shared secret as password or token.
		user, password := req.credentials()
		if (user == mediamtx.APIUser || user == "") &&
			subtle.ConstantTimeCompare([]byte(password), []byte(h.Config.AuthSecret)) == 1 {
			allow(w)
			return
		}
		deny(w, http.StatusUnauthorized, "api access denied")
		return
	case "playback":
		// The MediaMTX playback server is disabled; replays are
		// served from R2 through the normal playback endpoint.
		deny(w, http.StatusForbidden, "playback is not served by mediamtx")
		return
	case "publish":
		h.authPublish(w, r, req)
		return
	case "read":
		h.authRead(w, r, req)
		return
	default:
		deny(w, http.StatusForbidden, "unknown action")
		return
	}
}

func (h *MediaMTXHandler) roomForPath(w http.ResponseWriter, r *http.Request, rawPath string) (*LiveRoom, bool) {
	roomID, ok := mediamtx.ParsePath(rawPath)
	if !ok {
		deny(w, http.StatusForbidden, "unknown stream path")
		return nil, false
	}
	room, err := h.Rooms.FindByID(r.Context(), roomID)
	if err != nil {
		deny(w, http.StatusForbidden, "room not found")
		return nil, false
	}
	return room, true
}

// streamKeyMatches checks a presented raw stream key against the
// creator's stored hash, in constant time.
func (h *MediaMTXHandler) streamKeyMatches(ctx context.Context, creatorID uuid.UUID, presented string) bool {
	if presented == "" {
		return false
	}
	hash, err := h.Rooms.StreamKeyHash(ctx, creatorID)
	if err != nil || hash == nil || *hash == "" {
		return false
	}
	return subtle.ConstantTimeCompare(
		[]byte(security.HashToken(presented)), []byte(*hash)) == 1
}

func (h *MediaMTXHandler) authPublish(w http.ResponseWriter, r *http.Request, req authRequest) {
	room, ok := h.roomForPath(w, r, req.Path)
	if !ok {
		return
	}
	if room.Status != StatusOffline && room.Status != StatusLive {
		deny(w, http.StatusForbidden, "room is not accepting publishers")
		return
	}
	user, password := req.credentials()
	// The user, when presented, must be the room's creator; the
	// password must be that creator's current stream key. Rotating
	// the key therefore cuts off a leaked OBS setup immediately.
	if user != "" && user != room.CreatorID.String() {
		deny(w, http.StatusUnauthorized, "invalid stream credentials")
		return
	}
	if !h.streamKeyMatches(r.Context(), room.CreatorID, password) {
		deny(w, http.StatusUnauthorized, "invalid stream key")
		return
	}
	// A room tied to a finished event cannot go live again.
	if room.EventID != nil {
		eventStatus, err := h.Rooms.EventStatusForRoom(r.Context(), room.ID)
		if err != nil {
			deny(w, http.StatusInternalServerError, "something went wrong")
			return
		}
		switch eventStatus {
		case "ended", "replay_available", "archived", "terminated":
			deny(w, http.StatusForbidden, "this event has already finished")
			return
		}
	}

	transitioned, err := h.Rooms.MarkLiveFromIngest(r.Context(), room.ID, h.Config.HLSURL(room.ID))
	if err != nil {
		deny(w, http.StatusInternalServerError, "something went wrong")
		return
	}
	if transitioned {
		h.broadcastStarted(room)
	}
	allow(w)
}

func (h *MediaMTXHandler) authRead(w http.ResponseWriter, r *http.Request, req authRequest) {
	room, ok := h.roomForPath(w, r, req.Path)
	if !ok {
		return
	}
	if room.Status != StatusLive {
		deny(w, http.StatusForbidden, "room is not live")
		return
	}
	// The creator may always preview their own stream with the
	// stream key (WHEP/HLS preview in studio tools).
	if user, password := req.credentials(); password != "" &&
		(user == "" || user == room.CreatorID.String()) &&
		h.streamKeyMatches(r.Context(), room.CreatorID, password) {
		allow(w)
		return
	}
	// Viewers present the signed playback URL the playback endpoint
	// minted after its entitlement check: ?exp=&sub=&sig= on the
	// playlist. MediaMTX calls auth once per HLS session, so the
	// signature is checked here and segments ride the session.
	query, _ := url.ParseQuery(req.Query)
	if h.Signer == nil || h.Signer.Secret == "" {
		// No signing secret configured: playback URLs go out raw
		// (signed=false), so only plain public rooms may be read
		// unsigned. Event/follower/subscriber rooms stay closed
		// until PLAYBACK_SIGNING_SECRET is set.
		if room.Audience == AudiencePublic && room.EventID == nil {
			allow(w)
			return
		}
		deny(w, http.StatusForbidden, "signed playback is not configured")
		return
	}
	if query.Get("sig") == "" || query.Get("exp") == "" {
		deny(w, http.StatusUnauthorized, "signed playback URL required")
		return
	}
	// Rebuild the exact URL that was signed: stored playback URL
	// (or the canonical HLS URL) plus the presented query, minus
	// MediaMTX's own cookieCheck/session params.
	base := h.Config.HLSURL(room.ID)
	if room.PlaybackHLSURL != nil && *room.PlaybackHLSURL != "" {
		base = *room.PlaybackHLSURL
	}
	signedQuery := url.Values{}
	for key, values := range query {
		if key == "cookieCheck" || key == "session" {
			continue
		}
		for _, value := range values {
			signedQuery.Add(key, value)
		}
	}
	// The playback endpoint adds cookieCheck=1 before signing, so
	// the canonical signed form includes it.
	signedQuery.Set("cookieCheck", "1")
	if err := h.Signer.VerifyURL(base+"?"+signedQuery.Encode(), ""); err != nil {
		deny(w, http.StatusUnauthorized, "invalid or expired playback signature")
		return
	}
	allow(w)
}

func (h *MediaMTXHandler) broadcastStarted(room *LiveRoom) {
	payload := map[string]interface{}{
		"room_id": room.ID, "status": StatusLive, "provider": "mediamtx",
	}
	if room.EventID != nil {
		payload["event_id"] = *room.EventID
	}
	h.Hub.Broadcast(ws.RoomChannel(room.ID), "stream.started", payload)
	h.Hub.Broadcast(ws.StudioChannel(room.CreatorID), "stream.started", payload)
}

func (h *MediaMTXHandler) broadcastEnded(room *LiveRoom) {
	payload := map[string]interface{}{
		"room_id": room.ID, "status": StatusEnded, "provider": "mediamtx",
	}
	if room.EventID != nil {
		payload["event_id"] = *room.EventID
	}
	h.Hub.Broadcast(ws.RoomChannel(room.ID), "stream.ended", payload)
	h.Hub.Broadcast(ws.StudioChannel(room.CreatorID), "stream.ended", payload)
}

type eventRequest struct {
	Event string `json:"event"` // available|unavailable|online|offline
	Path  string `json:"path"`
}

// Event receives the runOnAvailable / runOnUnavailable hooks. The
// unavailable hook is what marks a room ended when OBS disconnects
// without the creator pressing End.
func (h *MediaMTXHandler) Event(w http.ResponseWriter, r *http.Request) {
	if h == nil || !h.Config.Configured() {
		deny(w, http.StatusServiceUnavailable, "mediamtx is not configured")
		return
	}
	if !h.secretOK(r) {
		deny(w, http.StatusUnauthorized, "invalid mediamtx secret")
		return
	}
	var req eventRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		deny(w, http.StatusBadRequest, "invalid event payload")
		return
	}
	room, ok := h.roomForPath(w, r, req.Path)
	if !ok {
		return
	}
	switch req.Event {
	case "available", "online":
		// Publish auth normally marks live first; this covers a
		// reconnect race. Only offline rooms transition — an ended
		// room is never resurrected by a hook.
		if room.Status == StatusOffline {
			transitioned, err := h.Rooms.MarkLiveFromIngest(r.Context(), room.ID, h.Config.HLSURL(room.ID))
			if err != nil {
				deny(w, http.StatusInternalServerError, "something went wrong")
				return
			}
			if transitioned {
				h.broadcastStarted(room)
			}
		}
	case "unavailable", "offline":
		transitioned, err := h.Rooms.MarkEndedFromIngest(r.Context(), room.ID)
		if err != nil {
			deny(w, http.StatusInternalServerError, "something went wrong")
			return
		}
		if transitioned {
			h.broadcastEnded(room)
		}
	default:
		deny(w, http.StatusBadRequest, "unknown event")
		return
	}
	allow(w)
}

type recordingRequest struct {
	Path        string `json:"path"`         // live/<room-uuid>
	ObjectKey   string `json:"object_key"`   // recordings/live/<room>/<segment>.mp4
	SegmentPath string `json:"segment_path"` // local path on the MediaMTX host
	DurationSec int    `json:"duration_sec"`
}

// RecordingComplete is called by the upload script after a recording
// segment lands in R2. It links the file as the room's replay.
func (h *MediaMTXHandler) RecordingComplete(w http.ResponseWriter, r *http.Request) {
	if h == nil || !h.Config.Configured() {
		deny(w, http.StatusServiceUnavailable, "mediamtx is not configured")
		return
	}
	if !h.secretOK(r) {
		deny(w, http.StatusUnauthorized, "invalid mediamtx secret")
		return
	}
	var req recordingRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		deny(w, http.StatusBadRequest, "invalid recording payload")
		return
	}
	room, ok := h.roomForPath(w, r, req.Path)
	if !ok {
		return
	}
	objectKey := strings.Trim(strings.TrimSpace(req.ObjectKey), "/")
	// The object must live under this room's own recording prefix —
	// a compromised script cannot link arbitrary bucket objects.
	if objectKey == "" || !strings.HasPrefix(objectKey, h.Config.RecordingObjectPrefix(room.ID)) ||
		strings.Contains(objectKey, "..") {
		deny(w, http.StatusBadRequest, "object_key is outside the room recording prefix")
		return
	}
	switch strings.ToLower(path.Ext(objectKey)) {
	case ".mp4", ".m4v", ".ts", ".m3u8":
	default:
		deny(w, http.StatusBadRequest, "unsupported recording file type")
		return
	}
	// Link by object key: the R2 bucket is private and the playback
	// endpoint presigns a GET after its entitlement check.
	linked, err := h.Rooms.LinkRecording(r.Context(), room.ID, objectKey, req.DurationSec)
	if errors.Is(err, ErrNotFound) {
		deny(w, http.StatusNotFound, "room not found")
		return
	}
	if err != nil {
		deny(w, http.StatusInternalServerError, "something went wrong")
		return
	}
	resp := map[string]interface{}{"linked": linked, "object_key": objectKey}
	if replayURL := h.Config.ReplayURL(objectKey); replayURL != "" {
		resp["replay_url"] = replayURL
	}
	httputil.JSON(w, http.StatusOK, resp)
}

// SyncViewerCountsOnce pulls reader counts for every live room from
// the control API in ONE paths/list call, stores them, and broadcasts
// viewer.count. Rooms with no publisher on MediaMTX (seeded rooms,
// encoder not started yet) are absent from the list and left alone —
// the unavailable hook owns ending rooms, and polling paths/get per
// room made MediaMTX log "ERR [API] path not found" every interval.
// A sync failure is returned for logging only; it never touches room
// status and cannot break go-live.
func (h *MediaMTXHandler) SyncViewerCountsOnce(ctx context.Context) error {
	if h == nil || !h.Config.APIConfigured() {
		return nil
	}
	roomIDs, err := h.Rooms.ListLiveRoomIDs(ctx, 200)
	if err != nil {
		return fmt.Errorf("list live rooms: %w", err)
	}
	if len(roomIDs) == 0 {
		return nil
	}
	states, err := h.Config.ViewerCounts(ctx, roomIDs)
	if err != nil {
		return err
	}
	var firstErr error
	for _, roomID := range roomIDs {
		state, ok := states[roomID]
		if !ok || !state.Ready {
			continue
		}
		if err := h.Rooms.SetViewerCount(ctx, roomID, state.Count); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		h.Hub.Broadcast(ws.RoomChannel(roomID), "viewer.count", map[string]interface{}{
			"room_id": roomID, "viewer_count": state.Count, "source": "mediamtx",
		})
	}
	return firstErr
}

// RunViewerSync loops SyncViewerCountsOnce until ctx is done. Started
// from main when the control API is configured. It is fully isolated
// from request handling: failures (or even a panic) only log, with
// identical consecutive errors logged once so a MediaMTX outage does
// not flood the backend log every interval.
func (h *MediaMTXHandler) RunViewerSync(ctx context.Context) {
	interval := time.Duration(h.Config.ViewerSyncIntervalSeconds) * time.Second
	if interval <= 0 || !h.Config.APIConfigured() {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	lastErr := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			err := func() (err error) {
				defer func() {
					if rec := recover(); rec != nil {
						err = fmt.Errorf("panic: %v", rec)
					}
				}()
				return h.SyncViewerCountsOnce(ctx)
			}()
			switch {
			case err == nil && lastErr != "":
				log.Printf("mediamtx: viewer count sync recovered")
				lastErr = ""
			case err != nil && err.Error() != lastErr:
				log.Printf("mediamtx: viewer count sync: %v (go-live unaffected; will log again only if the error changes)", err)
				lastErr = err.Error()
			}
		}
	}
}
