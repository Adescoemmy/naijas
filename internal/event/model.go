package event

import (
	"time"

	"github.com/google/uuid"
)

// Status values match the CHECK constraint on events.status.
const (
	StatusDraft           = "draft"
	StatusScheduled       = "scheduled"
	StatusStartingSoon    = "starting_soon"
	StatusLive            = "live"
	StatusEnded           = "ended"
	StatusReplayAvailable = "replay_available"
	StatusArchived        = "archived"
	StatusTerminated      = "terminated"
)

// Event mirrors a row in the events table.
type Event struct {
	ID              uuid.UUID
	CreatorID       uuid.UUID
	Slug            string
	Title           string
	Description     *string
	Category        string
	Venue           *string
	PosterURL       *string
	TrailerURL      *string
	Status          string
	StartsAt        time.Time
	EndsAt          *time.Time
	ReplayExpiresAt *time.Time
	AllowGifts      bool
	IsFeatured      bool
	WaitlistCount   int
	LaunchMode      string // schedule | live (migration 010; '' before)
	CreatedAt       time.Time
	UpdatedAt       time.Time
	// Host identity, joined from users/creator_profiles on list/detail
	// queries; empty on plain row scans.
	HostName   string
	HostHandle string
	HostAvatar *string
	// ViewerCount is the live room's current viewer count, joined on
	// list queries (events has no viewer column of its own); 0 when
	// the event is not live or has no room.
	ViewerCount int
	// ShareCount is events.share_count (migrations/002, re-asserted in
	// 008); filled on list/detail/replay queries, 0 on plain row scans.
	ShareCount int
	// Per-viewer state, filled when the query knows the caller
	// (OptionalAuth list/detail, /me/events). All false for guests.
	Joined     bool // caller is on the waitlist
	HasPass    bool // caller holds an event pass
	Bookmarked bool // caller bookmarked the event
}

// TicketTier mirrors a row in event_ticket_tiers. Prices are stored in
// minor units (kobo/cents/pence) across all three supported currencies.
type TicketTier struct {
	ID        uuid.UUID `json:"id"`
	EventID   uuid.UUID `json:"event_id"`
	Name      string    `json:"name"`
	PriceNGN  int       `json:"price_ngn"`
	PriceUSD  int       `json:"price_usd"`
	PriceGBP  int       `json:"price_gbp"`
	Perks     []string  `json:"perks"` // unmarshalled from perks_json
	SortOrder int       `json:"sort_order"`
}

// PriceFor returns the minor-unit price for a given currency code.
// An unsupported currency returns 0 (never a silent NGN fallback), so
// checkout rejects it instead of charging the NGN price in another
// currency. A supported currency the tier is not priced in also
// returns its stored 0, which checkout rejects the same way.
func (t *TicketTier) PriceFor(currency string) int {
	switch currency {
	case "NGN":
		return t.PriceNGN
	case "USD":
		return t.PriceUSD
	case "GBP":
		return t.PriceGBP
	default:
		return 0
	}
}

// SupportedCurrency reports whether currency is one checkout accepts.
func SupportedCurrency(currency string) bool {
	switch currency {
	case "NGN", "USD", "GBP":
		return true
	}
	return false
}

