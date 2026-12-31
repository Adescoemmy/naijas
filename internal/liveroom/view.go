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
	lr.allow_gifts, COALESCE(lr.allow_comments, true),
	COALESCE((to_jsonb(lr) ->> 'allow_shares')::boolean, true),
	lr.stage_goal_coins, lr.stage_raised_coins, lr.viewer_count,
	lr.peak_viewer_count, lr.like_count, lr.playback_hls_url,
	COALESCE(lr.replay_on, true), lr.started_at, lr.ended_at, lr.created_at,
	COALESCE(cp.stage_name, u.full_name, ''), COALESCE(u.handle, ''), u.avatar_url,
	e.poster_url, cp.banner_url, COALESCE(lr.share_count, 0),
	to_jsonb(lr) ->> 'cover_url'`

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
			WHERE bm.target_type = 'live_room' AND bm.target_id = lr.id AND bm.user_id = ` + param + `)),
		(` + param + `::uuid IS NOT NULL AND EXISTS (
			SELECT 1 FROM creator_follows cf
			WHERE cf.creator_id = lr.creator_id AND cf.follower_id = ` + param + `))`
}

func (r *Repository) scanRoomView(row pgx.Row) (*RoomView, error) {
	var v RoomView
	var bannerURL, coverURL *string
	err := row.Scan(
		&v.ID, &v.CreatorID, &v.EventID, &v.Title, &v.Category, &v.Audience, &v.Status,
		&v.AllowGifts, &v.AllowComments, &v.AllowShares,
		&v.StageGoalCoins, &v.StageRaisedCoins, &v.ViewerCount,
		&v.PeakViewerCount, &v.LikeCount, &v.PlaybackHLSURL,
		&v.ReplayOn, &v.StartedAt, &v.EndedAt, &v.CreatedAt,
		&v.HostName, &v.HostHandle, &v.HostAvatar, &v.PosterURL, &bannerURL,
		&v.ShareCount, &coverURL,
		&v.PolicyAccepted, &v.Liked, &v.Bookmarked, &v.Following,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	v.HostAvatar = r.imageURL(v.HostAvatar)
	// Broadcast cover (Go Live "Change Cover", migration 015) first,
	// then event poster, then creator banner — resolved in Go so a
	// dead URL cannot shadow a real fallback.
	v.CoverURL = r.imageURL(coverURL)
	if v.CoverURL != nil {
		v.PosterURL = v.CoverURL
	} else {
		v.PosterURL = r.imageURL(v.PosterURL)
		if v.PosterURL == nil {
			v.PosterURL = r.imageURL(bannerURL)
		}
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

// SetLike idempotently likes/unlikes a room for one viewer: the
// live_room_likes row is the state and like_count only moves when
// that state actually changes, so double-taps cannot inflate it.
func (r *Repository) SetLike(ctx context.Context, userID, roomID uuid.UUID, like bool) (count int64, err error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var tag interface{ RowsAffected() int64 }
	if like {
		t, err := tx.Exec(ctx, `
			INSERT INTO live_room_likes (user_id, room_id) VALUES ($1, $2)
			ON CONFLICT DO NOTHING`, userID, roomID)
		if err != nil {
			return 0, err
		}
		tag = t
		if tag.RowsAffected() > 0 {
			if _, err := tx.Exec(ctx, `
				UPDATE live_rooms SET like_count = like_count + 1 WHERE id = $1`, roomID); err != nil {
				return 0, err
			}
		}
	} else {
		t, err := tx.Exec(ctx, `
			DELETE FROM live_room_likes WHERE user_id = $1 AND room_id = $2`, userID, roomID)
		if err != nil {
			return 0, err
		}
		tag = t
		if tag.RowsAffected() > 0 {
			if _, err := tx.Exec(ctx, `
				UPDATE live_rooms SET like_count = GREATEST(like_count - 1, 0) WHERE id = $1`, roomID); err != nil {
				return 0, err
			}
		}
	}
	if err := tx.QueryRow(ctx, `SELECT like_count FROM live_rooms WHERE id = $1`, roomID).Scan(&count); err != nil {
		return 0, err
	}
	return count, tx.Commit(ctx)
}

// SetFollowCreator follows/unfollows a creator from the live viewer,
// maintaining creator_profiles.follower_count. Returns the real
// follower total from creator_follows.
func (r *Repository) SetFollowCreator(ctx context.Context, followerID, creatorID uuid.UUID, follow bool) (int64, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	if follow {
		tag, err := tx.Exec(ctx, `
			INSERT INTO creator_follows (follower_id, creator_id) VALUES ($1, $2)
			ON CONFLICT DO NOTHING`, followerID, creatorID)
		if err != nil {
			return 0, err
		}
		if tag.RowsAffected() > 0 {
			if _, err := tx.Exec(ctx, `
				UPDATE creator_profiles SET follower_count = follower_count + 1
				WHERE user_id = $1`, creatorID); err != nil {
				return 0, err
			}
		}
	} else {
		tag, err := tx.Exec(ctx, `
			DELETE FROM creator_follows WHERE follower_id = $1 AND creator_id = $2`,
			followerID, creatorID)
		if err != nil {
			return 0, err
		}
		if tag.RowsAffected() > 0 {
			if _, err := tx.Exec(ctx, `
				UPDATE creator_profiles
				SET follower_count = GREATEST(follower_count - 1, 0)
				WHERE user_id = $1`, creatorID); err != nil {
				return 0, err
			}
		}
	}
	var count int64
	if err := tx.QueryRow(ctx, `
		SELECT COUNT(*) FROM creator_follows WHERE creator_id = $1`, creatorID).Scan(&count); err != nil {
		return 0, err
	}
	return count, tx.Commit(ctx)
}

// RoomForEventRef resolves an event id-or-slug to its room (live
// preferred, else most recent) for the event comments endpoints.
// ErrNotFound when the event does not exist; room is nil when the
// event exists but has no room yet.
func (r *Repository) RoomForEventRef(ctx context.Context, ref string) (eventID uuid.UUID, room *LiveRoom, err error) {
	err = r.pool.QueryRow(ctx, `
		SELECT id FROM events WHERE slug = $1 OR id::text = $1 LIMIT 1`, ref).Scan(&eventID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil, ErrNotFound
	}
	if err != nil {
		return uuid.Nil, nil, err
	}
	room, err = scanRoom(r.pool.QueryRow(ctx, `
		SELECT `+roomColumns+` FROM live_rooms
		WHERE event_id = $1
		ORDER BY (status = 'live') DESC, created_at DESC LIMIT 1`, eventID))
	if errors.Is(err, ErrNotFound) {
		return eventID, nil, nil
	}
	return eventID, room, err
}

// MessageOwner returns a chat message's room and author, for delete
// authorization (room creator or the author may delete).
func (r *Repository) MessageOwner(ctx context.Context, messageID uuid.UUID) (roomID, authorID uuid.UUID, err error) {
	err = r.pool.QueryRow(ctx, `
		SELECT room_id, user_id FROM live_chat_messages WHERE id = $1`, messageID).
		Scan(&roomID, &authorID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, uuid.Nil, ErrNotFound
	}
	return roomID, authorID, err
}

// ResolveUserRef turns a user id or handle into a user id (moderation
// actions are tapped on a handle in the chat list).
func (r *Repository) ResolveUserRef(ctx context.Context, ref string) (uuid.UUID, string, error) {
	var id uuid.UUID
	var handle string
	err := r.pool.QueryRow(ctx, `
		SELECT id, COALESCE(handle, '') FROM users
		WHERE id::text = $1 OR lower(handle::text) = lower($1) LIMIT 1`, ref).
		Scan(&id, &handle)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, "", ErrNotFound
	}
	return id, handle, err
}

// BlockInRoom adds a viewer to the room creator's block list with an
// optional reason (reason column arrives with migration 008; before
// that the block still persists without it).
func (r *Repository) BlockInRoom(ctx context.Context, creatorID, blockedID uuid.UUID, reason string) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO creator_blocked_users (creator_id, blocked_id, reason)
		VALUES ($1, $2, NULLIF($3, ''))
		ON CONFLICT (creator_id, blocked_id)
		DO UPDATE SET reason = COALESCE(EXCLUDED.reason, creator_blocked_users.reason)`,
		creatorID, blockedID, reason)
	if err != nil {
		// Pre-008 database: no reason column yet.
		_, err = r.pool.Exec(ctx, `
			INSERT INTO creator_blocked_users (creator_id, blocked_id)
			VALUES ($1, $2) ON CONFLICT DO NOTHING`, creatorID, blockedID)
	}
	return err
}

// UnblockInRoom removes a viewer from the creator's block list.
func (r *Repository) UnblockInRoom(ctx context.Context, creatorID, blockedID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `
		DELETE FROM creator_blocked_users WHERE creator_id = $1 AND blocked_id = $2`,
		creatorID, blockedID)
	return err
}
