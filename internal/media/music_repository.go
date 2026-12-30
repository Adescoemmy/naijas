package media

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// This file is the music-section data layer added for the music home:
// counted plays + recently played, liked songs (on saved_tracks),
// related/trending/new-releases/featured tracks, recommendations,
// genres, music search and playlist editing. Everything reads the
// same published public/subscriber track set as the catalog, so a
// section can never surface a draft or unlisted track.

// ErrMigration006: watch_history.play_count/last_counted_at arrive
// with migrations/006_music.sql. Play counting and recently-played
// answer 501 MIGRATION_REQUIRED until it runs (the 005 pattern);
// every other music read works without it.
var ErrMigration006 = errors.New("media: migrations/006_music.sql has not been run yet")

func isUndefinedColumn(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42703"
}

// PlayCountWindow is the anti-spam window: one counted play per user
// per track inside it. The frontend already waits ~30s of playback
// before calling play (the royalty rule); this stops a replay loop
// or a double-call from inflating play_count, which now drives
// trending/charts/recommendations.
const PlayCountWindow = 30 * time.Second

// shouldCountPlay decides whether a play counts, given when this
// user's last counted play of the track was (nil = never).
func shouldCountPlay(lastCountedAt *time.Time, now time.Time, window time.Duration) bool {
	if lastCountedAt == nil {
		return true
	}
	return !lastCountedAt.Add(window).After(now)
}

// RecordPlay logs one play of an asset by a user: it upserts their
// listening history (watch_history, so the track lands in recently
// played) and increments media_assets.play_count only when the play
// counts under PlayCountWindow. Progress/completed are preserved —
// playing a track again must not wipe where the user left off.
// Returns whether the play counted and the asset's new play_count.
// The caller (handler) has already checked the asset exists and the
// user may play it.
func (r *Repository) RecordPlay(ctx context.Context, userID, assetID uuid.UUID) (counted bool, playCount int64, err error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, 0, err
	}
	defer tx.Rollback(ctx)

	// Make sure the history row exists so it can be locked; two
	// concurrent plays of the same track then serialise on it and
	// only one can count inside the window.
	if _, err := tx.Exec(ctx, `
		INSERT INTO watch_history (user_id, asset_id) VALUES ($1, $2)
		ON CONFLICT (user_id, asset_id) DO NOTHING`, userID, assetID); err != nil {
		return false, 0, err
	}
	var lastCountedAt *time.Time
	err = tx.QueryRow(ctx, `
		SELECT last_counted_at FROM watch_history
		WHERE user_id = $1 AND asset_id = $2 FOR UPDATE`, userID, assetID).Scan(&lastCountedAt)
	if isUndefinedColumn(err) {
		return false, 0, ErrMigration006
	}
	if err != nil {
		return false, 0, err
	}

	now := time.Now().UTC()
	counted = shouldCountPlay(lastCountedAt, now, PlayCountWindow)
	if counted {
		if _, err := tx.Exec(ctx, `
			UPDATE watch_history
			SET watched_at = $3, last_counted_at = $3, play_count = play_count + 1
			WHERE user_id = $1 AND asset_id = $2`, userID, assetID, now); err != nil {
			return false, 0, err
		}
		err = tx.QueryRow(ctx, `
			UPDATE media_assets SET play_count = play_count + 1
			WHERE id = $1 RETURNING play_count`, assetID).Scan(&playCount)
		if err != nil {
			return false, 0, err
		}
	} else {
		// Not counted, but it is still the most recent thing they
		// played, so recently-played order moves.
		if _, err := tx.Exec(ctx, `
			UPDATE watch_history SET watched_at = $3
			WHERE user_id = $1 AND asset_id = $2`, userID, assetID, now); err != nil {
			return false, 0, err
		}
		err = tx.QueryRow(ctx, `
			SELECT play_count FROM media_assets WHERE id = $1`, assetID).Scan(&playCount)
		if err != nil {
			return false, 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return false, 0, err
	}
	return counted, playCount, nil
}