// EventSummary is the shape returned on event listing endpoints —
// deliberately lighter than the full Event struct.
type EventSummary struct {
	ID            uuid.UUID  `json:"id"`
	CreatorID     uuid.UUID  `json:"creator_id"`
	Slug          string     `json:"slug"`
	Title         string     `json:"title"`
	Description   *string    `json:"description,omitempty"`
	Category      string     `json:"category"`
	Venue         *string    `json:"venue,omitempty"`
	PosterURL     *string    `json:"poster_url,omitempty"`
	Status        string     `json:"status"`
	StartsAt      time.Time  `json:"starts_at"`
	EndsAt        *time.Time `json:"ends_at,omitempty"`
	IsFeatured    bool       `json:"is_featured"`
	AllowGifts    bool       `json:"allow_gifts"`
	WaitlistCount int        `json:"waitlist_count"`
	HostName      string     `json:"host_name,omitempty"`
	HostHandle    string     `json:"host_handle,omitempty"`
	HostAvatar    *string    `json:"host_avatar,omitempty"`
	ViewerCount   int        `json:"viewer_count,omitempty"`
	// TrailerURL is always present (null when the event has no
	// trailer) so the detail screen can decide without guessing
	// whether the field exists.
	TrailerURL *string `json:"trailer_url"`
	ShareCount int     `json:"share_count"`
	// LaunchMode is how the creator chose to launch (schedule|live);
	// RoomID is the event's live room when one exists, so the studio
	// Overview "Open Studio" lands in the broadcast studio.
	LaunchMode string     `json:"launch_mode,omitempty"`
	RoomID     *uuid.UUID `json:"room_id,omitempty"`
	// Per-viewer initial state for cards/calendar/detail: waitlist
	// membership (joined == waitlisted, both spellings sent),
	// pass ownership and bookmark. False for guests.
	// IsFree: no ticket tiers (set by discovery enrichment on
	// landing/home; false elsewhere means "not answered", and the
	// price pointers below are then absent rather than zero-priced).
	IsFree     bool `json:"is_free"`
	PriceNGN   *int `json:"price_ngn,omitempty"`
	PriceUSD   *int `json:"price_usd,omitempty"`
	PriceGBP   *int `json:"price_gbp,omitempty"`
	Joined     bool `json:"joined"`
	Waitlisted bool `json:"waitlisted"`
	HasPass    bool `json:"has_pass"`
	Bookmarked bool `json:"bookmarked"`
}

func (e *Event) ToSummary() EventSummary {
	return EventSummary{
		ID:            e.ID,
		CreatorID:     e.CreatorID,
		Slug:          e.Slug,
		Title:         e.Title,
		Description:   e.Description,
		Category:      e.Category,
		Venue:         e.Venue,
		PosterURL:     e.PosterURL,
		Status:        e.Status,
		StartsAt:      e.StartsAt,
		EndsAt:        e.EndsAt,
		IsFeatured:    e.IsFeatured,
		AllowGifts:    e.AllowGifts,
		WaitlistCount: e.WaitlistCount,
		HostName:      e.HostName,
		HostHandle:    e.HostHandle,
		HostAvatar:    e.HostAvatar,
		ViewerCount:   e.ViewerCount,
		TrailerURL:    e.TrailerURL,
		ShareCount:    e.ShareCount,
		LaunchMode:    e.LaunchMode,
		Joined:        e.Joined,
		Waitlisted:    e.Joined,
		HasPass:       e.HasPass,
		Bookmarked:    e.Bookmarked,
	}
}

// EventDetail is the fuller shape for a single-event page, including tiers.
type EventDetail struct {
	EventSummary
	ReplayExpiresAt *time.Time `json:"replay_expires_at,omitempty"`
	// RoomID is the live room for this event (live one preferred, else the
	// most recent), null when no room exists yet.
	RoomID *uuid.UUID `json:"room_id"`
	// Entitled is the playback gate answered up front: pass holder,
	// active subscriber, the event's creator, or a free event
	// (no ticket tiers). HasPass (in the summary) stays strict —
	// it only means a bought pass.
	Entitled bool `json:"entitled"`
	IsFree   bool `json:"is_free"`
	// Reaction state (event_reactions/event_shares, migration 008):
	// the caller's own like/dislike/share plus the totals. Reaction
	// is "like", "dislike" or "".
	Reaction     string       `json:"reaction"`
	Liked        bool         `json:"liked"`
	Disliked     bool         `json:"disliked"`
	Shared       bool         `json:"shared"`
	LikeCount    int64        `json:"like_count"`
	DislikeCount int64        `json:"dislike_count"`
	Tiers        []TicketTier `json:"ticket_tiers"`
}

// ReactionState is the like/dislike/share/bookmark state of one event
// for one viewer, returned by the reactions endpoints and embedded in
// the event detail.
type ReactionState struct {
	EventID      uuid.UUID `json:"event_id"`
	Reaction     string    `json:"reaction"` // "like", "dislike" or ""
	Liked        bool      `json:"liked"`
	Disliked     bool      `json:"disliked"`
	Shared       bool      `json:"shared"`
	Bookmarked   bool      `json:"bookmarked"`
	LikeCount    int64     `json:"like_count"`
	DislikeCount int64     `json:"dislike_count"`
	ShareCount   int64     `json:"share_count"`
}
