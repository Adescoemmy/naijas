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

// ListFilter narrows the public event list. The zero value is the
// home ranking (scheduled/starting-soon/live, waitlist first).
type ListFilter struct {
	Statuses []string   // empty = scheduled, starting_soon, live
	From     *time.Time // starts_at >= From
	To       *time.Time // starts_at < To
	Sort     string     // "waitlist_desc" (default) or "starts_asc"
	Limit    int
}

// ListUpcoming returns scheduled/live/starting-soon events, newest waitlist first
// (matches idx_events_waitlist_desc — this is the "home ranking" query).
func (r *Repository) ListUpcoming(ctx context.Context, limit int) ([]Event, error) {
	return r.ListEvents(ctx, nil, ListFilter{Limit: limit})
}

// ListEvents is the viewer-aware public list behind GET /events and
// GET /events/calendar: signed-in callers get joined/has_pass/
// bookmarked per row (the waitlist button's initial state), guests
// get false. Calendar callers pass From/To plus the ended statuses.
func (r *Repository) ListEvents(ctx context.Context, viewerID *uuid.UUID, f ListFilter) ([]Event, error) {
	statuses := f.Statuses
	if len(statuses) == 0 {
		statuses = []string{StatusScheduled, StatusStartingSoon, StatusLive}
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 500 {
		limit = 500
	}
	orderBy := `e.waitlist_count DESC, e.starts_at ASC`
	if f.Sort == "starts_asc" {
		orderBy = `e.starts_at ASC, e.waitlist_count DESC`
	}
	rows, err := r.pool.Query(ctx, `
		SELECT `+eventColumnsPrefixed+`, e.share_count,
			COALESCE(cp.stage_name, u.full_name, ''), COALESCE(u.handle, ''), u.avatar_url,
			`+liveViewerCount+viewerStateColumns("$5")+`
		FROM events e
		JOIN users u ON u.id = e.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = e.creator_id
		WHERE e.status = ANY($1)
		  AND ($2::timestamptz IS NULL OR e.starts_at >= $2)
		  AND ($3::timestamptz IS NULL OR e.starts_at < $3)
		ORDER BY `+orderBy+`
		LIMIT $4`, statuses, f.From, f.To, limit, viewerID)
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

// FindByIDOrSlug resolves an event reference that may be the UUID or
// the public slug (detail/waitlist/reactions/entitlement all accept
// either, since cards hold the id and URLs hold the slug).
func (r *Repository) FindByIDOrSlug(ctx context.Context, ref string) (*Event, error) {
	if id, err := uuid.Parse(ref); err == nil {
		if e, err := r.FindByID(ctx, id); err == nil {
			return e, nil
		}
	}
	return r.FindBySlug(ctx, ref)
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

// ListForUser returns the events a user holds a pass for OR is
// waitlisted on — backs GET /me/events. has_pass / waitlisted viewer
// flags distinguish the two so My Events can bucket them truthfully.
func (r *Repository) ListForUser(ctx context.Context, userID uuid.UUID) ([]Event, error) {
	query := `
		SELECT ` + eventColumnsPrefixed + `, e.share_count,
			COALESCE(cp.stage_name, u.full_name, ''), COALESCE(u.handle, ''), u.avatar_url,
			` + liveViewerCount + viewerStateColumns("$1") + `
		FROM events e
		JOIN users u ON u.id = e.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = e.creator_id
		WHERE EXISTS (SELECT 1 FROM event_passes ep WHERE ep.event_id = e.id AND ep.user_id = $1)
		   OR EXISTS (SELECT 1 FROM event_waitlists ew WHERE ew.event_id = e.id AND ew.user_id = $1)
		ORDER BY e.starts_at DESC`
	rows, err := r.pool.Query(ctx, query, userID)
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

// ListWaitlistedForUser returns the events the caller is waitlisted
// on (GET /me/waitlist), soonest first, with joined=true.
func (r *Repository) ListWaitlistedForUser(ctx context.Context, userID uuid.UUID) ([]Event, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+eventColumnsPrefixed+`, e.share_count,
			COALESCE(cp.stage_name, u.full_name, ''), COALESCE(u.handle, ''), u.avatar_url,
			`+liveViewerCount+viewerStateColumns("$1")+`
		FROM events e
		JOIN event_waitlists w ON w.event_id = e.id
		JOIN users u ON u.id = e.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = e.creator_id
		WHERE w.user_id = $1
		ORDER BY e.starts_at ASC`, userID)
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

// JoinWaitlist adds a user to an event's waiting list and bumps the
// denormalized waitlist_count (used for home-ranking) in the same transaction.
func (r *Repository) JoinWaitlist(ctx context.Context, eventID, userID uuid.UUID) (count int, err error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `INSERT INTO event_waitlists (event_id, user_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, eventID, userID)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `UPDATE events SET waitlist_count = waitlist_count + 1 WHERE id = $1`, eventID); err != nil {
			return 0, err
		}
	}
	// already on the waitlist is not an error — just answer the state
	if err := tx.QueryRow(ctx, `SELECT waitlist_count FROM events WHERE id = $1`, eventID).Scan(&count); err != nil {
		return 0, err
	}
	return count, tx.Commit(ctx)
}

// LeaveWaitlist removes a user from an event's waiting list and decrements the counter.
func (r *Repository) LeaveWaitlist(ctx context.Context, eventID, userID uuid.UUID) (count int, err error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `DELETE FROM event_waitlists WHERE event_id = $1 AND user_id = $2`, eventID, userID)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `UPDATE events SET waitlist_count = GREATEST(waitlist_count - 1, 0) WHERE id = $1`, eventID); err != nil {
			return 0, err
		}
	}
	if err := tx.QueryRow(ctx, `SELECT waitlist_count FROM events WHERE id = $1`, eventID).Scan(&count); err != nil {
		return 0, err
	}
	return count, tx.Commit(ctx)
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

// viewerStateColumns are the per-caller columns scanEventWithHost
// expects after the host/viewer columns; param is the viewer-id
// placeholder (NULL = guest, all false).
func viewerStateColumns(param string) string {
	return `,
		(` + param + `::uuid IS NOT NULL AND EXISTS (
			SELECT 1 FROM event_waitlists w WHERE w.event_id = e.id AND w.user_id = ` + param + `)),
		(` + param + `::uuid IS NOT NULL AND EXISTS (
			SELECT 1 FROM event_passes p WHERE p.event_id = e.id AND p.user_id = ` + param + `)),
		(` + param + `::uuid IS NOT NULL AND EXISTS (
			SELECT 1 FROM user_bookmarks bm
			WHERE bm.target_type = 'event' AND bm.target_id = e.id AND bm.user_id = ` + param + `))`
}

func (r *Repository) scanEventWithHost(row pgx.Row) (*Event, error) {
	var e Event
	err := row.Scan(
		&e.ID, &e.CreatorID, &e.Slug, &e.Title, &e.Description, &e.Category, &e.Venue, &e.PosterURL,
		&e.TrailerURL, &e.Status, &e.StartsAt, &e.EndsAt, &e.ReplayExpiresAt, &e.AllowGifts,
		&e.IsFeatured, &e.WaitlistCount, &e.CreatedAt, &e.UpdatedAt, &e.ShareCount,
		&e.HostName, &e.HostHandle, &e.HostAvatar, &e.ViewerCount,
		&e.Joined, &e.HasPass, &e.Bookmarked,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err == nil {
		r.resolveImages(&e)
	}
	return &e, err
}

// liveViewerCount is the extra SELECT column scanEventWithHost expects:
// current viewers of the event's live room, 0 when not live.
const liveViewerCount = `COALESCE((SELECT MAX(lr.viewer_count) FROM live_rooms lr
			WHERE lr.event_id = e.id AND lr.status = 'live'), 0)`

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
	RoomID     *uuid.UUID
	Joined     bool
	HasPass    bool
	Bookmarked bool
	// Entitled mirrors the stream playback gate (pass, active
	// subscription, creator, or free event); IsFree means the event
	// has no ticket tiers at all.
	Entitled bool
	IsFree   bool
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
				SELECT 1 FROM event_passes p WHERE p.event_id = $1 AND p.user_id = $2)),
			($2::uuid IS NOT NULL AND EXISTS (
				SELECT 1 FROM user_bookmarks bm
				WHERE bm.target_type = 'event' AND bm.target_id = $1 AND bm.user_id = $2)),
			NOT EXISTS (SELECT 1 FROM event_ticket_tiers t WHERE t.event_id = $1),
			(
				NOT EXISTS (SELECT 1 FROM event_ticket_tiers t WHERE t.event_id = $1)
				OR ($2::uuid IS NOT NULL AND (
					EXISTS (SELECT 1 FROM event_passes p WHERE p.event_id = $1 AND p.user_id = $2)
					OR EXISTS (SELECT 1 FROM events e WHERE e.id = $1 AND e.creator_id = $2)
					OR EXISTS (SELECT 1 FROM subscriptions s
						WHERE s.user_id = $2 AND s.status = 'active'
						  AND s.current_period_end > now())
				))
			)`,
		eventID, viewerID).Scan(&x.RoomID, &x.Joined, &x.HasPass, &x.Bookmarked, &x.IsFree, &x.Entitled)
	return &x, err
}

// ReplayView is one ended event with a watchable replay (GET /replays).
type ReplayView struct {
	EventSummary
	RoomID          *uuid.UUID `json:"room_id"`
	ReplayExpiresAt *time.Time `json:"replay_expires_at,omitempty"`
	// RecordingAssetID is the media_assets replay row behind the
	// room (like/download target), null when only an HLS URL exists.
	RecordingAssetID *uuid.UUID `json:"recording_asset_id"`
	AssetID          *uuid.UUID `json:"asset_id"`
	// Reaction state for the replay (filled by the handler).
	Reaction     string `json:"reaction"`
	Liked        bool   `json:"liked"`
	Disliked     bool   `json:"disliked"`
	Shared       bool   `json:"shared"`
	LikeCount    int64  `json:"like_count"`
	DislikeCount int64  `json:"dislike_count"`
}

// ListReplays returns ended/replay_available events still inside their
// replay window that have a room with a recording or playback URL.
func (r *Repository) ListReplays(ctx context.Context, viewerID *uuid.UUID, limit int) ([]ReplayView, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+eventColumnsPrefixed+`, e.share_count,
			COALESCE(cp.stage_name, u.full_name, ''), COALESCE(u.handle, ''), u.avatar_url,
			`+liveViewerCount+viewerStateColumns("$2")+`,
			(SELECT lr.id FROM live_rooms lr WHERE lr.event_id = e.id
			 ORDER BY lr.created_at DESC LIMIT 1),
			(SELECT lr.recording_asset_id FROM live_rooms lr WHERE lr.event_id = e.id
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
		LIMIT $1`, limit, viewerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	replays := []ReplayView{}
	for rows.Next() {
		var e Event
		var roomID, assetID *uuid.UUID
		if err := rows.Scan(
			&e.ID, &e.CreatorID, &e.Slug, &e.Title, &e.Description, &e.Category, &e.Venue, &e.PosterURL,
			&e.TrailerURL, &e.Status, &e.StartsAt, &e.EndsAt, &e.ReplayExpiresAt, &e.AllowGifts,
			&e.IsFeatured, &e.WaitlistCount, &e.CreatedAt, &e.UpdatedAt, &e.ShareCount,
			&e.HostName, &e.HostHandle, &e.HostAvatar, &e.ViewerCount,
			&e.Joined, &e.HasPass, &e.Bookmarked, &roomID, &assetID,
		); err != nil {
			return nil, err
		}
		r.resolveImages(&e)
		replays = append(replays, ReplayView{
			EventSummary: e.ToSummary(), RoomID: roomID, ReplayExpiresAt: e.ReplayExpiresAt,
			RecordingAssetID: assetID, AssetID: assetID,
		})
	}
	return replays, rows.Err()
}

// ListAll is the admin event list: every status, newest first, with host.
func (r *Repository) ListAll(ctx context.Context, limit int) ([]Event, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+eventColumnsPrefixed+`, e.share_count,
			COALESCE(cp.stage_name, u.full_name, ''), COALESCE(u.handle, ''), u.avatar_url,
			`+liveViewerCount+viewerStateColumns("$2")+`
		FROM events e
		JOIN users u ON u.id = e.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = e.creator_id
		ORDER BY e.created_at DESC LIMIT $1`, limit, nil)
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
		SELECT `+eventColumnsPrefixed+`, e.share_count,
			COALESCE(cp.stage_name, u.full_name, ''), COALESCE(u.handle, ''), u.avatar_url,
			`+liveViewerCount+viewerStateColumns("$2")+`
		FROM events e
		JOIN users u ON u.id = e.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = e.creator_id
		WHERE e.creator_id = $1 AND e.status IN ('scheduled', 'starting_soon', 'live')
		ORDER BY e.starts_at ASC LIMIT 1`, creatorID, nil))
}

// CreateFull is Create with the studio form's starts_at/poster/trailer.
// A nil startsAt defaults to now (draft); status stays 'draft' unless a
// valid scheduled-ish status is passed by the handler.
func (r *Repository) CreateFull(ctx context.Context, creatorID uuid.UUID, slug, title, category, status string, description, venue, posterURL, trailerURL *string, startsAt *time.Time) (*Event, error) {
	return r.CreateStudio(ctx, creatorID, slug, title, category, status, "", "", description, venue, posterURL, trailerURL, startsAt)
}

// CreateStudio is CreateFull plus launch_mode and the idempotency key
// (migration 010): a retry with the same client_request_id returns
// the event already created instead of a duplicate. The bool reports
// whether an existing event was returned.
func (r *Repository) CreateStudio(ctx context.Context, creatorID uuid.UUID, slug, title, category, status, launchMode, clientRequestID string, description, venue, posterURL, trailerURL *string, startsAt *time.Time) (*Event, error) {
	e, _, err := r.CreateStudioIdempotent(ctx, creatorID, slug, title, category, status, launchMode, clientRequestID, description, venue, posterURL, trailerURL, startsAt)
	return e, err
}

func (r *Repository) CreateStudioIdempotent(ctx context.Context, creatorID uuid.UUID, slug, title, category, status, launchMode, clientRequestID string, description, venue, posterURL, trailerURL *string, startsAt *time.Time) (*Event, bool, error) {
	if status == "" {
		status = StatusDraft
	}
	if clientRequestID != "" {
		if existing, err := r.findByClientRequest(ctx, creatorID, clientRequestID); err == nil {
			return existing, true, nil
		}
	}
	query := `
		INSERT INTO events (creator_id, slug, title, description, category, venue,
			poster_url, trailer_url, status, starts_at, launch_mode, client_request_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, COALESCE($10, now()),
			NULLIF($11,''), NULLIF($12,''))
		RETURNING ` + eventColumns
	e, err := r.scanEvent(r.pool.QueryRow(ctx, query, creatorID, slug, title, description, category, venue, posterURL, trailerURL, status, startsAt, launchMode, clientRequestID))
	if err == nil {
		e.LaunchMode = launchMode
		return e, false, nil
	}
	// Lost a race with the same idempotency key: return the winner.
	if clientRequestID != "" {
		if existing, findErr := r.findByClientRequest(ctx, creatorID, clientRequestID); findErr == nil {
			return existing, true, nil
		}
	}
	// Pre-migration-010 schema: original insert.
	e, err = r.scanEvent(r.pool.QueryRow(ctx, `
		INSERT INTO events (creator_id, slug, title, description, category, venue,
			poster_url, trailer_url, status, starts_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, COALESCE($10, now()))
		RETURNING `+eventColumns,
		creatorID, slug, title, description, category, venue, posterURL, trailerURL, status, startsAt))
	return e, false, err
}

func (r *Repository) findByClientRequest(ctx context.Context, creatorID uuid.UUID, clientRequestID string) (*Event, error) {
	e, err := r.scanEvent(r.pool.QueryRow(ctx,
		`SELECT `+eventColumns+` FROM events WHERE creator_id = $1 AND client_request_id = $2`,
		creatorID, clientRequestID))
	if err != nil {
		return nil, err
	}
	var launchMode *string
	_ = r.pool.QueryRow(ctx,
		`SELECT launch_mode FROM events WHERE id = $1`, e.ID).Scan(&launchMode)
	if launchMode != nil {
		e.LaunchMode = *launchMode
	}
	return e, nil
}

// RoomIDsByEvent maps event id -> its live room id (live room first,
// else most recent) for the studio Overview "Open Studio" action.
func (r *Repository) RoomIDsByEvent(ctx context.Context, eventIDs []uuid.UUID) map[uuid.UUID]uuid.UUID {
	out := map[uuid.UUID]uuid.UUID{}
	if len(eventIDs) == 0 {
		return out
	}
	rows, err := r.pool.Query(ctx, `
		SELECT DISTINCT ON (event_id) event_id, id FROM live_rooms
		WHERE event_id = ANY($1)
		ORDER BY event_id, (status = 'live') DESC, created_at DESC`, eventIDs)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var eventID, roomID uuid.UUID
		if err := rows.Scan(&eventID, &roomID); err == nil {
			out[eventID] = roomID
		}
	}
	return out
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
