package liveroom

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// This file holds the database side of MediaMTX ingest: the auth
// webhook and hooks (mediamtx_auth.go) drive room/event status from
// what the encoder actually does, instead of trusting a "go live"
// button press.

// StreamKeyHash returns the stored hash of a creator's stream key, or
// nil when they have never generated one.
func (r *Repository) StreamKeyHash(ctx context.Context, creatorID uuid.UUID) (*string, error) {
	var hash *string
	err := r.pool.QueryRow(ctx,
		`SELECT stream_key_hash FROM creator_profiles WHERE user_id = $1`,
		creatorID).Scan(&hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return hash, err
}

// EventStatusForRoom returns the status of the event a room is tied to,
// or "" for a spontaneous room with no event.
func (r *Repository) EventStatusForRoom(ctx context.Context, roomID uuid.UUID) (string, error) {
	var status *string
	err := r.pool.QueryRow(ctx, `
		SELECT e.status FROM live_rooms lr
		LEFT JOIN events e ON e.id = lr.event_id
		WHERE lr.id = $1`, roomID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil || status == nil {
		return "", err
	}
	return *status, nil
}

// ValidateEventForCreator checks a setup request's event_id: the event
// must exist, belong to the creator, and not be finished. Returns a
// user-facing message when invalid.
func (r *Repository) ValidateEventForCreator(ctx context.Context, creatorID, eventID uuid.UUID) (string, error) {
	var owner uuid.UUID
	var status string
	err := r.pool.QueryRow(ctx,
		`SELECT creator_id, status FROM events WHERE id = $1`, eventID).Scan(&owner, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "event not found", nil
	}
	if err != nil {
		return "", err
	}
	if owner != creatorID {
		return "you do not own this event", nil
	}
	switch status {
	case "ended", "replay_available", "archived", "terminated":
		return "this event has already finished", nil
	}
	return "", nil
}

// MarkLiveFromIngest moves a room offline -> live (or refreshes the
// playback URL on an already-live room, e.g. encoder reconnect) and
// flips a tied event to live. Reports whether this call transitioned
// the room, so callers only broadcast "started" once.
func (r *Repository) MarkLiveFromIngest(ctx context.Context, roomID uuid.UUID, playbackHLSURL string) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	var previous string
	err = tx.QueryRow(ctx,
		`SELECT status FROM live_rooms WHERE id = $1 FOR UPDATE`, roomID).Scan(&previous)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, err
	}
	if previous != StatusOffline && previous != StatusLive {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE live_rooms
		SET status = 'live',
		    playback_hls_url = COALESCE(NULLIF($2, ''), playback_hls_url),
		    started_at = COALESCE(started_at, now()),
		    ended_at = NULL
		WHERE id = $1`, roomID, playbackHLSURL); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE events SET status = 'live', updated_at = now()
		WHERE id = (SELECT event_id FROM live_rooms WHERE id = $1)
		  AND status IN ('draft', 'scheduled', 'starting_soon')`, roomID); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return previous == StatusOffline, nil
}

