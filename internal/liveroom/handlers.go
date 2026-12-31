package liveroom

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/cloudflare"
	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/mediamtx"
	"naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/security"
	"naija-stream-auth/internal/ws"
)

// StreamKeyStore mints/rotates a creator's stream key hash. Satisfied
// by creator.Repository; an interface keeps liveroom decoupled.
type StreamKeyStore interface {
	SetStreamKeyHash(ctx context.Context, userID uuid.UUID, hash string) error
}

type Handler struct {
	Rooms *Repository
	// MediaMTX is the self-hosted ingest (RTMP/WHIP -> HLS). When
	// configured it is the provider setup returns; the room goes
	// live when the encoder actually connects (auth webhook).
	MediaMTX mediamtx.Config
	// StreamKeys rotates the creator stream key at setup so the OBS
	// key handed out is always fresh and shown exactly once.
	StreamKeys StreamKeyStore
	// Cloudflare is optional and disabled unless explicitly enabled
	// (CLOUDFLARE_STREAM_ENABLED=true) and MediaMTX is not configured.
	Cloudflare *cloudflare.Client
	// PlaybackSigningConfigured tells setup whether signed HLS
	// playback will be enforced on read (PLAYBACK_SIGNING_SECRET set).
	PlaybackSigningConfigured bool
	// Hub broadcasts chat/stream events to the room channel. Optional:
	// ws.Hub.Broadcast is nil-safe, so leaving this unset just disables
	// realtime instead of crashing.
	Hub *ws.Hub
}

type createRoomRequest struct {
	Title    string `json:"title"`
	Category string `json:"category"`
	Audience string `json:"audience"` // public, followers or subscribers
	EventID  string `json:"event_id"` // optional
	// Go Live Setup interaction rules + Mobile Go Live cover.
	// Omitted = allowed (schema defaults).
	AllowGifts    *bool  `json:"allow_gifts"`
	AllowComments *bool  `json:"allow_comments"`
	AllowShares   *bool  `json:"allow_shares"`
	CoverURL      string `json:"cover_url"`
}

// validRoomCover accepts the creator's own uploaded poster (object
// key or its display URL) or an https image URL. Anything else —
// javascript:, data:, relative paths — is rejected so the cover can
// never become an injection vector on viewer cards.
func validRoomCover(creatorID uuid.UUID, cover string) bool {
	cover = strings.TrimSpace(cover)
	if cover == "" {
		return true
	}
	if len(cover) > 2048 {
		return false
	}
	if strings.HasPrefix(cover, "uploads/"+creatorID.String()+"/") {
		return true
	}
	return strings.HasPrefix(cover, "https://")
}

