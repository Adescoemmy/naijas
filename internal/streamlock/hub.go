package streamlock

import (
	"sync"
	"time"
)

// Hub enforces "1 concurrent stream per pass" using an in-memory lock —
// no Redis, per the spec's simplified stack. This is a conscious trade-off:
// it only works correctly with a single API instance. If you ever run more
// than one Go API instance behind a load balancer, locks on different
// instances can't see each other and this stops actually enforcing anything
// — replace it with a shared store (even a Postgres row lock would do)
// before scaling horizontally.
type Hub struct {
	mu    sync.RWMutex
	locks map[string]lockEntry
	ttl   time.Duration
}

type lockEntry struct {
	sessionID string
	expiresAt time.Time
}

// NewHub creates a lock hub with the given lock lifetime (the spec calls
// for 45 seconds, refreshed by the heartbeat endpoint).
func NewHub(ttl time.Duration) *Hub {
	return &Hub{
		locks: make(map[string]lockEntry),
		ttl:   ttl,
	}
}

// Acquire tries to take the lock for `key` (typically "userID:eventID",
// i.e. one lock per pass) under the given sessionID. Succeeds if nobody
// currently holds it, the existing holder's lock has expired, or the same
// sessionID is re-acquiring (idempotent — e.g. the same tab calling
// playback twice). Fails if a *different*, still-live session holds it —
// that's "someone else is already watching with this pass".
func (h *Hub) Acquire(key, sessionID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	existing, held := h.locks[key]
	if held && existing.sessionID != sessionID && time.Now().Before(existing.expiresAt) {
		return false
	}

	h.locks[key] = lockEntry{sessionID: sessionID, expiresAt: time.Now().Add(h.ttl)}
	return true
}

// Heartbeat extends an already-held lock. Returns false if this sessionID
// doesn't currently hold the lock (e.g. it expired and someone else took
// over) — the caller should treat that as "your stream was taken over
// elsewhere" rather than silently continuing.
func (h *Hub) Heartbeat(key, sessionID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	existing, held := h.locks[key]
	if !held || existing.sessionID != sessionID {
		return false
	}
	h.locks[key] = lockEntry{sessionID: sessionID, expiresAt: time.Now().Add(h.ttl)}
	return true
}

// Release gives up the lock early (e.g. the viewer explicitly stops
// watching) rather than waiting for it to expire naturally.
func (h *Hub) Release(key, sessionID string) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if existing, held := h.locks[key]; held && existing.sessionID == sessionID {
		delete(h.locks, key)
	}
}
