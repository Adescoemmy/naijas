package media

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"naija-stream-auth/internal/storage"
)

var ErrNotFound = errors.New("media: not found")

type Repository struct {
	pool *pgxpool.Pool
	// Storage resolves poster/cover object keys into display URLs
	// (public base, else a signed GET). Nil-safe: covers then go out
	// as stored. Wired in main.go.
	Storage *storage.Client
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

// assetColumns is always read through assetFrom so cards carry the
// creator's stage name/handle/avatar without a second lookup.
const assetColumns = `
	m.id, m.creator_id, m.media_type, m.title, m.description, m.genre, m.album_id,
	m.track_number, m.duration_sec, m.visibility, m.transcode_status,
	m.hls_master_url, m.cover_url, m.play_count, m.download_count,
	(SELECT COUNT(*) FROM saved_tracks st WHERE st.asset_id = m.id),
	COALESCE(m.share_count, 0),
	m.object_key, m.cover_object_key, m.content_type, m.size_bytes,
	COALESCE(cp.stage_name, u.full_name, ''), COALESCE(u.handle, ''), u.avatar_url,
	m.created_at`

const assetFrom = `
	FROM media_assets m
	JOIN users u ON u.id = m.creator_id
	LEFT JOIN creator_profiles cp ON cp.user_id = m.creator_id`

// scanAsset scans one assetColumns row. Extra destinations may follow
// the asset columns (recently-played joins watch_history fields after
// them); they are scanned in the order given.
func (r *Repository) scanAsset(row pgx.Row, extra ...interface{}) (*Asset, error) {
	var a Asset
	dests := []interface{}{
		&a.ID, &a.CreatorID, &a.MediaType, &a.Title, &a.Description, &a.Genre, &a.AlbumID,
		&a.TrackNumber, &a.DurationSec, &a.Visibility, &a.Status,
		&a.HLSMasterURL, &a.CoverURL, &a.PlayCount, &a.DownloadCount,
		&a.LikeCount, &a.ShareCount,
		&a.ObjectKey, &a.CoverObjectKey, &a.ContentType, &a.SizeBytes,
		&a.CreatorName, &a.CreatorHandle, &a.CreatorAvatar, &a.CreatedAt,
	}
	err := row.Scan(append(dests, extra...)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	a.Access = a.Visibility
	// Rows registered before migration 004 keep the object key in
	// hls_master_url, and replay recordings keep theirs there too
	// (recordings/...); surface any non-URL reference as object_key
	// so playback/download presign the same file.
	if (a.ObjectKey == nil || *a.ObjectKey == "") &&
		a.HLSMasterURL != nil && *a.HLSMasterURL != "" &&
		!strings.HasPrefix(*a.HLSMasterURL, "http://") &&
		!strings.HasPrefix(*a.HLSMasterURL, "https://") {
		a.ObjectKey = a.HLSMasterURL
	}
	a.CoverURL = r.resolveCoverURL(a.CoverURL, a.CoverObjectKey)
	a.CreatorAvatar = r.imageURL(a.CreatorAvatar)
	return &a, nil
}

// resolveCoverURL turns a stored cover reference into a displayable
// URL via the shared image resolver (storage.ResolveImage): the
// cover_object_key wins, a key stored in cover_url resolves the same
// way, public base first, else a 24h signed GET, else nil. Dead
// Stitch URLs and bare keys never go out; a stored external URL
// (legacy rows) passes through.
func (r *Repository) resolveCoverURL(coverURL, coverObjectKey *string) *string {
	if r == nil {
		var client *storage.Client
		return client.ResolveImage(coverURL, coverObjectKey)
	}
	return r.Storage.ResolveImage(coverURL, coverObjectKey)
}

// imageURL resolves a stored avatar/banner value for a response.
func (r *Repository) imageURL(stored *string) *string {
	return r.resolveCoverURL(stored, nil)
}

// queryAssets runs an assetColumns/assetFrom query and always returns a
// non-nil slice, so list endpoints encode [] instead of null.
func (r *Repository) queryAssets(ctx context.Context, query string, args ...interface{}) ([]Asset, error) {
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	assets := []Asset{}
	for rows.Next() {
		a, err := r.scanAsset(rows)
		if err != nil {
			return nil, err
		}
		assets = append(assets, *a)
	}
	return assets, rows.Err()
}

// ListMusic returns published tracks, newest first (the tracks
// section of GET /music; see MusicCatalog in catalog.go).
func (r *Repository) ListMusic(ctx context.Context, limit int) ([]Asset, error) {
	return r.queryAssets(ctx, `
		SELECT `+assetColumns+assetFrom+`
		WHERE m.media_type = 'track' AND m.transcode_status = 'published' AND m.visibility IN ('public', 'subscribers')
		ORDER BY m.created_at DESC LIMIT $1`, limit)
}

func (r *Repository) FindByID(ctx context.Context, id uuid.UUID) (*Asset, error) {
	query := `SELECT ` + assetColumns + assetFrom + ` WHERE m.id = $1`
	return r.scanAsset(r.pool.QueryRow(ctx, query, id))
}

// IncrementPlayCount logs a play — call this after 30 seconds of playback
// per the spec's royalty rule, not on every playback request.
func (r *Repository) IncrementPlayCount(ctx context.Context, id uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `UPDATE media_assets SET play_count = play_count + 1 WHERE id = $1`, id)
	return err
}

func (r *Repository) IncrementDownloadCount(ctx context.Context, id uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `UPDATE media_assets SET download_count = download_count + 1 WHERE id = $1`, id)
	return err
}

