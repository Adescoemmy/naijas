package ws

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/token"
)

// Connection timing: the server pings every pingPeriod and expects a pong
// (or any message) within pongWait, so dead connections are reaped instead
// of lingering in viewer counts forever.
const (
	writeWait      = 10 * time.Second
	pongWait       = 60 * time.Second
	pingPeriod     = 30 * time.Second
	authWait       = 10 * time.Second // deadline for first-message auth
	maxMessageSize = 4096
)

type Handler struct {
	Hub *Hub
	JWT *token.JWTManager
	// AllowedOrigins is the same exact origin list as CORS
	// (middleware.AllowedOrigins). Empty falls back to localhost dev
	// origins only.
	AllowedOrigins []string
}

// RegisterRoutes mounts GET /ws. Mount it outside any request-timeout
// middleware (chi's chimw.Timeout): a websocket is meant to outlive the
// usual 30s request budget, and the timeout context would kill it.
func RegisterRoutes(r chi.Router, h *Handler) {
	r.Get("/ws", h.ServeWS)
}

// checkOrigin allows the exact configured frontend origins (same list
// as CORS) and same-host requests, and rejects everything else — no
// "*.vercel.app" wildcard. Browsers always send Origin on websocket
// handshakes; non-browser clients (curl, tests) don't, and they're
// still gated by the JWT either way.
func (h *Handler) checkOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Host == r.Host {
		return true
	}
	allowed := h.AllowedOrigins
	if len(allowed) == 0 {
		allowed = []string{"http://localhost:3000", "http://127.0.0.1:3000"}
	}
	normalized := u.Scheme + "://" + u.Host
	for _, a := range allowed {
		if strings.EqualFold(a, normalized) {
			return true
		}
	}
	return false
}

func (h *Handler) upgrader() *websocket.Upgrader {
	return &websocket.Upgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
		CheckOrigin:     h.checkOrigin,
	}
}

// ServeWS upgrades GET /ws to a websocket.
//
// Auth, either way (browsers can't set headers on a websocket handshake,
// which is why the query-token path exists):
//
//	/ws?token=<access JWT>&room=<roomID>&studio=<creatorID>
//	or connect bare and send {"type":"auth","token":"<access JWT>"} first.
//
// room/studio query params subscribe the client to those channels up
// front; more can be added later with {"type":"subscribe","channel":...}.
// Every client is always subscribed to its own user:<id> channel.
// Entitlement is "authenticated" for room channels at this stage — pass/
// ticket checks already gate the playback URL itself; tighten here if chat
// ever needs to be pass-only too. studio:<id> is restricted to that
// creator themselves, since studio events are private.
func (h *Handler) ServeWS(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()

	// Validate channel params before upgrading so a bad id is a plain
	// HTTP 400 the frontend can read, not a dropped socket.
	var roomID, studioID *uuid.UUID
	if raw := query.Get("room"); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			httputil.Error(w, http.StatusBadRequest, "invalid room id")
			return
		}
		roomID = &parsed
	}
	if raw := query.Get("studio"); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			httputil.Error(w, http.StatusBadRequest, "invalid studio id")
			return
		}
		studioID = &parsed
	}

	// Token may arrive as ?token= or a normal Authorization header
	// (non-browser clients). A present-but-invalid token is rejected
	// before the upgrade; no token at all falls through to first-message
	// auth after the upgrade.
	var claims *token.Claims
	bearer := ""
	if header := r.Header.Get("Authorization"); strings.HasPrefix(header, "Bearer ") {
		bearer = strings.TrimPrefix(header, "Bearer ")
	}
	if raw := strings.TrimSpace(firstNonEmpty(query.Get("token"), bearer)); raw != "" && raw != "null" && raw != "undefined" {
		parsed, err := h.JWT.ParseAccessToken(raw)
		if err != nil {
			if errors.Is(err, token.ErrTokenExpired) {
				httputil.ErrorCode(w, http.StatusUnauthorized, "TOKEN_EXPIRED", "your session has expired")
			} else {
				httputil.ErrorCode(w, http.StatusUnauthorized, "UNAUTHORIZED", "sign in to continue")
			}
			return
		}
		claims = parsed
	}

	conn, err := h.upgrader().Upgrade(w, r, nil)
	if err != nil {
		return // upgrader already wrote the error response
	}

	if claims == nil {
		claims, err = h.awaitFirstMessageAuth(conn)
		if err != nil {
			_ = conn.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "authentication required"),
				time.Now().Add(writeWait))
			_ = conn.Close()
			return
		}
	}

	client := newClient(claims.UserID, claims.Role, conn)
	h.Hub.Register(client)
	h.Hub.Subscribe(client, UserChannel(claims.UserID))
	if roomID != nil {
		h.Hub.Subscribe(client, RoomChannel(*roomID))
	}
	if studioID != nil && *studioID == claims.UserID {
		h.Hub.Subscribe(client, StudioChannel(*studioID))
	}

	// Tell the client who it is and what it's subscribed to, so the
	// frontend doesn't have to guess whether the handshake fully worked.
	client.sendEvent("connected", "", map[string]interface{}{
		"user_id":  claims.UserID,
		"channels": h.Hub.Channels(client),
	})
	if roomID != nil {
		h.broadcastViewerCount(*roomID)
	}

	go h.writePump(client)
	h.readPump(client) // blocks until the connection ends

	// readPump returning means the socket is done: leave every channel,
	// then let remaining viewers see the updated count.
	rooms := roomChannelsOf(h.Hub.Channels(client))
	h.Hub.Unregister(client)
	for _, id := range rooms {
		h.broadcastViewerCount(id)
	}
}