// RecentlyPlayed returns the user's most recently played tracks
// (full Asset shape plus played_at/times_played), newest first.
// Drafts the user owns stay visible; other people's unpublished
// tracks never appear.
func (r *Repository) RecentlyPlayed(ctx context.Context, userID uuid.UUID, limit, offset int) ([]RecentlyPlayedEntry, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+assetColumns+`,
		       wh.watched_at, wh.progress_sec, wh.completed, wh.play_count
		FROM watch_history wh
		JOIN media_assets m ON m.id = wh.asset_id
		JOIN users u ON u.id = m.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = m.creator_id
		WHERE wh.user_id = $1 AND m.media_type = 'track'
		  AND (m.transcode_status = 'published' OR m.creator_id = $1)
		ORDER BY wh.watched_at DESC LIMIT $2 OFFSET $3`, userID, limit, offset)
	if isUndefinedColumn(err) {
		return nil, ErrMigration006
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := []RecentlyPlayedEntry{}
	for rows.Next() {
		var e RecentlyPlayedEntry
		asset, err := r.scanAsset(rows, &e.PlayedAt, &e.ProgressSec, &e.Completed, &e.TimesPlayed)
		if err != nil {
			return nil, err
		}
		e.Asset = *asset
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// ---------- Liked songs (saved_tracks) ----------
//
// Liked songs reuse saved_tracks — the same table behind
// POST /me/saved/{id} (toggle) and GET /me/saved — so liking a track
// here and saving it there are one state, not two. Bookmarks
// (user_bookmarks, target_type=media_asset) stay the generic
// save-anything list and are deliberately not a second like system.

// LikeTrack likes a track. Idempotent: liking twice is still liked.
func (r *Repository) LikeTrack(ctx context.Context, userID, assetID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO saved_tracks (user_id, asset_id) VALUES ($1, $2)
		ON CONFLICT (user_id, asset_id) DO NOTHING`, userID, assetID)
	return err
}

// UnlikeTrack removes a like. Idempotent: unliking a track that was
// not liked still succeeds.
func (r *Repository) UnlikeTrack(ctx context.Context, userID, assetID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `
		DELETE FROM saved_tracks WHERE user_id = $1 AND asset_id = $2`, userID, assetID)
	return err
}

// LikedTracks returns the user's liked tracks, most recently liked
// first (GET /me/liked-songs).
func (r *Repository) LikedTracks(ctx context.Context, userID uuid.UUID, limit, offset int) ([]Asset, error) {
	return r.queryAssets(ctx, `
		SELECT `+assetColumns+`
		FROM saved_tracks s
		JOIN media_assets m ON m.id = s.asset_id
		JOIN users u ON u.id = m.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = m.creator_id
		WHERE s.user_id = $1 AND m.media_type = 'track'
		  AND (m.transcode_status = 'published' OR m.creator_id = $1)
		ORDER BY s.saved_at DESC LIMIT $2 OFFSET $3`, userID, limit, offset)
}

// LikeState answers "has this user liked this track" and the track's
// total like count in one query. userID may be uuid.Nil (guest):
// liked is then false and the count is still real.
func (r *Repository) LikeState(ctx context.Context, userID, assetID uuid.UUID) (liked bool, likeCount int64, err error) {
	err = r.pool.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM saved_tracks WHERE user_id = $1 AND asset_id = $2),
		       (SELECT COUNT(*) FROM saved_tracks WHERE asset_id = $2)`,
		userID, assetID).Scan(&liked, &likeCount)
	return liked, likeCount, err
}

// ---------- Track sections ----------

// TrackListFilter drives GET /tracks and music search. Sort is
// "trending" (play_count DESC) or "new" (created_at DESC, the
// default). Genre and ArtistHandle match case-insensitively; Query
// searches title/genre/artist. Empty means no filter.
type TrackListFilter struct {
	Genre        string
	ArtistHandle string
	Query        string
	Sort         string
	Limit        int
	Offset       int
}

func (r *Repository) ListTracks(ctx context.Context, f TrackListFilter) ([]Asset, error) {
	order := `m.created_at DESC`
	if f.Sort == "trending" {
		order = `m.play_count DESC, m.created_at DESC`
	}
	return r.queryAssets(ctx, `
		SELECT `+assetColumns+assetFrom+`
		WHERE `+publishedPublicTrack+`
		  AND ($1 = '' OR lower(m.genre) = lower($1))
		  AND ($2 = '' OR lower(COALESCE(u.handle, '')) = lower($2))
		  AND ($3 = '' OR m.title ILIKE $3 ESCAPE '\'
		       OR COALESCE(m.genre, '') ILIKE $3 ESCAPE '\'
		       OR COALESCE(cp.stage_name, u.full_name, '') ILIKE $3 ESCAPE '\'
		       OR COALESCE(u.handle, '') ILIKE $3 ESCAPE '\')
		ORDER BY `+order+`
		LIMIT $4 OFFSET $5`,
		strings.TrimSpace(f.Genre), strings.TrimSpace(f.ArtistHandle),
		likePattern(f.Query), f.Limit, f.Offset)
}

// TrendingTracks is the charts order with full track cards:
// play_count DESC, newest first on ties. Genre "" means all genres.
func (r *Repository) TrendingTracks(ctx context.Context, genre string, limit, offset int) ([]Asset, error) {
	return r.ListTracks(ctx, TrackListFilter{Genre: genre, Sort: "trending", Limit: limit, Offset: offset})
}

// NewReleaseTracks is newest published tracks first.
func (r *Repository) NewReleaseTracks(ctx context.Context, genre string, limit, offset int) ([]Asset, error) {
	return r.ListTracks(ctx, TrackListFilter{Genre: genre, Sort: "new", Limit: limit, Offset: offset})
}

// FeaturedTracks returns editorially featured tracks
// (media_assets.is_featured, set in the database/admin) by plays.
// Empty until something is featured — the section hides itself.
func (r *Repository) FeaturedTracks(ctx context.Context, limit int) ([]Asset, error) {
	return r.queryAssets(ctx, `
		SELECT `+assetColumns+assetFrom+`
		WHERE `+publishedPublicTrack+` AND m.is_featured
		ORDER BY m.play_count DESC, m.created_at DESC LIMIT $1`, limit)
}

// RelatedTracks is Related for a track, topped up with trending
// tracks when the same artist/genre does not fill the list — a
// related rail with one card looks broken, and trending is the
// honest fallback. The track itself never appears.
func (r *Repository) RelatedTracks(ctx context.Context, asset *Asset, limit int) ([]Asset, error) {
	related, err := r.Related(ctx, asset, limit)
	if err != nil {
		return nil, err
	}
	if len(related) >= limit {
		return related, nil
	}
	exclude := []uuid.UUID{asset.ID}
	for _, a := range related {
		exclude = append(exclude, a.ID)
	}
	fill, err := r.queryAssets(ctx, `
		SELECT `+assetColumns+assetFrom+`
		WHERE `+publishedPublicTrack+` AND NOT (m.id = ANY($1))
		ORDER BY m.play_count DESC, m.created_at DESC LIMIT $2`,
		exclude, limit-len(related))
	if err != nil {
		return nil, err
	}
	return mergeRelated(related, fill, limit), nil
}

// mergeRelated appends fill tracks that are not already present,
// capped at limit. Pure, so the dedupe rule is unit-tested.
func mergeRelated(primary, fill []Asset, limit int) []Asset {
	seen := make(map[uuid.UUID]bool, len(primary))
	out := make([]Asset, 0, limit)
	for _, a := range primary {
		if len(out) >= limit {
			return out
		}
		seen[a.ID] = true
		out = append(out, a)
	}
	for _, a := range fill {
		if len(out) >= limit {
			break
		}
		if seen[a.ID] {
			continue
		}
		seen[a.ID] = true
		out = append(out, a)
	}
	return out
}

// Recommendations returns tracks for the "for you" rail. Signed-in
// users with liked/recent tracks get same-artist tracks first, then
// same-genre, then trending (already-liked tracks excluded — they
// have their own list). Guests and users with no listening signals
// get trending. basedOn is "personal" or "trending" so the frontend
// can label the section honestly.
func (r *Repository) Recommendations(ctx context.Context, userID *uuid.UUID, limit int) (tracks []Asset, basedOn string, err error) {
	if userID == nil {
		tracks, err = r.TrendingTracks(ctx, "", limit, 0)
		return tracks, "trending", err
	}
	var hasSignals bool
	err = r.pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM saved_tracks s
			JOIN media_assets m ON m.id = s.asset_id
			WHERE s.user_id = $1 AND m.media_type = 'track'
		) OR EXISTS(
			SELECT 1 FROM watch_history wh
			JOIN media_assets m ON m.id = wh.asset_id
			WHERE wh.user_id = $1 AND m.media_type = 'track'
		)`, *userID).Scan(&hasSignals)
	if err != nil {
		return nil, "", err
	}
	if !hasSignals {
		tracks, err = r.TrendingTracks(ctx, "", limit, 0)
		return tracks, "trending", err
	}
	tracks, err = r.queryAssets(ctx, `
		WITH signals AS (
			SELECT m.genre, m.creator_id FROM saved_tracks s
			JOIN media_assets m ON m.id = s.asset_id
			WHERE s.user_id = $1 AND m.media_type = 'track'
			UNION ALL
			SELECT m.genre, m.creator_id FROM watch_history wh
			JOIN media_assets m ON m.id = wh.asset_id
			WHERE wh.user_id = $1 AND m.media_type = 'track'
		)
		SELECT `+assetColumns+assetFrom+`
		WHERE `+publishedPublicTrack+`
		  AND NOT EXISTS (
			SELECT 1 FROM saved_tracks s
			WHERE s.user_id = $1 AND s.asset_id = m.id)
		ORDER BY
			EXISTS (SELECT 1 FROM signals s WHERE s.creator_id = m.creator_id) DESC,
			(m.genre IS NOT NULL AND EXISTS (
				SELECT 1 FROM signals s
				WHERE s.genre IS NOT NULL AND lower(s.genre) = lower(m.genre))) DESC,
			m.play_count DESC, m.created_at DESC
		LIMIT $2`, *userID, limit)
	if err != nil {
		return nil, "", err
	}
	if len(tracks) == 0 {
		// Everything playable is already liked; trending is still a
		// better rail than an empty one.
		tracks, err = r.TrendingTracks(ctx, "", limit, 0)
		return tracks, "trending", err
	}
	return tracks, "personal", nil
}

// ---------- Genres ----------

// Genres lists every genre with published tracks or albums, most
// played first, with the counts a genre card shows. Genre matching
// is case-insensitive ("Afrobeats" and "afrobeats" are one genre);
// the display name is the casing of its most-played track.
func (r *Repository) Genres(ctx context.Context) ([]GenreSummary, error) {
	rows, err := r.pool.Query(ctx, `
		WITH track_genres AS (
			SELECT lower(m.genre) AS key,
			       (array_agg(m.genre ORDER BY m.play_count DESC, m.created_at DESC))[1] AS genre,
			       COUNT(*) AS track_count,
			       COUNT(DISTINCT m.creator_id) AS artist_count,
			       COALESCE(SUM(m.play_count), 0) AS total_plays,
			       (array_agg(m.cover_url ORDER BY m.play_count DESC, m.created_at DESC))[1] AS cover_url,
			       (array_agg(m.cover_object_key ORDER BY m.play_count DESC, m.created_at DESC))[1] AS cover_object_key
			FROM media_assets m
			WHERE `+publishedPublicTrack+`
			  AND m.genre IS NOT NULL AND btrim(m.genre) <> ''
			GROUP BY lower(m.genre)
		),
		album_genres AS (
			SELECT lower(a.genre) AS key,
			       (array_agg(a.genre ORDER BY a.created_at DESC))[1] AS genre,
			       COUNT(*) AS album_count
			FROM albums a
			WHERE btrim(a.genre) <> ''
			  AND EXISTS (
				SELECT 1 FROM media_assets m
				WHERE m.album_id = a.id AND `+publishedPublicTrack+`)
			GROUP BY lower(a.genre)
		)
		SELECT COALESCE(t.genre, a.genre),
		       COALESCE(t.track_count, 0), COALESCE(a.album_count, 0),
		       COALESCE(t.artist_count, 0), COALESCE(t.total_plays, 0),
		       t.cover_url, t.cover_object_key
		FROM track_genres t
		FULL OUTER JOIN album_genres a ON a.key = t.key
		ORDER BY COALESCE(t.total_plays, 0) DESC,
		         COALESCE(t.track_count, 0) DESC,
		         COALESCE(t.genre, a.genre) ASC
		LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	genres := []GenreSummary{}
	for rows.Next() {
		var g GenreSummary
		var coverObjectKey *string
		if err := rows.Scan(&g.Genre, &g.TrackCount, &g.AlbumCount,
			&g.ArtistCount, &g.TotalPlays, &g.CoverURL, &coverObjectKey); err != nil {
			return nil, err
		}
		g.CoverURL = r.resolveCoverURL(g.CoverURL, coverObjectKey)
		genres = append(genres, g)
	}
	return genres, rows.Err()
}