func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	var req createRoomRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Title == "" || req.Category == "" {
		httputil.Error(w, http.StatusBadRequest, "title and category are required")
		return
	}
	if req.Audience == "" {
		req.Audience = AudiencePublic
	}
	switch req.Audience {
	case AudiencePublic, AudienceFollowers, AudienceSubscribers:
	default:
		httputil.Error(w, http.StatusBadRequest, "audience must be public, followers or subscribers")
		return
	}

	var eventID *uuid.UUID
	if req.EventID != "" {
		parsed, err := uuid.Parse(req.EventID)
		if err != nil {
			httputil.Error(w, http.StatusBadRequest, "invalid event_id")
			return
		}
		eventID = &parsed
	}

	creatorID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	if eventID != nil {
		if msg, err := h.Rooms.ValidateEventForCreator(r.Context(), creatorID, *eventID); err != nil {
			log.Printf("liveroom: create room: validate event creator=%s event=%s: %v", creatorID, *eventID, err)
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		} else if msg != "" {
			httputil.Error(w, http.StatusBadRequest, msg)
			return
		}
	}

	if !validRoomCover(creatorID, req.CoverURL) {
		httputil.Error(w, http.StatusBadRequest, "cover_url must be your uploaded poster or an https image URL")
		return
	}
	room, err := h.Rooms.CreateWithOptions(r.Context(), creatorID, eventID, req.Title, req.Category, req.Audience, RoomOptions{
		AllowGifts: req.AllowGifts, AllowComments: req.AllowComments,
		AllowShares: req.AllowShares, CoverURL: strings.TrimSpace(req.CoverURL),
	})
	if err != nil {
		log.Printf("liveroom: create room (go-live setup) creator=%s title=%q audience=%s: %v", creatorID, req.Title, req.Audience, err)
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	resp := createRoomResponse{LiveRoom: room, Provider: "none"}
	if h.MediaMTX.Configured() {
		resp.Provider = "mediamtx"
		resp.MediaMTXConfigured = true
		resp.StreamingConfigured = true
		resp.MediaMTXPath = mediamtx.Path(room.ID)
		resp.IngestURL = h.MediaMTX.OBSServer()
		resp.OBSServerURL = h.MediaMTX.OBSServer()
		resp.PlaybackHLSURL = h.MediaMTX.HLSURL(room.ID)
		resp.HLSURL = resp.PlaybackHLSURL
		resp.WHIPURL = h.MediaMTX.WHIPURL(room.ID)
		resp.RecordingEnabled = h.MediaMTX.RecordingEnabled
		resp.RecordingObjectPrefix = h.MediaMTX.RecordingObjectPrefix(room.ID)
		resp.PlaybackSigningConfigured = h.PlaybackSigningConfigured
		// Persist the HLS URL now; status stays 'offline' until the
		// encoder connects and the auth webhook marks it live.
		if err := h.Rooms.SetPlaybackURL(r.Context(), room.ID, resp.PlaybackHLSURL); err != nil {
			log.Printf("liveroom: create room: store playback URL room=%s: %v", room.ID, err)
		}
		room.PlaybackHLSURL = &resp.PlaybackHLSURL
		// Mint a fresh creator stream key for this broadcast. Only
		// its hash is stored; the raw key is returned once, inside
		// the OBS stream-key string and the WHIP credentials.
		rawKey, keyErr := security.RandomToken(32)
		if keyErr == nil && h.StreamKeys != nil {
			keyErr = h.StreamKeys.SetStreamKeyHash(r.Context(), creatorID, security.HashToken(rawKey))
		}
		if keyErr != nil || h.StreamKeys == nil {
			log.Printf("liveroom: create room: mint stream key room=%s creator=%s streamKeysConfigured=%v: %v", room.ID, creatorID, h.StreamKeys != nil, keyErr)
			resp.MediaMTXError = "could not generate a stream key; rotate your stream key and try again"
		} else {
			resp.StreamKey = h.MediaMTX.OBSStreamKey(room.ID, creatorID, rawKey)
			resp.OBSStreamKey = resp.StreamKey
			resp.PublishKey = rawKey
			resp.WHIPUser = creatorID.String()
			resp.WHIPPassword = rawKey
			resp.WHIPToken = creatorID.String() + ":" + rawKey
		}
	} else if h.Cloudflare.Configured() {
		resp.Provider = "cloudflare"
		resp.StreamingConfigured = true
		resp.CloudflareConfigured = true
		input, cfErr := h.Cloudflare.CreateLiveInput(r.Context(), req.Title)
		if cfErr != nil {
			log.Printf("liveroom: create room: cloudflare live input room=%s: %v", room.ID, cfErr)
			// The room exists either way — surface the provider problem
			// instead of failing setup and orphaning the room silently.
			resp.CloudflareError = "could not create the streaming input; you can still go live with your own playback URL"
		} else {
			resp.IngestURL = input.RTMPSURL
			resp.StreamKey = input.StreamKey
			resp.PlaybackHLSURL = input.PlaybackHLS
			resp.CloudflareLiveInputUID = input.UID
			// Persist playback URL now so the playback endpoint can serve
			// it (signed) once the room is live; status stays 'offline'
			// until GoLive.
			if input.PlaybackHLS != "" {
				if err := h.Rooms.SetPlaybackURL(r.Context(), room.ID, input.PlaybackHLS); err != nil {
					log.Printf("liveroom: create room: store cloudflare playback URL room=%s: %v", room.ID, err)
				}
				room.PlaybackHLSURL = &input.PlaybackHLS
			}
		}
	}

	httputil.JSON(w, http.StatusCreated, resp)
}

// createRoomResponse is the room plus the ingest details the creator's
// encoder needs. For MediaMTX: OBS Server = ingest_url/obs_server_url,
// OBS Stream Key = stream_key/obs_stream_key (contains the raw publish
// key — treat it like a password, it is shown once), browser publishing
// uses whip_url with whip_user/whip_password (or whip_token as bearer).
// The room stays 'offline' until the encoder connects.
type createRoomResponse struct {
	*LiveRoom
	Provider            string `json:"provider"` // mediamtx | cloudflare | none
	StreamingConfigured bool   `json:"streaming_configured"`
	IngestURL           string `json:"ingest_url,omitempty"`
	StreamKey           string `json:"stream_key,omitempty"`
	PlaybackHLSURL      string `json:"playback_hls_url,omitempty"`

	MediaMTXConfigured        bool   `json:"mediamtx_configured"`
	MediaMTXPath              string `json:"mediamtx_path,omitempty"`
	OBSServerURL              string `json:"obs_server_url,omitempty"`
	OBSStreamKey              string `json:"obs_stream_key,omitempty"`
	PublishKey                string `json:"publish_key,omitempty"`
	WHIPURL                   string `json:"whip_url,omitempty"`
	WHIPUser                  string `json:"whip_user,omitempty"`
	WHIPPassword              string `json:"whip_password,omitempty"`
	WHIPToken                 string `json:"whip_token,omitempty"`
	HLSURL                    string `json:"hls_url,omitempty"`
	RecordingEnabled          bool   `json:"recording_enabled"`
	RecordingObjectPrefix     string `json:"recording_object_prefix,omitempty"`
	PlaybackSigningConfigured bool   `json:"playback_signing_configured"`
	MediaMTXError             string `json:"mediamtx_error,omitempty"`

	CloudflareConfigured   bool   `json:"cloudflare_configured"`
	CloudflareLiveInputUID string `json:"cloudflare_live_input_uid,omitempty"`
	CloudflareError        string `json:"cloudflare_error,omitempty"`
}

