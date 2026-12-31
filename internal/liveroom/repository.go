package liveroom

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"naija-stream-auth/internal/storage"
)

var ErrNotFound = errors.New("liveroom: not found")

type Repository struct {
	pool *pgxpool.Pool
	// Storage resolves image object keys into display URLs.
	// Nil-safe filtering still applies. Wired in main.go.
	Storage *storage.Client
}

func (r *Repository) imageURL(stored *string) *string {
	if r == nil {
		var client *storage.Client
		return client.ResolveImageURL(stored)
	}
	return r.Storage.ResolveImageURL(stored)
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

const roomColumns = `
	id, creator_id, event_id, title, category, audience, status, allow_gifts,
	stage_goal_coins, stage_raised_coins, viewer_count, peak_viewer_count,
	like_count, playback_hls_url, started_at, ended_at, created_at`

func scanRoom(row pgx.Row) (*LiveRoom, error) {
	var rm LiveRoom
	err := row.Scan(
		&rm.ID, &rm.CreatorID, &rm.EventID, &rm.Title, &rm.Category, &rm.Audience, &rm.Status, &rm.AllowGifts,
		&rm.StageGoalCoins, &rm.StageRaisedCoins, &rm.ViewerCount, &rm.PeakViewerCount,
		&rm.LikeCount, &rm.PlaybackHLSURL, &rm.StartedAt, &rm.EndedAt, &rm.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &rm, err
}

// Create starts a new room in 'offline' status — call GoLive to actually start streaming.
// eventID is nil for a spontaneous creator live not tied to a ticketed event.
func (r *Repository) Create(ctx context.Context, creatorID uuid.UUID, eventID *uuid.UUID, title, category, audience string) (*LiveRoom, error) {
	return r.CreateWithOptions(ctx, creatorID, eventID, title, category, audience, RoomOptions{})
}

// RoomOptions are the Go Live Setup interaction rules + cover. Nil
// booleans mean "not sent" and keep the schema default (allowed).
type RoomOptions struct {
	AllowGifts    *bool
	AllowComments *bool
	AllowShares   *bool
	CoverURL      string
}

// CreateWithOptions is Create plus the setup toggles/cover. Before
// migration 015 (no cover_url/allow_shares columns) it retries
// without those two so go-live never breaks on an unmigrated schema;
// gifts/comments columns exist since 001/008.
func (r *Repository) CreateWithOptions(ctx context.Context, creatorID uuid.UUID, eventID *uuid.UUID, title, category, audience string, opts RoomOptions) (*LiveRoom, error) {
	allow := func(v *bool) bool { return v == nil || *v }
	var cover *string
	if opts.CoverURL != "" {
		cover = &opts.CoverURL
	}
	query := `
		INSERT INTO live_rooms (creator_id, event_id, title, category, audience, status,
			allow_gifts, allow_comments, allow_shares, cover_url)
		VALUES ($1, $2, $3, $4, $5, 'offline', $6, $7, $8, $9)
		RETURNING ` + roomColumns
	room, err := scanRoom(r.pool.QueryRow(ctx, query, creatorID, eventID, title, category, audience,
		allow(opts.AllowGifts), allow(opts.AllowComments), allow(opts.AllowShares), cover))
	if err != nil {
		// Pre-015 schema: cover/shares cannot persist yet.
		query = `
			INSERT INTO live_rooms (creator_id, event_id, title, category, audience, status,
				allow_gifts, allow_comments)
			VALUES ($1, $2, $3, $4, $5, 'offline', $6, $7)
			RETURNING ` + roomColumns
		room, err = scanRoom(r.pool.QueryRow(ctx, query, creatorID, eventID, title, category, audience,
			allow(opts.AllowGifts), allow(opts.AllowComments)))
		if err != nil {
			return nil, err
		}
	}
	room.AllowComments = allow(opts.AllowComments)
	room.AllowShares = allow(opts.AllowShares)
	if cover != nil {
		room.CoverURL = r.imageURL(cover)
	}
	return room, nil
}

// FindByID fetches one room by primary key.
func (r *Repository) FindByID(ctx context.Context, id uuid.UUID) (*LiveRoom, error) {
	query := `SELECT ` + roomColumns + ` FROM live_rooms WHERE id = $1`
	return scanRoom(r.pool.QueryRow(ctx, query, id))
}

// FindLiveByEventID fetches the currently-live room tied to a ticketed
// event, if any — this is how the playback endpoint turns "this user has
// a pass for event X" into "here's the actual stream to show them".
func (r *Repository) FindLiveByEventID(ctx context.Context, eventID uuid.UUID) (*LiveRoom, error) {
	query := `
		SELECT ` + roomColumns + `
		FROM live_rooms
		WHERE event_id = $1 AND status = 'live'
		ORDER BY created_at DESC
		LIMIT 1`
	return scanRoom(r.pool.QueryRow(ctx, query, eventID))
}

// GoLive transitions a room to 'live' and stamps started_at, keeping
// any stored playback URL when none is supplied, and flips a tied
// event to live. (With MediaMTX the auth webhook normally does this
// when the encoder connects; this is the manual/legacy path.)
func (r *Repository) GoLive(ctx context.Context, id uuid.UUID, playbackHLSURL string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		UPDATE live_rooms
		SET status = 'live',
		    playback_hls_url = COALESCE(NULLIF($2, ''), playback_hls_url),
		    started_at = COALESCE(started_at, now())
		WHERE id = $1 AND status = 'offline'`, id, playbackHLSURL); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE events SET status = 'live', updated_at = now()
		WHERE id = (SELECT event_id FROM live_rooms WHERE id = $1)
		  AND status IN ('draft', 'scheduled', 'starting_soon')`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// End transitions a live (or still-offline, waiting-for-encoder) room
// to 'ended', stamps ended_at, zeroes viewers, and ends a tied live
// event. The recording webhook flips the event to replay_available
// once the replay file is in R2.
func (r *Repository) End(ctx context.Context, id uuid.UUID) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		UPDATE live_rooms
		SET status = 'ended', ended_at = now(), viewer_count = 0
		WHERE id = $1 AND status IN ('live', 'offline')`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE events SET status = 'ended', updated_at = now()
		WHERE id = (SELECT event_id FROM live_rooms WHERE id = $1)
		  AND status = 'live'`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Terminate is the admin console's forced shutdown — unlike End, it works
// regardless of current status (a room an admin needs to kill might be
// stuck in any state) and marks it 'terminated' rather than 'ended' so it's
// distinguishable in reporting as an intervention rather than a normal stop.
func (r *Repository) Terminate(ctx context.Context, id uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `UPDATE live_rooms SET status = 'terminated', ended_at = now() WHERE id = $1`, id)
	return err
}

// IncrementStageRaised adds to the room's running gift total — called
// whenever a gift lands (see internal/gift).
func (r *Repository) IncrementStageRaised(ctx context.Context, id uuid.UUID, amount int) error {
	query := `UPDATE live_rooms SET stage_raised_coins = stage_raised_coins + $2 WHERE id = $1`
	_, err := r.pool.Exec(ctx, query, id, amount)
	return err
}

// IncrementLikeCount bumps a room's like counter by 1 — used by the
// viewer-facing "like" endpoint during a live stream.
func (r *Repository) IncrementLikeCount(ctx context.Context, id uuid.UUID) (int64, error) {
	var count int64
	query := `UPDATE live_rooms SET like_count = like_count + 1 WHERE id = $1 RETURNING like_count`
	err := r.pool.QueryRow(ctx, query, id).Scan(&count)
	return count, err
}

// DeleteComment soft-deletes a chat message (sets deleted_at) — only the
// room's own creator (checked by the handler) should be able to do this.
func (r *Repository) DeleteComment(ctx context.Context, messageID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `UPDATE live_chat_messages SET deleted_at = now() WHERE id = $1`, messageID)
	return err
}

// RoomIDForMessage fetches which room a chat message belongs to, so the
// handler can verify the caller owns that room before deleting it.
func (r *Repository) RoomIDForMessage(ctx context.Context, messageID uuid.UUID) (uuid.UUID, error) {
	var roomID uuid.UUID
	err := r.pool.QueryRow(ctx, `SELECT room_id FROM live_chat_messages WHERE id = $1`, messageID).Scan(&roomID)
	return roomID, err
}

// ReplaySource is what the replay playback path needs: the recording
// asset's HLS URL if the stream was recorded into media_assets, else the
// room's own playback URL as a fallback.
type ReplaySource struct {
	RoomID          uuid.UUID
	PlaybackHLSURL  *string
	RecordingHLSURL *string
}

// FindReplayByEventID fetches the most recent room for an event plus its
// recording (live_rooms.recording_asset_id -> media_assets.hls_master_url).
// Unlike FindLiveByEventID it doesn't filter on status — the caller has
// already checked the event is in a replay state.
func (r *Repository) FindReplayByEventID(ctx context.Context, eventID uuid.UUID) (*ReplaySource, error) {
	query := `
		SELECT lr.id, lr.playback_hls_url, m.hls_master_url
		FROM live_rooms lr
		LEFT JOIN media_assets m ON m.id = lr.recording_asset_id
		WHERE lr.event_id = $1
		ORDER BY lr.created_at DESC
		LIMIT 1`
	var src ReplaySource
	err := r.pool.QueryRow(ctx, query, eventID).Scan(&src.RoomID, &src.PlaybackHLSURL, &src.RecordingHLSURL)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &src, err
}

// SetPlaybackURL stores the provider playback URL on a room without
// changing its status — used at setup time when Cloudflare creates the
// live input, before the creator actually starts pushing video.
func (r *Repository) SetPlaybackURL(ctx context.Context, id uuid.UUID, playbackHLSURL string) error {
	_, err := r.pool.Exec(ctx, `UPDATE live_rooms SET playback_hls_url = $2 WHERE id = $1`, id, playbackHLSURL)
	return err
}