// MarkEndedFromIngest moves a live room to ended (publisher
// disconnected / hook fired / creator ended it) and a tied live event
// to ended. The recording webhook later flips the event to
// replay_available once the file is actually in R2. Reports whether
// this call transitioned the room.
func (r *Repository) MarkEndedFromIngest(ctx context.Context, roomID uuid.UUID) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `
		UPDATE live_rooms
		SET status = 'ended', ended_at = now(), viewer_count = 0
		WHERE id = $1 AND status = 'live'`, roomID)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE events SET status = 'ended', updated_at = now()
		WHERE id = (SELECT event_id FROM live_rooms WHERE id = $1)
		  AND status = 'live'`, roomID); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// SetViewerCount stores the current reader count from the MediaMTX
// control API and raises the peak when needed.
func (r *Repository) SetViewerCount(ctx context.Context, roomID uuid.UUID, count int) error {
	if count < 0 {
		count = 0
	}
	_, err := r.pool.Exec(ctx, `
		UPDATE live_rooms
		SET viewer_count = $2,
		    peak_viewer_count = GREATEST(peak_viewer_count, $2)
		WHERE id = $1 AND status = 'live'`, roomID, count)
	return err
}

// ListLiveRoomIDs returns rooms currently marked live, for viewer
// count sync.
func (r *Repository) ListLiveRoomIDs(ctx context.Context, limit int) ([]uuid.UUID, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id FROM live_rooms WHERE status = 'live'
		ORDER BY started_at ASC NULLS LAST LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []uuid.UUID{}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// IsFollowing reports whether viewerID follows creatorID (followers-only
// room playback).
func (r *Repository) IsFollowing(ctx context.Context, viewerID, creatorID uuid.UUID) (bool, error) {
	var exists bool
	err := r.pool.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM creator_follows
		              WHERE follower_id = $1 AND creator_id = $2)`,
		viewerID, creatorID).Scan(&exists)
	return exists, err
}

// LinkRecording records an uploaded recording segment as the room's
// replay asset and, when the creator kept replay on, flips a tied
// ended event to replay_available. The asset row is a media_assets
// 'replay' whose object_key (mirrored into hls_master_url, the older
// playback-reference column) holds the R2 object key of the MP4 —
// the bucket stays private and playback presigns a GET after the
// entitlement check, same as creator uploads. Idempotent per room:
// a later segment updates the same asset instead of piling up rows.
// Returns false when replay is off for the room (file stays in R2
// unlinked) or the room does not exist.
func (r *Repository) LinkRecording(ctx context.Context, roomID uuid.UUID, objectKey string, durationSec int) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	var creatorID uuid.UUID
	var title, category, audience string
	var replayOn bool
	var recordingAssetID *uuid.UUID
	// replay_on is migrations/003; COALESCE keeps this working if a
	// room row predates it.
	err = tx.QueryRow(ctx, `
		SELECT creator_id, title, category, audience,
		       COALESCE(replay_on, true), recording_asset_id
		FROM live_rooms WHERE id = $1 FOR UPDATE`, roomID).Scan(
		&creatorID, &title, &category, &audience, &replayOn, &recordingAssetID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, err
	}
	if !replayOn {
		return false, tx.Commit(ctx)
	}

	visibility := "public"
	switch audience {
	case AudienceSubscribers:
		visibility = "subscribers"
	case AudienceFollowers:
		visibility = "unlisted"
	}

	var assetID uuid.UUID
	if recordingAssetID != nil {
		assetID = *recordingAssetID
		if _, err := tx.Exec(ctx, `
			UPDATE media_assets
			SET hls_master_url = $2, object_key = $2,
			    content_type = 'video/mp4', transcode_status = 'published',
			    duration_sec = CASE WHEN $3 > 0 THEN $3 ELSE duration_sec END
			WHERE id = $1`, assetID, objectKey, durationSec); err != nil {
			return false, err
		}
	} else {
		var duration *int
		if durationSec > 0 {
			duration = &durationSec
		}
		err = tx.QueryRow(ctx, `
			INSERT INTO media_assets
				(creator_id, media_type, title, genre, duration_sec,
				 visibility, transcode_status, hls_master_url,
				 object_key, content_type)
			VALUES ($1, 'replay', $2, $3, $4, $5, 'published', $6, $6, 'video/mp4')
			RETURNING id`,
			creatorID, title+" (replay)", category, duration,
			visibility, objectKey).Scan(&assetID)
		if err != nil {
			return false, err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE live_rooms SET recording_asset_id = $2 WHERE id = $1`,
			roomID, assetID); err != nil {
			return false, err
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE events SET status = 'replay_available', updated_at = now()
		WHERE id = (SELECT event_id FROM live_rooms WHERE id = $1)
		  AND status IN ('ended', 'live')`, roomID); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}
