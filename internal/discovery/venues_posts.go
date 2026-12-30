package discovery

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// VenueSummary is one row of GET /venues: a distinct events.venue
// value with real counts derived from public events at that venue.
// There is no venues table; a venue only appears once a creator has
// actually listed an event there, so the directory shelf is honest
// (empty until then) instead of showing sample stages.
type VenueSummary struct {
	Name         string     `json:"name"`
	EventCount   int        `json:"event_count"`
	LiveCount    int        `json:"live_count"`
	NextStartsAt *time.Time `json:"next_starts_at,omitempty"`
	PosterURL    *string    `json:"poster_url,omitempty"`
}

// ListVenues groups public events by their venue text. Live venues
// rank first, then by upcoming event count.
func (r *Repository) ListVenues(ctx context.Context, limit int) ([]VenueSummary, error) {
	if limit <= 0 || limit > 50 {
		limit = 12
	}
	rows, err := r.pool.Query(ctx, `
		SELECT btrim(venue),
		       COUNT(*),
		       COUNT(*) FILTER (WHERE status = 'live'),
		       MIN(starts_at) FILTER (WHERE status IN ('live', 'starting_soon', 'scheduled')),
		       MAX(poster_url)
		FROM events
		WHERE venue IS NOT NULL AND btrim(venue) <> ''
		  AND status IN `+publicEventStatuses+`
		GROUP BY btrim(venue)
		ORDER BY COUNT(*) FILTER (WHERE status = 'live') DESC,
		         COUNT(*) FILTER (WHERE status IN ('starting_soon', 'scheduled')) DESC,
		         COUNT(*) DESC, btrim(venue)
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	venues := []VenueSummary{}
	for rows.Next() {
		var v VenueSummary
		if err := rows.Scan(&v.Name, &v.EventCount, &v.LiveCount, &v.NextStartsAt, &v.PosterURL); err != nil {
			return nil, err
		}
		v.PosterURL = r.imageURL(v.PosterURL)
		venues = append(venues, v)
	}
	return venues, rows.Err()
}

// CreatorPost is one forum_posts row by the creator, for the profile
// Posts & Blog tab. There is no separate blog table; forum posts are
// the real posts a creator has published.
type CreatorPost struct {
	ID         uuid.UUID `json:"id"`
	Topic      string    `json:"topic"`
	Body       string    `json:"body"`
	IsPinned   bool      `json:"is_pinned"`
	ShareCount int       `json:"share_count"`
	ReplyCount int       `json:"reply_count"`
	CreatedAt  time.Time `json:"created_at"`
}

// creatorPosts lists the creator's forum posts, pinned first.
func (r *Repository) creatorPosts(ctx context.Context, creatorID uuid.UUID) ([]CreatorPost, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT p.id, p.topic, p.body, p.is_pinned, p.share_count,
		       (SELECT COUNT(*) FROM forum_replies fr WHERE fr.post_id = p.id),
		       p.created_at
		FROM forum_posts p
		WHERE p.author_id = $1
		ORDER BY p.is_pinned DESC, p.created_at DESC
		LIMIT $2`, creatorID, creatorSectionLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	posts := []CreatorPost{}
	for rows.Next() {
		var p CreatorPost
		if err := rows.Scan(&p.ID, &p.Topic, &p.Body, &p.IsPinned, &p.ShareCount, &p.ReplyCount, &p.CreatedAt); err != nil {
			return nil, err
		}
		posts = append(posts, p)
	}
	return posts, rows.Err()
}

// CreatorPostsByHandle backs GET /creators/{handle}/posts. Unknown or
// unapproved handles are ErrNotFound, same as the profile endpoint.
func (r *Repository) CreatorPostsByHandle(ctx context.Context, handle string) ([]CreatorPost, error) {
	var creatorID uuid.UUID
	err := r.pool.QueryRow(ctx, `
		SELECT cp.user_id
		FROM creator_profiles cp JOIN users u ON u.id = cp.user_id
		WHERE u.handle = $1 AND cp.kyc_status = 'approved'`, handle).Scan(&creatorID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return r.creatorPosts(ctx, creatorID)
}
