package ws

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

// fakeClient is a client with no socket — hub tests only care about the
// send queue, which is exactly what Broadcast writes to.
func fakeClient() *Client {
	return newClient(uuid.New(), "viewer", nil)
}

func TestBroadcastDeliversOnlyToSubscribers(t *testing.T) {
	hub := NewHub()
	roomID := uuid.New()
	inRoom, elsewhere := fakeClient(), fakeClient()
	hub.Register(inRoom)
	hub.Register(elsewhere)
	hub.Subscribe(inRoom, RoomChannel(roomID))
	hub.Subscribe(elsewhere, UserChannel(elsewhere.userID))

	delivered := hub.Broadcast(RoomChannel(roomID), "chat.message", map[string]string{"body": "hello"})
	if delivered != 1 {
		t.Fatalf("delivered = %d, want 1", delivered)
	}

	select {
	case raw := <-inRoom.send:
		var ev Event
		if err := json.Unmarshal(raw, &ev); err != nil {
			t.Fatalf("event is not valid JSON: %v", err)
		}
		if ev.Type != "chat.message" || ev.Channel != RoomChannel(roomID) {
			t.Fatalf("event = %+v, want chat.message on %s", ev, RoomChannel(roomID))
		}
		var payload map[string]string
		if err := json.Unmarshal(ev.Payload, &payload); err != nil || payload["body"] != "hello" {
			t.Fatalf("payload = %s, want body=hello", ev.Payload)
		}
	default:
		t.Fatal("subscriber received nothing")
	}

	select {
	case raw := <-elsewhere.send:
		t.Fatalf("non-subscriber received %s", raw)
	default:
	}
}

func TestRegisterUnregisterAndViewerCount(t *testing.T) {
	hub := NewHub()
	roomID := uuid.New()
	a, b := fakeClient(), fakeClient()
	hub.Register(a)
	hub.Register(b)
	hub.Subscribe(a, RoomChannel(roomID))
	hub.Subscribe(b, RoomChannel(roomID))
	hub.Subscribe(a, RoomChannel(roomID)) // duplicate subscribe is a no-op

	if got := hub.ViewerCount(RoomChannel(roomID)); got != 2 {
		t.Fatalf("viewer count = %d, want 2", got)
	}

	hub.Unregister(a)
	if got := hub.ViewerCount(RoomChannel(roomID)); got != 1 {
		t.Fatalf("viewer count after unregister = %d, want 1", got)
	}
	if delivered := hub.Broadcast(RoomChannel(roomID), "stream.likes", nil); delivered != 1 {
		t.Fatalf("delivered after unregister = %d, want 1", delivered)
	}

	// Unregistering twice (read pump cleanup + slow-client drop racing)
	// must not panic.
	hub.Unregister(a)
	hub.Unregister(b)
	if got := hub.ViewerCount(RoomChannel(roomID)); got != 0 {
		t.Fatalf("viewer count after all left = %d, want 0", got)
	}
}

func TestBroadcastDropsSlowClient(t *testing.T) {
	hub := NewHub()
	roomID := uuid.New()
	slow := fakeClient()
	hub.Register(slow)
	hub.Subscribe(slow, RoomChannel(roomID))

	// Fill the buffer completely, then one more broadcast must drop the
	// client instead of blocking.
	for i := 0; i < cap(slow.send); i++ {
		if delivered := hub.Broadcast(RoomChannel(roomID), "chat.message", nil); delivered != 1 {
			t.Fatalf("broadcast %d delivered = %d, want 1", i, delivered)
		}
	}
	if delivered := hub.Broadcast(RoomChannel(roomID), "chat.message", nil); delivered != 0 {
		t.Fatalf("overflow broadcast delivered = %d, want 0", delivered)
	}
	if got := hub.ViewerCount(RoomChannel(roomID)); got != 0 {
		t.Fatalf("slow client still subscribed, viewer count = %d", got)
	}
}

func TestNilHubIsSafe(t *testing.T) {
	var hub *Hub // handlers hold an optional Hub field
	if delivered := hub.Broadcast("room:x", "chat.message", nil); delivered != 0 {
		t.Fatalf("nil hub delivered = %d, want 0", delivered)
	}
	if got := hub.ViewerCount("room:x"); got != 0 {
		t.Fatalf("nil hub viewer count = %d, want 0", got)
	}
}

func TestCanSubscribeRules(t *testing.T) {
	h := &Handler{Hub: NewHub()}
	me := fakeClient()
	other := uuid.New()

	cases := []struct {
		channel string
		want    bool
	}{
		{RoomChannel(uuid.New()), true},  // any room, authenticated
		{UserChannel(me.userID), true},   // own user channel
		{UserChannel(other), false},      // someone else's — private
		{StudioChannel(me.userID), true}, // own studio
		{StudioChannel(other), false},    // someone else's studio — private
		{"room:not-a-uuid", false},
		{"admin:" + other.String(), false}, // unknown prefix
		{"no-prefix", false},
	}
	for _, tc := range cases {
		if got := h.canSubscribe(me, tc.channel); got != tc.want {
			t.Errorf("canSubscribe(%q) = %v, want %v", tc.channel, got, tc.want)
		}
	}
}
