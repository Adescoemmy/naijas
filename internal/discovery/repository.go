package discovery

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"naija-stream-auth/internal/storage"
)

var ErrNotFound = errors.New("discovery: not found")

type CreatorSummary struct {
	UserID        uuid.UUID `json:"user_id"`
	Handle        string    `json:"handle"`
	StageName     string    `json:"stage_name"`
	Category      string    `json:"category"`
	AvatarURL     *string   `json:"avatar_url,omitempty"`
	VerifiedBadge bool      `json:"verified_badge"`
	FollowerCount int       `json:"follower_count"`
	BannerURL     *string   `json:"banner_url,omitempty"`
	// IsLive: the creator has a public live room right now.
	IsLive bool `json:"is_live"`
	// Followed is whether the (OptionalAuth) caller follows this creator;
	// false for guests and where the viewer is unknown (search/home).
	Followed bool `json:"followed"`

	// Kind is 'artist' when the creator has published tracks/albums,
	// else 'creator' — derived from real content, never the category
	// label alone (a comedy creator in a music category stays creator).
	Kind string `json:"kind"`
	// Activity is the designed card line: streaming now / latest
	// single / new album / upcoming event, empty when none exists.
	Activity   string     `json:"activity,omitempty"`
	LiveRoomID *uuid.UUID `json:"live_room_id"`
	Rank       float64    `json:"rank,omitempty"` // search relevance; 0 outside search
}

// CreatorDetail is GET /creators/{handle}: the profile fields plus the
// content sections the creator profile page renders (see
// creator_detail.go). The section fields are additive — the original
// top-level profile fields keep their names and shapes.
type CreatorDetail struct {
	CreatorSummary
	Bio *string `json:"bio,omitempty"`
	// Followed is whether the (OptionalAuth) caller follows this creator.
	Followed bool `json:"followed"`
	// FollowingCount is how many creators this creator follows
	// (creator_follows rows where they are the follower).
	FollowingCount int `json:"following_count"`
	// LiveRoomID (embedded CreatorSummary) points at the creator's
	// current public live room; null when they are not live.
	Stats CreatorStats `json:"stats"`
	// Content sections; always JSON arrays ([] when empty, never null).
	Events     []CreatorEventSummary `json:"events"`
	Broadcasts []CreatorBroadcast    `json:"broadcasts"`
	// LiveRooms is an alias of Broadcasts (same rooms, same order) for
	// clients that name the section after the live_rooms table.
	LiveRooms []CreatorBroadcast    `json:"live_rooms"`
	Tracks    []CreatorMediaSummary `json:"tracks"`
	Albums    []CreatorAlbumSummary `json:"albums"`
	Videos    []CreatorMediaSummary `json:"videos"`
	// Posts is the creator's forum_posts (Posts & Blog tab); empty
	// when they have not posted — never sample posts.
	Posts             []CreatorPost    `json:"posts"`
	SuggestedCreators []CreatorSummary `json:"suggested_creators"`
}

type ChartEntry struct {
	ID    uuid.UUID `json:"id"`
	Title string    `json:"title"`
	Score int64     `json:"score"`
	Rank  float64   `json:"rank,omitempty"` // search relevance; 0 outside search
}

type WeeklyCharts struct {
	TopMusic            []ChartEntry `json:"top_nigerian_music"`
	TopStreamedVideos   []ChartEntry `json:"top_streamed_videos"`
	TopDownloaded       []ChartEntry `json:"top_downloaded"`
	TopUpcomingWaitlist []ChartEntry `json:"top_upcoming_waitlist"`
}

type SearchResults struct {
	Events   []ChartEntry     `json:"events"`
	Creators []CreatorSummary `json:"creators"`
	Media    []ChartEntry     `json:"media"`
}

type Repository struct {
	pool *pgxpool.Pool
	// Storage resolves avatar/banner/poster/cover object keys into
	// display URLs. Nil-safe filtering still applies. Wired in main.go.
	Storage *storage.Client
}

func (r *Repository) imageURL(stored *string) *string {
	if r == nil {
		var client *storage.Client
		return client.ResolveImageURL(stored)
	}
	return r.Storage.ResolveImageURL(stored)
}

// imageWithKey resolves a cover that may keep its upload key in a
// separate column (media_assets/albums cover_object_key).
func (r *Repository) imageWithKey(stored, objectKey *string) *string {
	if r == nil {
		var client *storage.Client
		return client.ResolveImage(stored, objectKey)
	}
	return r.Storage.ResolveImage(stored, objectKey)
}

