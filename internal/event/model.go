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
	CreatedAt       time.Time
	UpdatedAt       time.Time
	// Host identity, joined from users/creator_profiles on list/detail
	// queries; empty on plain row scans.
	HostName   string
	HostHandle string
	HostAvatar *string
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
// Callers should validate currency is one of NGN/USD/GBP before calling this.
func (t *TicketTier) PriceFor(currency string) int {
	switch currency {
	case "USD":
		return t.PriceUSD
	case "GBP":
		return t.PriceGBP
	default:
		return t.PriceNGN
	}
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
	}
}

// EventDetail is the fuller shape for a single-event page, including tiers.
type EventDetail struct {
	EventSummary
	TrailerURL      *string    `json:"trailer_url,omitempty"`
	ReplayExpiresAt *time.Time `json:"replay_expires_at,omitempty"`
	// RoomID is the live room for this event (live one preferred, else the
	// most recent), null when no room exists yet.
	RoomID  *uuid.UUID   `json:"room_id"`
	Joined  bool         `json:"joined"`   // caller is on the waitlist
	HasPass bool         `json:"has_pass"` // caller holds an event pass
	Tiers   []TicketTier `json:"ticket_tiers"`
}