type goLiveRequest struct {
	PlaybackHLSURL string `json:"playback_hls_url"`
}

func (h *Handler) GoLive(w http.ResponseWriter, r *http.Request) {
	roomID, err := uuid.Parse(chi.URLParam(r, "roomID"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid room id")
		return
	}

	var req goLiveRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if status, msg, err := h.checkOwnership(r, roomID); err != nil {
		httputil.Error(w, status, msg)
		return
	}

	// With MediaMTX ingest, "go live" cannot fake it: the room goes
	// live when OBS / the browser actually connects (auth webhook).
	// Answer 202 waiting-for-encoder with the ingest details, unless
	// the creator supplied their own playback URL (legacy path).
	if h.MediaMTX.Configured() && req.PlaybackHLSURL == "" {
		room, err := h.Rooms.FindByID(r.Context(), roomID)
		if err != nil {
			log.Printf("liveroom: go live: load room=%s: %v", roomID, err)
			if errors.Is(err, ErrNotFound) {
				httputil.Error(w, http.StatusNotFound, "room not found")
			} else {
				httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			}
			return
		}
		if room.Status == StatusLive {
			httputil.JSON(w, http.StatusOK, map[string]interface{}{
				"message": "room is now live", "status": StatusLive, "room_id": roomID,
			})
			return
		}
		if room.Status != StatusOffline {
			httputil.Error(w, http.StatusConflict, "room has already ended")
			return
		}
		hlsURL := h.MediaMTX.HLSURL(roomID)
		if err := h.Rooms.SetPlaybackURL(r.Context(), roomID, hlsURL); err != nil {
			log.Printf("liveroom: go live: store playback URL room=%s: %v", roomID, err)
		}
		httputil.JSON(w, http.StatusAccepted, map[string]interface{}{
			"message":       "waiting for encoder: start OBS or browser publishing and the room will go live",
			"status":        StatusOffline,
			"room_id":       roomID,
			"provider":      "mediamtx",
			"mediamtx_path": mediamtx.Path(roomID),
			"ingest_url":    h.MediaMTX.OBSServer(),
			"whip_url":      h.MediaMTX.WHIPURL(roomID),
			"hls_url":       hlsURL,
		})
		return
	}

	playbackURL := req.PlaybackHLSURL
	if playbackURL == "" && h.MediaMTX.Configured() {
		playbackURL = h.MediaMTX.HLSURL(roomID)
	}
	if err := h.Rooms.GoLive(r.Context(), roomID, playbackURL); err != nil {
		log.Printf("liveroom: go live room=%s mediamtxConfigured=%v playbackURLSet=%v: %v", roomID, h.MediaMTX.Configured(), playbackURL != "", err)
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.Message(w, http.StatusOK, "room is now live")
}

func (h *Handler) End(w http.ResponseWriter, r *http.Request) {
	roomID, err := uuid.Parse(chi.URLParam(r, "roomID"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid room id")
		return
	}

	if status, msg, err := h.checkOwnership(r, roomID); err != nil {
		httputil.Error(w, status, msg)
		return
	}

	if err := h.Rooms.End(r.Context(), roomID); err != nil {
		log.Printf("liveroom: end room=%s: %v", roomID, err)
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	// If OBS is still pushing, disconnect it so the recording
	// finalizes and the path stops. Best-effort via the control API.
	if h.MediaMTX.APIConfigured() {
		if _, err := h.MediaMTX.KickPublisher(r.Context(), roomID); err != nil {
			log.Printf("liveroom: end room=%s: kick publisher (best-effort): %v", roomID, err)
		}
	}
	// Tell everyone still watching (and the creator's studio) right away
	// instead of leaving them staring at a frozen player.
	payload := map[string]interface{}{"room_id": roomID, "status": StatusEnded}
	h.Hub.Broadcast(ws.RoomChannel(roomID), "stream.ended", payload)
	if callerID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID); ok {
		h.Hub.Broadcast(ws.StudioChannel(callerID), "stream.ended", payload)
	}
	httputil.Message(w, http.StatusOK, "room ended")
}

// DeleteComment soft-deletes a chat message. The room's creator may
// delete any message in their room (moderation); the author may
// delete their own. Mounted as DELETE
// /live-rooms/{roomID}/chat/{msgID},
// /live-rooms/{roomID}/comments/{commentID} and the older
// /live-rooms/{roomID}/comments/{commentID} creator spelling — all
// the same handler, so the frontend's deleteRoomComment path works.
func (h *Handler) DeleteComment(w http.ResponseWriter, r *http.Request) {
	rawID := chi.URLParam(r, "commentID")
	if rawID == "" {
		rawID = chi.URLParam(r, "msgID")
	}
	messageID, err := uuid.Parse(rawID)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid comment id")
		return
	}

	roomID, authorID, err := h.Rooms.MessageOwner(r.Context(), messageID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "comment not found")
		return
	}
	// When the path names a room, the message must belong to it.
	if pathRoom := chi.URLParam(r, "roomID"); pathRoom != "" {
		if parsed, err := uuid.Parse(pathRoom); err != nil || parsed != roomID {
			httputil.Error(w, http.StatusNotFound, "comment not found")
			return
		}
	}

	callerID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if callerID != authorID {
		if status, msg, err := h.checkOwnership(r, roomID); err != nil {
			httputil.Error(w, status, msg)
			return
		}
	}

	if err := h.Rooms.DeleteComment(r.Context(), messageID); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	h.Hub.Broadcast(ws.RoomChannel(roomID), "chat.delete", map[string]interface{}{
		"room_id":    roomID,
		"message_id": messageID,
	})
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"ok": true, "deleted": true,
		"room_id": roomID, "message_id": messageID, "comment_id": messageID,
	})
}

