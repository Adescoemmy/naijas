package liveroom

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// roomViewColumns reads a RoomView for a possibly-anonymous viewer
// ($viewer is the LAST parameter in every query below; NULL = guest, so
// policy_accepted/liked/bookmarked are all false). replay_on and
// live_room_likes arrive with migrations/003.
const roomViewColumns = `
	lr.id, lr.creator_id, lr.event_id, lr.title, lr.category, lr.audience, lr.status,
	lr.allow_gifts, lr.stage_goal_coins, lr.stage_raised_coins, lr.viewer_count,
	lr.peak_viewer_count, lr.like_count, lr.playback_hls_url,
	COALESCE(lr.replay_on, true), lr.started_at, lr.ended_at, lr.created_at,
	COALESCE(cp.stage_name, u.full_name, ''), COALESCE(u.handle, ''), u.avatar_url,
	e.poster_url, cp.banner_url`

const roomViewFrom = `
	FROM live_rooms lr
	JOIN users u ON u.id = lr.creator_id
	LEFT JOIN creator_profiles cp ON cp.user_id = lr.creator_id
	LEFT JOIN events e ON e.id = lr.event_id`

// viewerStateColumns are appended after roomViewColumns; the viewer id
// parameter position differs per query, so callers pass it explicitly.
func viewerStateColumns(param string) string {
	return `,
		(` + param + `::uuid IS NOT NULL AND EXISTS (
			SELECT 1 FROM policy_acceptances pa WHERE pa.room_id = lr.id AND pa.user_id = ` + param + `)),
		(` + param + `::uuid IS NOT NULL AND EXISTS (
			SELECT 1 FROM live_room_likes lk WHERE lk.room_id = lr.id AND lk.user_id = ` + param + `)),
		(` + param + `::uuid IS NOT NULL AND EXISTS (
			SELECT 1 FROM user_bookmarks bm
			WHERE bm.target_type = 'live_room' AND bm.target_id = lr.id AND bm.user_id = ` + param + `))`
}

func (r *Repository) scanRoomView(row pgx.Row) (*RoomView, error) {
	var v RoomView
	var bannerURL *string
	err := row.Scan(
		&v.ID, &v.CreatorID, &v.EventID, &v.Title, &v.Category, &v.Audience, &v.Status,
		&v.AllowGifts, &v.StageGoalCoins, &v.StageRaisedCoins, &v.ViewerCount,
		&v.PeakViewerCount, &v.LikeCount, &v.PlaybackHLSURL,
		&v.ReplayOn, &v.StartedAt, &v.EndedAt, &v.CreatedAt,
		&v.HostName, &v.HostHandle, &v.HostAvatar, &v.PosterURL, &bannerURL,
		&v.PolicyAccepted, &v.Liked, &v.Bookmarked,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	v.HostAvatar = r.imageURL(v.HostAvatar)
	// Event poster first, creator banner fallback — resolved in Go
	// so a dead poster URL cannot shadow a real banner.
	v.PosterURL = r.imageURL(v.PosterURL)
	if v.PosterURL == nil {
		v.PosterURL = r.imageURL(bannerURL)
	}
	v.Image = v.PosterURL
	return &v, nil
}

func (r *Repository) queryRoomViews(ctx context.Context, query string, args ...interface{}) ([]RoomView, error) {
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	views := []RoomView{}
	for rows.Next() {
		v, err := r.scanRoomView(rows)
		if err != nil {
			return nil, err
		}
		views = append(views, *v)
	}
	return views, rows.Err()
}

// ListViews backs GET /live-rooms. status "" means live + offline
// (upcoming) rooms, live first by viewers; a specific status filters to it.
func (r *Repository) ListViews(ctx context.Context, viewerID *uuid.UUID, status string, limit int) ([]RoomView, error) {
	return r.queryRoomViews(ctx, `
		SELECT `+roomViewColumns+viewerStateColumns("$3")+roomViewFrom+`
		WHERE ($1 = '' AND lr.status IN ('live', 'offline')) OR lr.status = $1
		ORDER BY (lr.status = 'live') DESC, lr.viewer_count DESC, lr.created_at DESC
		LIMIT $2`, status, limit, viewerID)
}

// FindViewByID backs GET /live-rooms/{id}.
func (r *Repository) FindViewByID(ctx context.Context, viewerID *uuid.UUID, roomID uuid.UUID) (*RoomView, error) {
	return r.scanRoomView(r.pool.QueryRow(ctx, `
		SELECT `+roomViewColumns+viewerStateColumns("$2")+roomViewFrom+`
		WHERE lr.id = $1`, roomID, viewerID))
}

// ListAllViews is the admin stream list: every status, newest first.
func (r *Repository) ListAllViews(ctx context.Context, limit int) ([]RoomView, error) {
	return r.queryRoomViews(ctx, `
		SELECT `+roomViewColumns+viewerStateColumns("$2")+roomViewFrom+`
		ORDER BY (lr.status = 'live') DESC, lr.created_at DESC
		LIMIT $1`, limit, nil)
}

// RecordLike remembers that a user liked a room (live_room_likes,
// migrations/003) so detail can answer liked=true. Best-effort: callers
// ignore the error pre-migration.
func (r *Repository) RecordLike(ctx context.Context, userID, roomID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO live_room_likes (user_id, room_id) VALUES ($1, $2)
		ON CONFLICT DO NOTHING`, userID, roomID)
	return err
}