// FindAlbumWithTracks returns an album plus its tracks, ordered by track_number.
func (r *Repository) FindAlbumWithTracks(ctx context.Context, albumID uuid.UUID) (*Album, error) {
	var a Album
	a.Tracks = []Asset{}
	err := r.pool.QueryRow(ctx, `
		SELECT a.id, a.creator_id, a.title, a.genre, a.cover_url, a.cover_object_key,
		       a.release_date, a.created_at,
		       COALESCE(cp.stage_name, u.full_name, ''), COALESCE(u.handle, ''),
		       u.avatar_url, cp.banner_url, COALESCE(cp.category, ''), cp.bio,
		       COALESCE(cp.follower_count, 0), COALESCE(cp.verified_badge, false)
		FROM albums a
		JOIN users u ON u.id = a.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = a.creator_id
		WHERE a.id = $1`, albumID).
		Scan(&a.ID, &a.CreatorID, &a.Title, &a.Genre, &a.CoverURL, &a.CoverObjectKey, &a.ReleaseDate, &a.CreatedAt,
			&a.ArtistName, &a.ArtistHandle, &a.ArtistAvatar, &a.ArtistBanner, &a.ArtistCategory, &a.ArtistBio,
			&a.ArtistFollowerCount, &a.ArtistVerified)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}

	a.CoverURL = r.resolveCoverURL(a.CoverURL, a.CoverObjectKey)
	// Public album view: published tracks only. Subscriber tracks are
	// listed (paywall teaser) but their playback stays gated; drafts
	// and unlisted tracks never leak through an album page.
	tracks, err := r.queryAssets(ctx, `SELECT `+assetColumns+assetFrom+`
		WHERE m.album_id = $1 AND m.transcode_status = 'published'
		  AND m.visibility IN ('public', 'subscribers')
		ORDER BY m.track_number ASC NULLS LAST, m.created_at ASC`, albumID)
	if err != nil {
		return nil, err
	}
	a.Tracks = tracks
	playlists, err := r.playlistsFeaturingAlbum(ctx, albumID)
	if err != nil {
		return nil, err
	}
	a.Playlists = playlists
	return &a, nil
}

