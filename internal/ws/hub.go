// Package ws is the realtime layer: one in-memory hub fanning events out
// to websocket clients subscribed to named channels.
//
// Channel naming convention (helpers below build these — don't hand-roll
// the strings at call sites):
//
//	room:<roomID>     everyone watching a live room (chat, gifts, likes)
//	user:<userID>     one user's private events (wallet, notifications)
//	studio:<userID>   a creator's studio dashboard events
//
// Like internal/streamlock, this is deliberately in-memory with no Redis,
// matching the spec's single-API-instance stack. If the API ever runs more
// than one instance, broadcasts only reach clients connected to the same
// instance — that is the point to put a shared bus (Redis pub/sub or
// Postgres LISTEN/NOTIFY) behind Broadcast.
package ws

import (
	"encoding/json"
	"sync"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
)

// Event is the wire shape of every server -> client message:
// {"type": "chat.message", "channel": "room:<id>", "payload": {...}}.
type Event struct {
	Type    string          `json:"type"`
	Channel string          `json:"channel,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// RoomChannel is the channel everyone watching a live room subscribes to.
func RoomChannel(roomID uuid.UUID) string { return "room:" + roomID.String() }

// UserChannel is a single user's private channel.
func UserChannel(userID uuid.UUID) string { return "user:" + userID.String() }

// StudioChannel is a creator's studio dashboard channel, keyed by the
// creator's user id (the same id live_rooms.creator_id carries).
func StudioChannel(creatorID uuid.UUID) string { return "studio:" + creatorID.String() }

// Client is one connected websocket. The send channel is buffered so a
// slow reader never blocks Broadcast for everyone else; a client that
// still can't keep up is dropped (see Broadcast).
type Client struct {
	userID uuid.UUID
	role   string
	conn   *websocket.Conn // nil in hub unit tests, which only use send
	send   chan []byte
	// done is closed by Hub.Unregister instead of closing send: Broadcast
	// may already hold a snapshot containing this client, and sending on a
	// closed channel would panic. Selecting on done avoids that race.
	done chan struct{}
	// channels is only touched while holding Hub.mu.
	channels map[string]bool
}

func newClient(userID uuid.UUID, role string, conn *websocket.Conn) *Client {
	return &Client{
		userID:   userID,
		role:     role,
		conn:     conn,
		send:     make(chan []byte, 64),
		done:     make(chan struct{}),
		channels: make(map[string]bool),
	}
}

// UserID returns the authenticated user this connection belongs to.
func (c *Client) UserID() uuid.UUID { return c.userID }

// enqueue queues one already-marshalled message without blocking.
// Returns false if the client is gone or too slow to keep up.
func (c *Client) enqueue(msg []byte) bool {
	select {
	case <-c.done:
		return false
	case c.send <- msg:
		return true
	default:
		return false
	}
}

// sendEvent marshals and queues a single event to just this client
// (acks, the connected hello) rather than a whole channel.
func (c *Client) sendEvent(eventType, channel string, payload interface{}) {
	msg, err := marshalEvent(eventType, channel, payload)
	if err != nil {
		return
	}
	c.enqueue(msg)
}

func marshalEvent(eventType, channel string, payload interface{}) ([]byte, error) {
	ev := Event{Type: eventType, Channel: channel}
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		ev.Payload = raw
	}
	return json.Marshal(ev)
}

// Hub tracks connected clients and which channels each is subscribed to.
// The zero value is not usable — call NewHub. A nil *Hub is safe to call
// Broadcast/ViewerCount on (they no-op), so handlers can hold an optional
// Hub field without nil-checking at every broadcast site.
type Hub struct {
	mu       sync.RWMutex
	clients  map[*Client]bool
	channels map[string]map[*Client]bool
}

func NewHub() *Hub {
	return &Hub{
		clients:  make(map[*Client]bool),
		channels: make(map[string]map[*Client]bool),
	}
}

// Register adds a client to the hub. Subscribe it to channels with
// Subscribe — Register alone receives nothing.
func (h *Hub) Register(c *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.clients[c] = true
}

// Unregister removes a client from the hub and every channel it was in,
// and signals its write pump to stop. Safe to call more than once.
func (h *Hub) Unregister(c *Client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.clients[c] {
		return // already unregistered; don't close done twice
	}
	delete(h.clients, c)
	for channel := range c.channels {
		delete(h.channels[channel], c)
		if len(h.channels[channel]) == 0 {
			delete(h.channels, channel)
		}
	}
	c.channels = make(map[string]bool)
	close(c.done)
}

// Subscribe adds a registered client to a channel. Subscribing twice to
// the same channel is a no-op.
func (h *Hub) Subscribe(c *Client, channel string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.clients[c] {
		return
	}
	if h.channels[channel] == nil {
		h.channels[channel] = make(map[*Client]bool)
	}
	h.channels[channel][c] = true
	c.channels[channel] = true
}

// Unsubscribe removes a client from one channel.
func (h *Hub) Unsubscribe(c *Client, channel string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.channels[channel], c)
	if len(h.channels[channel]) == 0 {
		delete(h.channels, channel)
	}
	delete(c.channels, channel)
}

// Channels returns a snapshot of the channels a client is subscribed to.
func (h *Hub) Channels(c *Client) []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]string, 0, len(c.channels))
	for channel := range c.channels {
		out = append(out, channel)
	}
	return out
}

// ViewerCount is how many clients are currently subscribed to a channel —
// for a room channel, that's the live viewer count.
func (h *Hub) ViewerCount(channel string) int {
	if h == nil {
		return 0
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.channels[channel])
}

// Broadcast sends one event to every client subscribed to channel and
// returns how many it was queued for. It never blocks: a client whose
// buffer is full is unregistered (its write pump then closes the socket
// and the frontend reconnects) rather than stalling the caller — a chat
// POST shouldn't hang because one viewer's connection died.
func (h *Hub) Broadcast(channel, eventType string, payload interface{}) int {
	if h == nil {
		return 0 // realtime not wired up (e.g. tests, partial main.go)
	}
	msg, err := marshalEvent(eventType, channel, payload)
	if err != nil {
		return 0
	}

	h.mu.RLock()
	targets := make([]*Client, 0, len(h.channels[channel]))
	for c := range h.channels[channel] {
		targets = append(targets, c)
	}
	h.mu.RUnlock()

	delivered := 0
	for _, c := range targets {
		if c.enqueue(msg) {
			delivered++
		} else {
			// Buffer full or already gone. Unregister is idempotent and
			// takes the write lock, so do it outside the read lock above.
			h.Unregister(c)
		}
	}
	return delivered
}