func (r *Repository) resolveCreator(c *CreatorSummary) {
	c.AvatarURL = r.imageURL(c.AvatarURL)
	c.BannerURL = r.imageURL(c.BannerURL)
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

const creatorColumns = `u.id, u.handle, cp.stage_name, cp.category, u.avatar_url, cp.verified_badge, cp.follower_count, cp.banner_url,
	EXISTS (SELECT 1 FROM live_rooms lr WHERE lr.creator_id = u.id AND lr.status = 'live' AND lr.audience = 'public'),
	CASE WHEN EXISTS (SELECT 1 FROM media_assets ma WHERE ma.creator_id = u.id AND ma.media_type = 'track' AND ma.transcode_status = 'published')
		OR EXISTS (SELECT 1 FROM albums al WHERE al.creator_id = u.id) THEN 'artist' ELSE 'creator' END,
	COALESCE(
		(SELECT 'Streaming now: ' || lr.title FROM live_rooms lr WHERE lr.creator_id = u.id AND lr.status = 'live' AND lr.audience = 'public' ORDER BY lr.created_at DESC LIMIT 1),
		(SELECT 'Latest single: ' || ma.title FROM media_assets ma WHERE ma.creator_id = u.id AND ma.media_type = 'track' AND ma.transcode_status = 'published' ORDER BY ma.created_at DESC LIMIT 1),
		(SELECT 'New album: ' || al.title FROM albums al WHERE al.creator_id = u.id ORDER BY al.created_at DESC LIMIT 1),
		(SELECT 'Upcoming event: ' || e.title FROM events e WHERE e.creator_id = u.id AND e.status IN ('scheduled','starting_soon') AND e.starts_at > now() ORDER BY e.starts_at ASC LIMIT 1),
		''),
	(SELECT lr.id FROM live_rooms lr WHERE lr.creator_id = u.id AND lr.status = 'live' AND lr.audience = 'public' ORDER BY lr.created_at DESC LIMIT 1)`

// ListCreators returns approved creators, most-followed first.
func (r *Repository) ListCreators(ctx context.Context, limit int) ([]CreatorSummary, error) {
	return r.ListCreatorsForViewer(ctx, nil, limit)
}

// ListCreatorsForViewer is ListCreators with each row's followed flag
// answered for the signed-in caller (nil viewer = guest, all false),
// so the creator directory hydrates Follow/Following on first paint.
func (r *Repository) ListCreatorsForViewer(ctx context.Context, viewerID *uuid.UUID, limit int) ([]CreatorSummary, error) {
	query := `
		SELECT ` + creatorColumns + `,
			($2::uuid IS NOT NULL AND EXISTS (
				SELECT 1 FROM creator_follows cf
				WHERE cf.creator_id = u.id AND cf.follower_id = $2))
		FROM creator_profiles cp JOIN users u ON u.id = cp.user_id
		WHERE cp.kyc_status = 'approved'
		ORDER BY cp.follower_count DESC LIMIT $1`
	rows, err := r.pool.Query(ctx, query, limit, viewerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	creators := []CreatorSummary{}
	for rows.Next() {
		var c CreatorSummary
		if err := rows.Scan(&c.UserID, &c.Handle, &c.StageName, &c.Category, &c.AvatarURL, &c.VerifiedBadge, &c.FollowerCount, &c.BannerURL, &c.IsLive, &c.Kind, &c.Activity, &c.LiveRoomID, &c.Followed); err != nil {
			return nil, err
		}
		r.resolveCreator(&c)
		creators = append(creators, c)
	}
	return creators, rows.Err()
}

// FindCreatorByHandle returns one creator's fuller profile, including
// the content sections (events/broadcasts/tracks/albums/videos,
// suggested creators, stats, live state) loaded by loadCreatorSections.
// Followed is left false here; the handler fills it from the
// OptionalAuth caller, as before.
func (r *Repository) FindCreatorByHandle(ctx context.Context, handle string) (*CreatorDetail, error) {
	query := `
		SELECT ` + creatorColumns + `, cp.bio
		FROM creator_profiles cp JOIN users u ON u.id = cp.user_id
		WHERE u.handle = $1 AND cp.kyc_status = 'approved'`
	var c CreatorDetail
	err := r.pool.QueryRow(ctx, query, handle).Scan(
		&c.UserID, &c.Handle, &c.StageName, &c.Category, &c.AvatarURL, &c.VerifiedBadge, &c.FollowerCount,
		&c.BannerURL, &c.IsLive, &c.Kind, &c.Activity, &c.LiveRoomID, &c.Bio,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	r.resolveCreator(&c.CreatorSummary)
	c.ensureSections()
	if err := r.loadCreatorSections(ctx, &c); err != nil {
		return nil, err
	}
	c.ensureSections()
	return &c, nil
}

// Follow records a follow and bumps the creator's denormalized follower_count.
var ErrSelfFollow = errors.New("discovery: cannot follow yourself")

// ResolveCreatorRef turns a creator id or handle into the user id
// (the live viewer and creator cards may hold either).
func (r *Repository) ResolveCreatorRef(ctx context.Context, ref string) (uuid.UUID, error) {
	var id uuid.UUID
	err := r.pool.QueryRow(ctx, `
		SELECT id FROM users
		WHERE id::text = $1 OR lower(handle::text) = lower($1) LIMIT 1`, ref).Scan(&id)
	if err != nil {
		return uuid.Nil, ErrNotFound
	}
	return id, nil
}

func (r *Repository) Follow(ctx context.Context, followerID, creatorID uuid.UUID) (int64, error) {
	if followerID == creatorID {
		return 0, ErrSelfFollow
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `INSERT INTO creator_follows (follower_id, creator_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, followerID, creatorID)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `UPDATE creator_profiles SET follower_count = follower_count + 1 WHERE user_id = $1`, creatorID); err != nil {
			return 0, err
		}
	}
	var count int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM creator_follows WHERE creator_id = $1`, creatorID).Scan(&count); err != nil {
		return 0, err
	}
	return count, tx.Commit(ctx)
}

func (r *Repository) Unfollow(ctx context.Context, followerID, creatorID uuid.UUID) (int64, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `DELETE FROM creator_follows WHERE follower_id = $1 AND creator_id = $2`, followerID, creatorID)
	if err != nil {
		return 0, err
	}
	if tag.RowsAffected() > 0 {
		if _, err := tx.Exec(ctx, `UPDATE creator_profiles SET follower_count = GREATEST(follower_count - 1, 0) WHERE user_id = $1`, creatorID); err != nil {
			return 0, err
		}
	}
	var count int64
	if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM creator_follows WHERE creator_id = $1`, creatorID).Scan(&count); err != nil {
		return 0, err
	}
	return count, tx.Commit(ctx)
}

// WeeklyCharts returns the spec's 4 charts, top 10 each. Music and
// video charts order by the real counted play_count (POST
// /tracks/{id}/play, anti-spam windowed), downloads by
// download_count; ties break newest-first so the order is stable.
// Only published public/subscriber assets chart — unlisted content
// must not surface here (it previously could).
func (r *Repository) WeeklyCharts(ctx context.Context) (*WeeklyCharts, error) {
	music, err := r.topMedia(ctx, "track", "play_count")
	if err != nil {
		return nil, err
	}
	videos, err := r.topMedia(ctx, "video", "play_count")
	if err != nil {
		return nil, err
	}
	downloaded, err := r.topMediaAnyType(ctx, "download_count")
	if err != nil {
		return nil, err
	}
	waitlist, err := r.topWaitlistedEvents(ctx)
	if err != nil {
		return nil, err
	}
	return &WeeklyCharts{
		TopMusic:            music,
		TopStreamedVideos:   videos,
		TopDownloaded:       downloaded,
		TopUpcomingWaitlist: waitlist,
	}, nil
}

func (r *Repository) topMedia(ctx context.Context, mediaType, orderCol string) ([]ChartEntry, error) {
	query := `
		SELECT id, title, ` + orderCol + `
		FROM media_assets
		WHERE media_type = $1 AND transcode_status = 'published'
		  AND visibility IN ('public', 'subscribers')
		ORDER BY ` + orderCol + ` DESC, created_at DESC LIMIT 10`
	return r.scanChartEntries(ctx, query, mediaType)
}

func (r *Repository) topMediaAnyType(ctx context.Context, orderCol string) ([]ChartEntry, error) {
	query := `
		SELECT id, title, ` + orderCol + `
		FROM media_assets
		WHERE transcode_status = 'published'
		  AND visibility IN ('public', 'subscribers')
		ORDER BY ` + orderCol + ` DESC, created_at DESC LIMIT 10`
	return r.scanChartEntries(ctx, query)
}

func (r *Repository) topWaitlistedEvents(ctx context.Context) ([]ChartEntry, error) {
	query := `
		SELECT id, title, waitlist_count
		FROM events
		WHERE status IN ('scheduled', 'starting_soon')
		ORDER BY waitlist_count DESC LIMIT 10`
	return r.scanChartEntries(ctx, query)
}

func (r *Repository) scanChartEntries(ctx context.Context, query string, args ...interface{}) ([]ChartEntry, error) {
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	entries := []ChartEntry{}
	for rows.Next() {
		var e ChartEntry
		if err := rows.Scan(&e.ID, &e.Title, &e.Score); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// escapeLike neutralises LIKE wildcards in user input so searching for
// "100%" doesn't quietly become a match-everything pattern.
func escapeLike(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}

// Search ranks with Postgres full-text search (ts_rank over the title /
// stage name) and keeps an ILIKE fallback in the same query, OR-ed in:
// FTS alone misses partial words ("afro" for "Afrobeats"), ILIKE alone
// has no notion of relevance. Rank decides the order; the ILIKE-only
// matches simply rank at (or near) zero and fall to the bottom.
func (r *Repository) Search(ctx context.Context, q string) (*SearchResults, error) {
	like := escapeLike(q)
	results := &SearchResults{
		Events:   []ChartEntry{},
		Creators: []CreatorSummary{},
		Media:    []ChartEntry{},
	}

	// $1 is the raw query for plainto_tsquery, $2 the ILIKE pattern.
	eventRows, err := r.pool.Query(ctx, `
		SELECT id, title,
		       ts_rank(to_tsvector('english', title), plainto_tsquery('english', $1)) AS rank
		FROM events
		WHERE to_tsvector('english', title) @@ plainto_tsquery('english', $1)
		   OR title ILIKE $2 ESCAPE '\'
		ORDER BY rank DESC, starts_at ASC
		LIMIT 10`, q, like)
	if err != nil {
		return nil, err
	}
	for eventRows.Next() {
		var e ChartEntry
		if err := eventRows.Scan(&e.ID, &e.Title, &e.Rank); err != nil {
			eventRows.Close()
			return nil, err
		}
		results.Events = append(results.Events, e)
	}
	eventRows.Close()
	if err := eventRows.Err(); err != nil {
		return nil, err
	}

	creatorRows, err := r.pool.Query(ctx, `
		SELECT `+creatorColumns+`,
		       ts_rank(to_tsvector('english', cp.stage_name || ' ' || u.handle),
		               plainto_tsquery('english', $1)) AS rank
		FROM creator_profiles cp JOIN users u ON u.id = cp.user_id
		WHERE cp.kyc_status = 'approved'
		  AND (to_tsvector('english', cp.stage_name || ' ' || u.handle) @@ plainto_tsquery('english', $1)
		       OR cp.stage_name ILIKE $2 ESCAPE '\' OR u.handle ILIKE $2 ESCAPE '\')
		ORDER BY rank DESC, cp.follower_count DESC
		LIMIT 10`, q, like)
	if err != nil {
		return nil, err
	}
	for creatorRows.Next() {
		var c CreatorSummary
		if err := creatorRows.Scan(&c.UserID, &c.Handle, &c.StageName, &c.Category, &c.AvatarURL, &c.VerifiedBadge, &c.FollowerCount, &c.BannerURL, &c.IsLive, &c.Kind, &c.Activity, &c.LiveRoomID, &c.Rank); err != nil {
			creatorRows.Close()
			return nil, err
		}
		r.resolveCreator(&c)
		results.Creators = append(results.Creators, c)
	}
	creatorRows.Close()
	if err := creatorRows.Err(); err != nil {
		return nil, err
	}

	mediaRows, err := r.pool.Query(ctx, `
		SELECT id, title, play_count,
		       ts_rank(to_tsvector('english', title), plainto_tsquery('english', $1)) AS rank
		FROM media_assets
		WHERE transcode_status = 'published'
		  AND visibility IN ('public', 'subscribers')
		  AND (to_tsvector('english', title) @@ plainto_tsquery('english', $1)
		       OR title ILIKE $2 ESCAPE '\')
		ORDER BY rank DESC, play_count DESC
		LIMIT 10`, q, like)
	if err != nil {
		return nil, err
	}
	for mediaRows.Next() {
		var m ChartEntry
		if err := mediaRows.Scan(&m.ID, &m.Title, &m.Score, &m.Rank); err != nil {
			mediaRows.Close()
			return nil, err
		}
		results.Media = append(results.Media, m)
	}
	mediaRows.Close()
	if err := mediaRows.Err(); err != nil {
		return nil, err
	}

	return results, nil
}

// IncrementShareCount bumps share_count for any shareable entity
// (columns added in migrations/002_completion.sql).
func (r *Repository) IncrementShareCount(ctx context.Context, entityType string, id uuid.UUID) error {
	_, err := r.Share(ctx, uuid.Nil, entityType, id)
	return err
}

// Share bumps an entity's share_count and returns the new total.
// Event shares are recorded per user (event_shares, migration 008)
// so the share button state and the count stay in sync: a repeat
// share by the same viewer returns the count without moving it.
// ErrNotFound when the entity does not exist.
func (r *Repository) Share(ctx context.Context, userID uuid.UUID, entityType string, id uuid.UUID) (int64, error) {
	tables := map[string]string{
		"event": "events", "live_room": "live_rooms",
		"media_asset": "media_assets", "forum_post": "forum_posts",
	}
	table, ok := tables[entityType]
	if !ok {
		return 0, ErrNotFound
	}
	if entityType == "event" && userID != uuid.Nil {
		tag, err := r.pool.Exec(ctx, `
			INSERT INTO event_shares (user_id, event_id) VALUES ($1, $2)
			ON CONFLICT DO NOTHING`, userID, id)
		if err == nil && tag.RowsAffected() == 0 {
			// Already shared by this viewer: answer the count as-is.
			var count int64
			err = r.pool.QueryRow(ctx,
				`SELECT share_count FROM events WHERE id = $1`, id).Scan(&count)
			if err != nil {
				return 0, ErrNotFound
			}
			return count, nil
		}
		// Pre-008 (no event_shares) or first share: fall through to
		// the counter bump below.
	}
	var count int64
	err := r.pool.QueryRow(ctx,
		"UPDATE "+table+" SET share_count = share_count + 1 WHERE id = $1 RETURNING share_count",
		id).Scan(&count)
	if err != nil {
		return 0, ErrNotFound
	}
	return count, nil
}

// IsFollowing reports whether follower follows creator (creator_follows).
func (r *Repository) IsFollowing(ctx context.Context, followerID, creatorID uuid.UUID) bool {
	var exists bool
	_ = r.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM creator_follows WHERE follower_id = $1 AND creator_id = $2)`,
		followerID, creatorID).Scan(&exists)
	return exists
}

// ListFollowing returns the approved creators the caller follows
// (creator_follows), most-followed first — GET /me/following, the
// library "followed creators" source.
func (r *Repository) ListFollowing(ctx context.Context, followerID uuid.UUID) ([]CreatorSummary, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+creatorColumns+`
		FROM creator_follows cf
		JOIN creator_profiles cp ON cp.user_id = cf.creator_id
		JOIN users u ON u.id = cp.user_id
		WHERE cf.follower_id = $1 AND cp.kyc_status = 'approved'
		ORDER BY cp.follower_count DESC LIMIT 100`, followerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	creators := []CreatorSummary{}
	for rows.Next() {
		var c CreatorSummary
		if err := rows.Scan(&c.UserID, &c.Handle, &c.StageName, &c.Category, &c.AvatarURL, &c.VerifiedBadge, &c.FollowerCount, &c.BannerURL, &c.IsLive, &c.Kind, &c.Activity, &c.LiveRoomID); err != nil {
			return nil, err
		}
		r.resolveCreator(&c)
		creators = append(creators, c)
	}
	return creators, rows.Err()
}

// SubscribeNewsletter upserts a landing-banner signup (migration 012).
// Re-subscribing clears any earlier unsubscribe.
func (r *Repository) SubscribeNewsletter(ctx context.Context, email, source string) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO newsletter_subscribers (email, source)
		VALUES ($1, $2)
		ON CONFLICT (email) DO UPDATE
		SET source = EXCLUDED.source, unsubscribed_at = NULL, updated_at = now()`,
		email, source)
	return err
}