// checkOwnership returns a non-nil error (with the right HTTP status and
// message already picked) if the room doesn't exist or the caller doesn't own it.
func (h *Handler) checkOwnership(r *http.Request, roomID uuid.UUID) (status int, msg string, err error) {
	room, findErr := h.Rooms.FindByID(r.Context(), roomID)
	if findErr != nil {
		log.Printf("liveroom: load room=%s for ownership check: %v", roomID, findErr)
		if errors.Is(findErr, ErrNotFound) {
			return http.StatusNotFound, "room not found", findErr
		}
		return http.StatusInternalServerError, "something went wrong, please try again", findErr
	}
	callerID, _ := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if room.CreatorID != callerID {
		return http.StatusForbidden, "you do not own this room", errNotOwner
	}
	return 0, "", nil
}

var errNotOwner = errors.New("liveroom: caller does not own this room")

// viewerIDPtr returns the OptionalAuth caller id, or nil for guests.
func viewerIDPtr(r *http.Request) *uuid.UUID {
	if id, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID); ok {
		return &id
	}
	return nil
}

type listRoomsResponse struct {
	Items    []RoomView `json:"items"`
	Featured *RoomView  `json:"featured"`
}

// List backs GET /live-rooms (OptionalAuth): {items, featured}, where
// featured is the top live room (else the first item, else null).
// ?status=live|offline|ended|terminated narrows the list.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	switch status {
	case "", StatusLive, StatusOffline, StatusEnded, StatusTerminated:
	default:
		httputil.Error(w, http.StatusBadRequest, "status must be live, offline, ended or terminated")
		return
	}
	items, err := h.Rooms.ListViews(r.Context(), viewerIDPtr(r), status, 50)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if items == nil {
		items = []RoomView{}
	}
	// Never leak the raw (unsigned) HLS URL on public browsing; playback
	// goes through the entitlement-checked stream endpoint.
	for i := range items {
		items[i].PlaybackHLSURL = nil
	}
	var featured *RoomView
	for i := range items {
		if items[i].Status == StatusLive {
			featured = &items[i]
			break
		}
	}
	if featured == nil && len(items) > 0 {
		featured = &items[0]
	}
	httputil.JSON(w, http.StatusOK, listRoomsResponse{Items: items, Featured: featured})
}

// Detail backs GET /live-rooms/{roomID} (OptionalAuth).
func (h *Handler) Detail(w http.ResponseWriter, r *http.Request) {
	roomID, err := uuid.Parse(chi.URLParam(r, "roomID"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid room id")
		return
	}
	view, err := h.Rooms.FindViewByID(r.Context(), viewerIDPtr(r), roomID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "room not found")
		return
	}
	view.PlaybackHLSURL = nil // see List: no raw HLS on public views
	httputil.JSON(w, http.StatusOK, view)
}