// playlistsFeaturingAlbum returns public playlists containing at least
// one published track from the album, most tracks first.
func (r *Repository) playlistsFeaturingAlbum(ctx context.Context, albumID uuid.UUID) ([]PlaylistSummary, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT p.id, p.user_id, p.title, p.description, p.cover_url,
		       p.is_public, COALESCE(cp.stage_name, u.full_name, ''),
		       p.created_at::text, p.updated_at::text,
		       (SELECT COUNT(*) FROM playlist_tracks pt
		        JOIN media_assets m ON m.id = pt.asset_id
		        WHERE pt.playlist_id = p.id AND `+publishedPublicTrack+`) AS track_count
		FROM playlists p
		JOIN users u ON u.id = p.user_id
		LEFT JOIN creator_profiles cp ON cp.user_id = p.user_id
		WHERE p.is_public AND EXISTS (
			SELECT 1 FROM playlist_tracks pt
			JOIN media_assets m ON m.id = pt.asset_id
			WHERE pt.playlist_id = p.id AND m.album_id = $1 AND `+publishedPublicTrack+`
		)
		ORDER BY track_count DESC, p.updated_at DESC
		LIMIT 12`, albumID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	playlists := []PlaylistSummary{}
	for rows.Next() {
		var pl PlaylistSummary
		pl.AssetIDs = []uuid.UUID{}
		pl.Tracks = []TrackRef{}
		if err := rows.Scan(&pl.ID, &pl.UserID, &pl.Title, &pl.Description,
			&pl.CoverURL, &pl.IsPublic, &pl.OwnerName, &pl.CreatedAt, &pl.UpdatedAt, &pl.TrackCount); err != nil {
			return nil, err
		}
		pl.CoverURL = r.resolveCoverURL(pl.CoverURL, nil)
		playlists = append(playlists, pl)
	}
	return playlists, rows.Err()
}

// ---------- Playlists ----------

// CreatePlaylist inserts a playlist; coverURL is the verified
// upload object key (or nil) — playlists.cover_url stores the key
// like every other image column.
func (r *Repository) CreatePlaylist(ctx context.Context, userID uuid.UUID, title string, description, coverURL *string, isPublic bool) (*Playlist, error) {
	query := `
		INSERT INTO playlists (user_id, title, description, cover_url, is_public)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, user_id, title, description, cover_url, is_public, created_at, updated_at`
	var p Playlist
	err := r.pool.QueryRow(ctx, query, userID, title, description, coverURL, isPublic).Scan(&p.ID, &p.UserID, &p.Title, &p.Description, &p.CoverURL, &p.IsPublic, &p.CreatedAt, &p.UpdatedAt)
	if err == nil {
		p.CoverURL = r.resolveCoverURL(p.CoverURL, nil)
	}
	return &p, err
}

func (r *Repository) FindPlaylistByID(ctx context.Context, id uuid.UUID) (*Playlist, error) {
	var p Playlist
	err := r.pool.QueryRow(ctx, `SELECT id, user_id, title, description, cover_url, is_public, created_at, updated_at FROM playlists WHERE id = $1`, id).
		Scan(&p.ID, &p.UserID, &p.Title, &p.Description, &p.CoverURL, &p.IsPublic, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err == nil {
		p.CoverURL = r.resolveCoverURL(p.CoverURL, nil)
	}
	return &p, err
}

// SetPlaylistTracks fully replaces a playlist's track list in the given
// order — matches PATCH /playlists/:id/tracks as a "set" operation.
func (r *Repository) SetPlaylistTracks(ctx context.Context, playlistID uuid.UUID, assetIDs []uuid.UUID) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `DELETE FROM playlist_tracks WHERE playlist_id = $1`, playlistID); err != nil {
		return err
	}
	for i, assetID := range assetIDs {
		if _, err := tx.Exec(ctx, `INSERT INTO playlist_tracks (playlist_id, asset_id, position) VALUES ($1, $2, $3)`, playlistID, assetID, i); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE playlists SET updated_at = now() WHERE id = $1`, playlistID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ---------- Saved tracks ----------

func (r *Repository) ListSaved(ctx context.Context, userID uuid.UUID) ([]Asset, error) {
	return r.queryAssets(ctx, `
		SELECT `+assetColumns+`
		FROM saved_tracks s
		JOIN media_assets m ON m.id = s.asset_id
		JOIN users u ON u.id = m.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = m.creator_id
		WHERE s.user_id = $1 ORDER BY s.saved_at DESC`, userID)
}

// ToggleSaved adds the track if not saved, removes it if already saved —
// matches a single POST endpoint being usable to both save and unsave.
func (r *Repository) ToggleSaved(ctx context.Context, userID, assetID uuid.UUID) (saved bool, err error) {
	var exists bool
	if err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM saved_tracks WHERE user_id = $1 AND asset_id = $2)`, userID, assetID).Scan(&exists); err != nil {
		return false, err
	}
	if exists {
		_, err := r.pool.Exec(ctx, `DELETE FROM saved_tracks WHERE user_id = $1 AND asset_id = $2`, userID, assetID)
		return false, err
	}
	_, err = r.pool.Exec(ctx, `INSERT INTO saved_tracks (user_id, asset_id) VALUES ($1, $2)`, userID, assetID)
	return true, err
}

// ---------- Watch history ----------

func (r *Repository) UpsertProgress(ctx context.Context, userID, assetID uuid.UUID, progressSec int, completed bool) error {
	query := `
		INSERT INTO watch_history (user_id, asset_id, progress_sec, completed, watched_at)
		VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (user_id, asset_id) DO UPDATE SET
			progress_sec = EXCLUDED.progress_sec, completed = EXCLUDED.completed, watched_at = now()`
	_, err := r.pool.Exec(ctx, query, userID, assetID, progressSec, completed)
	return err
}

func (r *Repository) ListHistory(ctx context.Context, userID uuid.UUID) ([]HistoryEntry, error) {
	query := `
		SELECT wh.asset_id, wh.progress_sec, wh.completed, wh.watched_at,
		       m.title, m.media_type, m.cover_url, m.cover_object_key, m.duration_sec,
		       COALESCE(cp.stage_name, u.full_name), u.handle
		FROM watch_history wh
		JOIN media_assets m ON m.id = wh.asset_id
		JOIN users u ON u.id = m.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = m.creator_id
		WHERE wh.user_id = $1 ORDER BY wh.watched_at DESC LIMIT 100`
	rows, err := r.pool.Query(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	entries := []HistoryEntry{}
	for rows.Next() {
		var h HistoryEntry
		var coverObjectKey *string
		if err := rows.Scan(&h.AssetID, &h.ProgressSec, &h.Completed, &h.WatchedAt, &h.Title, &h.MediaType, &h.CoverURL, &coverObjectKey, &h.DurationSec, &h.CreatorName, &h.CreatorHandle); err != nil {
			return nil, err
		}
		// Resolve the poster key to a display URL; a bare object key
		// must not leak (and would not render anyway).
		h.CoverURL = r.resolveCoverURL(h.CoverURL, coverObjectKey)
		entries = append(entries, h)
	}
	return entries, rows.Err()
}

func (r *Repository) ClearHistory(ctx context.Context, userID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM watch_history WHERE user_id = $1`, userID)
	return err
}