// ---------- Playlist editing ----------

// UpdatePlaylist edits the owner's playlist metadata. Nil fields are
// left unchanged. ErrNotFound when the playlist does not exist or
// belongs to someone else (no existence leak).
func (r *Repository) UpdatePlaylist(ctx context.Context, userID, playlistID uuid.UUID, title, description, coverURL *string, isPublic *bool) (*Playlist, error) {
	var p Playlist
	err := r.pool.QueryRow(ctx, `
		UPDATE playlists SET
			title = COALESCE($3::text, title),
			description = COALESCE($4::text, description),
			cover_url = COALESCE($5::text, cover_url),
			is_public = COALESCE($6::boolean, is_public),
			updated_at = now()
		WHERE id = $1 AND user_id = $2
		RETURNING id, user_id, title, description, cover_url, is_public, created_at, updated_at`,
		playlistID, userID, title, description, coverURL, isPublic).
		Scan(&p.ID, &p.UserID, &p.Title, &p.Description, &p.CoverURL, &p.IsPublic, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		// No row updated: missing or not the owner's.
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	p.CoverURL = r.resolveCoverURL(p.CoverURL, nil)
	return &p, nil
}

// DeletePlaylist removes the owner's playlist (its track rows cascade;
// the tracks themselves are untouched). ErrNotFound when missing or
// not the owner's.
func (r *Repository) DeletePlaylist(ctx context.Context, userID, playlistID uuid.UUID) error {
	tag, err := r.pool.Exec(ctx,
		`DELETE FROM playlists WHERE id = $1 AND user_id = $2`, playlistID, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
