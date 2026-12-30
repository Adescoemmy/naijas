package event

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"naija-stream-auth/internal/storage"
)

var ErrNotFound = errors.New("event: not found")

type Repository struct {
	pool *pgxpool.Pool
	// Storage resolves poster/host-avatar object keys into display
	// URLs. Nil-safe filtering still applies. Wired in main.go.
	Storage *storage.Client
}

func (r *Repository) imageURL(stored *string) *string {
	if r == nil {
		var client *storage.Client
		return client.ResolveImageURL(stored)
	}
	return r.Storage.ResolveImageURL(stored)
}

// resolveImages turns the stored poster/avatar values on a scanned
// event into display URLs (poster_url holds an upload key).
func (r *Repository) resolveImages(e *Event) {
	e.PosterURL = r.imageURL(e.PosterURL)
	e.HostAvatar = r.imageURL(e.HostAvatar)
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

const eventColumns = `
	id, creator_id, slug, title, description, category, venue, poster_url,
	trailer_url, status, starts_at, ends_at, replay_expires_at, allow_gifts,
	is_featured, waitlist_count, created_at, updated_at`

func (r *Repository) scanEvent(row pgx.Row) (*Event, error) {
	var e Event
	err := row.Scan(
		&e.ID, &e.CreatorID, &e.Slug, &e.Title, &e.Description, &e.Category, &e.Venue, &e.PosterURL,
		&e.TrailerURL, &e.Status, &e.StartsAt, &e.EndsAt, &e.ReplayExpiresAt, &e.AllowGifts,
		&e.IsFeatured, &e.WaitlistCount, &e.CreatedAt, &e.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err == nil {
		r.resolveImages(&e)
	}
	return &e, err
}

// ListUpcoming returns scheduled/live/starting-soon events, newest waitlist first
// (matches idx_events_waitlist_desc — this is the "home ranking" query).
func (r *Repository) ListUpcoming(ctx context.Context, limit int) ([]Event, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+eventColumnsPrefixed+`,
			COALESCE(cp.stage_name, u.full_name, ''), COALESCE(u.handle, ''), u.avatar_url
		FROM events e
		JOIN users u ON u.id = e.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = e.creator_id
		WHERE e.status IN ('scheduled', 'starting_soon', 'live')
		ORDER BY e.waitlist_count DESC, e.starts_at ASC
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	events := []Event{}
	for rows.Next() {
		e, err := r.scanEventWithHost(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, *e)
	}
	return events, rows.Err()
}

// FindBySlug fetches one event by its public slug.
func (r *Repository) FindBySlug(ctx context.Context, slug string) (*Event, error) {
	query := `SELECT ` + eventColumns + ` FROM events WHERE slug = $1`
	return r.scanEvent(r.pool.QueryRow(ctx, query, slug))
}

// FindByID fetches one event by primary key.
func (r *Repository) FindByID(ctx context.Context, id uuid.UUID) (*Event, error) {
	query := `SELECT ` + eventColumns + ` FROM events WHERE id = $1`
	return r.scanEvent(r.pool.QueryRow(ctx, query, id))
}

// Create inserts a new event owned by the given creator. Starts life as 'draft'.
func (r *Repository) Create(ctx context.Context, creatorID uuid.UUID, slug, title, category string, description, venue *string) (*Event, error) {
	query := `
		INSERT INTO events (creator_id, slug, title, description, category, venue, status, starts_at)
		VALUES ($1, $2, $3, $4, $5, $6, 'draft', now())
		RETURNING ` + eventColumns
	return r.scanEvent(r.pool.QueryRow(ctx, query, creatorID, slug, title, description, category, venue))
}

// ListTiersForEvent returns the ticket tiers for one event, cheapest/first sort_order first.
func (r *Repository) ListTiersForEvent(ctx context.Context, eventID uuid.UUID) ([]TicketTier, error) {
	query := `
		SELECT id, event_id, name, price_ngn, price_usd, price_gbp, perks_json, sort_order
		FROM event_ticket_tiers
		WHERE event_id = $1
		ORDER BY sort_order ASC`
	rows, err := r.pool.Query(ctx, query, eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	tiers := []TicketTier{}
	for rows.Next() {
		var t TicketTier
		var perksRaw []byte
		if err := rows.Scan(&t.ID, &t.EventID, &t.Name, &t.PriceNGN, &t.PriceUSD, &t.PriceGBP, &perksRaw, &t.SortOrder); err != nil {
			return nil, err
		}
		if len(perksRaw) > 0 {
			if err := json.Unmarshal(perksRaw, &t.Perks); err != nil {
				return nil, err
			}
		}
		tiers = append(tiers, t)
	}
	return tiers, rows.Err()
}

// FindTierByID fetches one ticket tier — used during checkout to re-verify
// the price server-side rather than trusting anything the client sent.
func (r *Repository) FindTierByID(ctx context.Context, id uuid.UUID) (*TicketTier, error) {
	query := `
		SELECT id, event_id, name, price_ngn, price_usd, price_gbp, perks_json, sort_order
		FROM event_ticket_tiers WHERE id = $1`
	var t TicketTier
	var perksRaw []byte
	err := r.pool.QueryRow(ctx, query, id).Scan(&t.ID, &t.EventID, &t.Name, &t.PriceNGN, &t.PriceUSD, &t.PriceGBP, &perksRaw, &t.SortOrder)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if len(perksRaw) > 0 {
		if err := json.Unmarshal(perksRaw, &t.Perks); err != nil {
			return nil, err
		}
	}
	return &t, nil
}

// AddTier inserts a new ticket tier for an event (creator studio action).
func (r *Repository) AddTier(ctx context.Context, eventID uuid.UUID, name string, priceNGN, priceUSD, priceGBP, sortOrder int) (uuid.UUID, error) {
	var id uuid.UUID
	query := `
		INSERT INTO event_ticket_tiers (event_id, name, price_ngn, price_usd, price_gbp, sort_order)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id`
	err := r.pool.QueryRow(ctx, query, eventID, name, priceNGN, priceUSD, priceGBP, sortOrder).Scan(&id)
	return id, err
}

// ListForUser returns the events a user holds a pass for — backs GET /me/events.
func (r *Repository) ListForUser(ctx context.Context, userID uuid.UUID) ([]Event, error) {
	query := `
		SELECT ` + eventColumnsPrefixed + `
		FROM events e
		JOIN event_passes ep ON ep.event_id = e.id
		WHERE ep.user_id = $1
		ORDER BY e.starts_at DESC`
	rows, err := r.pool.Query(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	events := []Event{}
	for rows.Next() {
		e, err := r.scanEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, *e)
	}
	return events, rows.Err()
}

// JoinWaitlist adds a user to an event's waiting list and bumps the
// denormalized waitlist_count (used for home-ranking) in the same transaction.
func (r *Repository) JoinWaitlist(ctx context.Context, eventID, userID uuid.UUID) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `INSERT INTO event_waitlists (event_id, user_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, eventID, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return tx.Commit(ctx) // already on the waitlist — not an error, just a no-op
	}
	if _, err := tx.Exec(ctx, `UPDATE events SET waitlist_count = waitlist_count + 1 WHERE id = $1`, eventID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// LeaveWaitlist removes a user from an event's waiting list and decrements the counter.
func (r *Repository) LeaveWaitlist(ctx context.Context, eventID, userID uuid.UUID) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `DELETE FROM event_waitlists WHERE event_id = $1 AND user_id = $2`, eventID, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `UPDATE events SET waitlist_count = GREATEST(waitlist_count - 1, 0) WHERE id = $1`, eventID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// HasPass checks whether a user already holds a pass for this event —
// used to block duplicate purchases (events.event_passes has a UNIQUE
// (user_id, event_id) constraint too, this just gives a clean 409 first).
func (r *Repository) HasPass(ctx context.Context, userID, eventID uuid.UUID) (bool, error) {
	var exists bool
	query := `SELECT EXISTS(SELECT 1 FROM event_passes WHERE user_id = $1 AND event_id = $2)`
	err := r.pool.QueryRow(ctx, query, userID, eventID).Scan(&exists)
	return exists, err
}

// GrantPass inserts the event_passes row that actually grants stream access.
// Called only after a transaction has succeeded.
func (r *Repository) GrantPass(ctx context.Context, userID, eventID, tierID, transactionID uuid.UUID) error {
	query := `
		INSERT INTO event_passes (user_id, event_id, tier_id, transaction_id)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (user_id, event_id) DO NOTHING`
	_, err := r.pool.Exec(ctx, query, userID, eventID, tierID, transactionID)
	return err
}

const eventColumnsPrefixed = `
	e.id, e.creator_id, e.slug, e.title, e.description, e.category, e.venue, e.poster_url,
	e.trailer_url, e.status, e.starts_at, e.ends_at, e.replay_expires_at, e.allow_gifts,
	e.is_featured, e.waitlist_count, e.created_at, e.updated_at`

func (r *Repository) scanEventWithHost(row pgx.Row) (*Event, error) {
	var e Event
	err := row.Scan(
		&e.ID, &e.CreatorID, &e.Slug, &e.Title, &e.Description, &e.Category, &e.Venue, &e.PosterURL,
		&e.TrailerURL, &e.Status, &e.StartsAt, &e.EndsAt, &e.ReplayExpiresAt, &e.AllowGifts,
		&e.IsFeatured, &e.WaitlistCount, &e.CreatedAt, &e.UpdatedAt,
		&e.HostName, &e.HostHandle, &e.HostAvatar,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err == nil {
		r.resolveImages(&e)
	}
	return &e, err
}

// HostFor fills an event's host identity (stage name preferred).
func (r *Repository) HostFor(ctx context.Context, e *Event) {
	_ = r.pool.QueryRow(ctx, `
		SELECT COALESCE(cp.stage_name, u.full_name, ''), COALESCE(u.handle, ''), u.avatar_url
		FROM users u LEFT JOIN creator_profiles cp ON cp.user_id = u.id
		WHERE u.id = $1`, e.CreatorID).Scan(&e.HostName, &e.HostHandle, &e.HostAvatar)
	e.HostAvatar = r.imageURL(e.HostAvatar)
}

// DetailExtras is the per-caller/event detail add-ons: the event's room
// (live preferred), waitlist membership and pass ownership.
type DetailExtras struct {
	RoomID  *uuid.UUID
	Joined  bool
	HasPass bool
}

func (r *Repository) DetailExtras(ctx context.Context, eventID uuid.UUID, viewerID *uuid.UUID) (*DetailExtras, error) {
	var x DetailExtras
	err := r.pool.QueryRow(ctx, `
		SELECT
			(SELECT lr.id FROM live_rooms lr WHERE lr.event_id = $1
			 ORDER BY (lr.status = 'live') DESC, lr.created_at DESC LIMIT 1),
			($2::uuid IS NOT NULL AND EXISTS (
				SELECT 1 FROM event_waitlists w WHERE w.event_id = $1 AND w.user_id = $2)),
			($2::uuid IS NOT NULL AND EXISTS (
				SELECT 1 FROM event_passes p WHERE p.event_id = $1 AND p.user_id = $2))`,
		eventID, viewerID).Scan(&x.RoomID, &x.Joined, &x.HasPass)
	return &x, err
}

// ReplayView is one ended event with a watchable replay (GET /replays).
type ReplayView struct {
	EventSummary
	RoomID          *uuid.UUID `json:"room_id"`
	ReplayExpiresAt *time.Time `json:"replay_expires_at,omitempty"`
}

// ListReplays returns ended/replay_available events still inside their
// replay window that have a room with a recording or playback URL.
func (r *Repository) ListReplays(ctx context.Context, limit int) ([]ReplayView, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+eventColumnsPrefixed+`,
			COALESCE(cp.stage_name, u.full_name, ''), COALESCE(u.handle, ''), u.avatar_url,
			(SELECT lr.id FROM live_rooms lr WHERE lr.event_id = e.id
			 ORDER BY lr.created_at DESC LIMIT 1)
		FROM events e
		JOIN users u ON u.id = e.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = e.creator_id
		WHERE e.status IN ('ended', 'replay_available')
		  AND (e.replay_expires_at IS NULL OR e.replay_expires_at > now())
		  AND EXISTS (
			SELECT 1 FROM live_rooms lr
			LEFT JOIN media_assets m ON m.id = lr.recording_asset_id
			WHERE lr.event_id = e.id
			  AND (m.hls_master_url IS NOT NULL OR lr.playback_hls_url IS NOT NULL))
		ORDER BY e.starts_at DESC
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	replays := []ReplayView{}
	for rows.Next() {
		var e Event
		var roomID *uuid.UUID
		if err := rows.Scan(
			&e.ID, &e.CreatorID, &e.Slug, &e.Title, &e.Description, &e.Category, &e.Venue, &e.PosterURL,
			&e.TrailerURL, &e.Status, &e.StartsAt, &e.EndsAt, &e.ReplayExpiresAt, &e.AllowGifts,
			&e.IsFeatured, &e.WaitlistCount, &e.CreatedAt, &e.UpdatedAt,
			&e.HostName, &e.HostHandle, &e.HostAvatar, &roomID,
		); err != nil {
			return nil, err
		}
		r.resolveImages(&e)
		replays = append(replays, ReplayView{EventSummary: e.ToSummary(), RoomID: roomID, ReplayExpiresAt: e.ReplayExpiresAt})
	}
	return replays, rows.Err()
}

// ListAll is the admin event list: every status, newest first, with host.
func (r *Repository) ListAll(ctx context.Context, limit int) ([]Event, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+eventColumnsPrefixed+`,
			COALESCE(cp.stage_name, u.full_name, ''), COALESCE(u.handle, ''), u.avatar_url
		FROM events e
		JOIN users u ON u.id = e.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = e.creator_id
		ORDER BY e.created_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []Event{}
	for rows.Next() {
		e, err := r.scanEventWithHost(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, *e)
	}
	return events, rows.Err()
}

// ListByCreator returns the creator's own events, every status (studio).
func (r *Repository) ListByCreator(ctx context.Context, creatorID uuid.UUID, limit int) ([]Event, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+eventColumns+` FROM events
		WHERE creator_id = $1 ORDER BY starts_at DESC LIMIT $2`, creatorID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []Event{}
	for rows.Next() {
		e, err := r.scanEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, *e)
	}
	return events, rows.Err()
}

// UpcomingForCreator is the creator's next scheduled/live event, if any
// (artist page). ErrNotFound when there is none.
func (r *Repository) UpcomingForCreator(ctx context.Context, creatorID uuid.UUID) (*Event, error) {
	return r.scanEventWithHost(r.pool.QueryRow(ctx, `
		SELECT `+eventColumnsPrefixed+`,
			COALESCE(cp.stage_name, u.full_name, ''), COALESCE(u.handle, ''), u.avatar_url
		FROM events e
		JOIN users u ON u.id = e.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = e.creator_id
		WHERE e.creator_id = $1 AND e.status IN ('scheduled', 'starting_soon', 'live')
		ORDER BY e.starts_at ASC LIMIT 1`, creatorID))
}

// CreateFull is Create with the studio form's starts_at/poster/trailer.
// A nil startsAt defaults to now (draft); status stays 'draft' unless a
// valid scheduled-ish status is passed by the handler.
func (r *Repository) CreateFull(ctx context.Context, creatorID uuid.UUID, slug, title, category, status string, description, venue, posterURL, trailerURL *string, startsAt *time.Time) (*Event, error) {
	if status == "" {
		status = StatusDraft
	}
	query := `
		INSERT INTO events (creator_id, slug, title, description, category, venue,
			poster_url, trailer_url, status, starts_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, COALESCE($10, now()))
		RETURNING ` + eventColumns
	return r.scanEvent(r.pool.QueryRow(ctx, query, creatorID, slug, title, description, category, venue, posterURL, trailerURL, status, startsAt))
}

// EventPatch carries the optional studio edits; nil means "leave as is".
type EventPatch struct {
	Title       *string
	Description *string
	Category    *string
	Venue       *string
	PosterURL   *string
	TrailerURL  *string
	Status      *string
	StartsAt    *time.Time
	EndsAt      *time.Time
	AllowGifts  *bool
	IsFeatured  *bool
}

// UpdateOwned applies a patch to the creator's own event. ErrNotFound when
// the event does not exist or belongs to someone else.
func (r *Repository) UpdateOwned(ctx context.Context, creatorID, eventID uuid.UUID, p EventPatch) (*Event, error) {
	e, err := r.scanEvent(r.pool.QueryRow(ctx, `
		UPDATE events SET
			title = COALESCE($3, title),
			description = COALESCE($4, description),
			category = COALESCE($5, category),
			venue = COALESCE($6, venue),
			poster_url = COALESCE($7, poster_url),
			trailer_url = COALESCE($8, trailer_url),
			status = COALESCE($9, status),
			starts_at = COALESCE($10, starts_at),
			ends_at = COALESCE($11, ends_at),
			allow_gifts = COALESCE($12, allow_gifts),
			is_featured = COALESCE($13, is_featured),
			updated_at = now()
		WHERE id = $1 AND creator_id = $2
		RETURNING `+eventColumns,
		eventID, creatorID, p.Title, p.Description, p.Category, p.Venue,
		p.PosterURL, p.TrailerURL, p.Status, p.StartsAt, p.EndsAt, p.AllowGifts, p.IsFeatured))
	if err != nil {
		return nil, err
	}
	r.HostFor(ctx, e)
	return e, nil
}

// DeleteOwned deletes the creator's own event. It fails (FK) when passes
// were sold — the handler turns that into a 409 rather than orphaning buyers.
func (r *Repository) DeleteOwned(ctx context.Context, creatorID, eventID uuid.UUID) error {
	tag, err := r.pool.Exec(ctx, `DELETE FROM events WHERE id = $1 AND creator_id = $2`, eventID, creatorID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