// DeleteHistoryItem removes one watch-history entry (the asset id from
// GET /me/history) for the caller only — Continue Watching "Drop".
func (r *Repository) DeleteHistoryItem(ctx context.Context, userID, assetID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM watch_history WHERE user_id = $1 AND asset_id = $2`, userID, assetID)
	return err
}

// ---------- Offline downloads ----------

// IssueDownloadLicense records an offline download license. The licenseKey
// here is just a random token for the client to present locally — real DRM
// key management depends on your chosen player/DRM stack and isn't attempted here.
func (r *Repository) IssueDownloadLicense(ctx context.Context, userID, assetID uuid.UUID, deviceID, licenseKey string, expiresAt time.Time, sizeBytes int64) error {
	query := `
		INSERT INTO offline_downloads (user_id, asset_id, device_id, license_key, expires_at, size_bytes)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (user_id, asset_id, device_id) DO UPDATE SET license_key = EXCLUDED.license_key, expires_at = EXCLUDED.expires_at, size_bytes = EXCLUDED.size_bytes`
	_, err := r.pool.Exec(ctx, query, userID, assetID, deviceID, licenseKey, expiresAt, sizeBytes)
	return err
}

// ListOwnPlaylists returns the caller's own playlists (newest first) for
// the library "my playlists" section and GET /me/playlists.
func (r *Repository) ListOwnPlaylists(ctx context.Context, userID uuid.UUID, limit, offset int) ([]Playlist, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, user_id, title, description, cover_url, is_public, created_at, updated_at
		FROM playlists WHERE user_id = $1 ORDER BY updated_at DESC LIMIT $2 OFFSET $3`, userID, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	playlists := []Playlist{}
	for rows.Next() {
		var p Playlist
		if err := rows.Scan(&p.ID, &p.UserID, &p.Title, &p.Description, &p.CoverURL, &p.IsPublic, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		p.CoverURL = r.resolveCoverURL(p.CoverURL, nil)
		playlists = append(playlists, p)
	}
	return playlists, rows.Err()
}

// ListDownloads returns the caller's offline downloads joined with
// their assets, newest first — including expired licenses (the latest
// per asset) so the library can offer Renew instead of the row
// silently vanishing.
func (r *Repository) ListDownloads(ctx context.Context, userID uuid.UUID) ([]DownloadEntry, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT d.id, d.asset_id, m.title, m.media_type, m.cover_url, m.cover_object_key,
		       COALESCE(cp.stage_name, u.full_name), m.duration_sec, d.size_bytes, d.expires_at, d.created_at
		FROM (
			SELECT DISTINCT ON (asset_id) *
			FROM offline_downloads
			WHERE user_id = $1
			ORDER BY asset_id, created_at DESC
		) d
		JOIN media_assets m ON m.id = d.asset_id
		JOIN users u ON u.id = m.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = m.creator_id
		ORDER BY d.created_at DESC LIMIT 100`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	downloads := []DownloadEntry{}
	for rows.Next() {
		var d DownloadEntry
		var coverObjectKey *string
		if err := rows.Scan(&d.ID, &d.AssetID, &d.Title, &d.MediaType, &d.CoverURL, &coverObjectKey, &d.CreatorName, &d.DurationSec, &d.SizeBytes, &d.ExpiresAt, &d.CreatedAt); err != nil {
			return nil, err
		}
		d.CoverURL = r.resolveCoverURL(d.CoverURL, coverObjectKey)
		downloads = append(downloads, d)
	}
	return downloads, rows.Err()
}

// BookmarkState reports whether the user bookmarked this asset
// (user_bookmarks, target_type=media_asset).
func (r *Repository) BookmarkState(ctx context.Context, userID, assetID uuid.UUID) bool {
	var exists bool
	_ = r.pool.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM user_bookmarks
			WHERE target_type = 'media_asset' AND target_id = $2 AND user_id = $1)`,
		userID, assetID).Scan(&exists)
	return exists
}

// HasEventPassForAsset reports whether the user holds a pass for the
// event whose replay recording is this asset — a pass holder may
// download the replay without a subscription.
func (r *Repository) HasEventPassForAsset(ctx context.Context, userID, assetID uuid.UUID) bool {
	var exists bool
	_ = r.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM live_rooms lr
			JOIN event_passes ep ON ep.event_id = lr.event_id
			WHERE lr.recording_asset_id = $2 AND ep.user_id = $1)`,
		userID, assetID).Scan(&exists)
	return exists
}