// awaitFirstMessageAuth reads one message and expects
// {"type":"auth","token":"<access JWT>"}. Anything else (or silence past
// authWait) fails the connection.
func (h *Handler) awaitFirstMessageAuth(conn *websocket.Conn) (*token.Claims, error) {
	_ = conn.SetReadDeadline(time.Now().Add(authWait))
	_, raw, err := conn.ReadMessage()
	if err != nil {
		return nil, err
	}
	var msg struct {
		Type  string `json:"type"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil || msg.Type != "auth" || msg.Token == "" {
		return nil, token.ErrInvalidToken
	}
	claims, err := h.JWT.ParseAccessToken(msg.Token)
	if err != nil {
		return nil, err
	}
	_ = conn.SetReadDeadline(time.Time{}) // readPump sets its own deadline
	return claims, nil
}

// clientMessage is what a connected client may send: subscribe/unsubscribe
// to channels, or an app-level ping. Chat itself goes through the REST
// endpoint (it needs policy/keyword/blocked checks), not the socket.
type clientMessage struct {
	Type    string `json:"type"`    // "subscribe", "unsubscribe" or "ping"
	Channel string `json:"channel"` // for subscribe/unsubscribe
}

// readPump is the only reader on the connection. It applies subscribe
// requests and keeps the read deadline alive on pongs.
func (h *Handler) readPump(c *Client) {
	defer c.conn.Close()
	c.conn.SetReadLimit(maxMessageSize)
	_ = c.conn.SetReadDeadline(time.Now().Add(pongWait))
	c.conn.SetPongHandler(func(string) error {
		return c.conn.SetReadDeadline(time.Now().Add(pongWait))
	})

	for {
		_, raw, err := c.conn.ReadMessage()
		if err != nil {
			return // closed, timed out, or broken — ServeWS cleans up
		}
		var msg clientMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			continue // ignore junk rather than dropping the connection
		}
		switch msg.Type {
		case "ping":
			c.sendEvent("pong", "", nil)
		case "subscribe":
			if h.canSubscribe(c, msg.Channel) {
				h.Hub.Subscribe(c, msg.Channel)
				c.sendEvent("subscribed", msg.Channel, nil)
				if id, ok := parseRoomChannel(msg.Channel); ok {
					h.broadcastViewerCount(id)
				}
			} else {
				c.sendEvent("error", msg.Channel, map[string]string{"error": "cannot subscribe to this channel"})
			}
		case "unsubscribe":
			h.Hub.Unsubscribe(c, msg.Channel)
			c.sendEvent("unsubscribed", msg.Channel, nil)
			if id, ok := parseRoomChannel(msg.Channel); ok {
				h.broadcastViewerCount(id)
			}
		}
	}
}

// writePump is the only writer on the connection (gorilla allows one
// concurrent reader and one concurrent writer): queued events plus a
// periodic ping so proxies don't idle the socket out.
func (h *Handler) writePump(c *Client) {
	ticker := time.NewTicker(pingPeriod)
	defer func() {
		ticker.Stop()
		c.conn.Close()
	}()

	for {
		select {
		case <-c.done:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			_ = c.conn.WriteMessage(websocket.CloseMessage, []byte{})
			return
		case msg := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
				return
			}
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

// canSubscribe enforces the channel rules: room:<uuid> for any
// authenticated user, user:/studio: only for yourself.
func (h *Handler) canSubscribe(c *Client, channel string) bool {
	prefix, rawID, found := strings.Cut(channel, ":")
	if !found {
		return false
	}
	id, err := uuid.Parse(rawID)
	if err != nil {
		return false
	}
	switch prefix {
	case "room":
		return true
	case "user", "studio":
		return id == c.userID
	}
	return false
}

func (h *Handler) broadcastViewerCount(roomID uuid.UUID) {
	channel := RoomChannel(roomID)
	h.Hub.Broadcast(channel, "viewer.count", map[string]interface{}{
		"room_id":      roomID,
		"viewer_count": h.Hub.ViewerCount(channel),
	})
}

func parseRoomChannel(channel string) (uuid.UUID, bool) {
	rawID, found := strings.CutPrefix(channel, "room:")
	if !found {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(rawID)
	return id, err == nil
}

func roomChannelsOf(channels []string) []uuid.UUID {
	var rooms []uuid.UUID
	for _, channel := range channels {
		if id, ok := parseRoomChannel(channel); ok {
			rooms = append(rooms, id)
		}
	}
	return rooms
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
