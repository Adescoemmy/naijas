package media

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// NormalizeMediaType maps studio wording onto media_assets.media_type.
func NormalizeMediaType(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "track", "audio", "music", "song":
		return TypeTrack, true
	case "video", "vod":
		return TypeVideo, true
	case "replay":
		return TypeReplay, true
	}
	return "", false
}

// NormalizeAccess maps studio access wording onto media_assets.visibility.
func NormalizeAccess(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "public", "free":
		return "public", true
	case "unlisted", "private":
		return "unlisted", true
	case "subscribers", "subscriber", "subscriber_only", "subscribers_only", "paid", "premium":
		return "subscribers", true
	}
	return "", false
}

// NormalizeContentStatus maps studio status wording onto transcode_status.
func NormalizeContentStatus(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "published", "ready", "live", "public":
		return "published", true
	case "processing":
		return "processing", true
	case "uploading", "pending":
		return "uploading", true
	case "draft":
		// Real draft state (migration 010); CreateContent falls back
		// to 'uploading' on a pre-010 schema.
		return "draft", true
	case "rejected":
		return "rejected", true
	case "failed":
		return "failed", true
	}
	return "", false
}

// ListPublishedByType backs GET /videos (type=video): published,
// public + subscribers-only (metadata teaser; playback stays gated
// and raw keys are stripped by the handler).
func (r *Repository) ListPublishedByType(ctx context.Context, mediaType string, limit int) ([]Asset, error) {
	return r.queryAssets(ctx, `
		SELECT `+assetColumns+assetFrom+`
		WHERE m.media_type = $1 AND m.transcode_status = 'published' AND m.visibility IN ('public', 'subscribers')
		ORDER BY m.created_at DESC LIMIT $2`, mediaType, limit)
}

// ListAllByType is the admin variant: every status/visibility, newest first.
func (r *Repository) ListAllByType(ctx context.Context, mediaType string, limit int) ([]Asset, error) {
	return r.queryAssets(ctx, `
		SELECT `+assetColumns+assetFrom+`
		WHERE m.media_type = $1
		ORDER BY m.created_at DESC LIMIT $2`, mediaType, limit)
}

// Related returns published public/subscriber assets of the same type sharing the
// creator or genre, excluding the asset itself (GET /videos/{id},
// GET /tracks/{id}/related). Same artist + same genre ranks first,
// then either match, then most played. Genre matching is
// case-insensitive and an empty genre matches nothing (it is not a
// genre two tracks can share).
func (r *Repository) Related(ctx context.Context, asset *Asset, limit int) ([]Asset, error) {
	var genre *string
	if asset.Genre != nil && strings.TrimSpace(*asset.Genre) != "" {
		trimmed := strings.TrimSpace(*asset.Genre)
		genre = &trimmed
	}
	return r.queryAssets(ctx, `
		SELECT `+assetColumns+assetFrom+`
		WHERE m.id <> $1 AND m.media_type = $2
		  AND m.transcode_status = 'published' AND m.visibility IN ('public', 'subscribers')
		  AND (m.creator_id = $3 OR ($4::text IS NOT NULL AND lower(m.genre) = lower($4)))
		ORDER BY ((m.creator_id = $3)::int
		          + COALESCE(($4::text IS NOT NULL AND lower(m.genre) = lower($4))::int, 0)) DESC,
		         m.play_count DESC, m.created_at DESC
		LIMIT $5`, asset.ID, asset.MediaType, asset.CreatorID, genre, limit)
}

// ListByCreator returns a creator's published public/subscriber assets of one type
// (artist page tracks). mediaType "" means every type.
func (r *Repository) ListByCreator(ctx context.Context, creatorID uuid.UUID, mediaType string, limit int) ([]Asset, error) {
	return r.queryAssets(ctx, `
		SELECT `+assetColumns+assetFrom+`
		WHERE m.creator_id = $1 AND ($2 = '' OR m.media_type = $2)
		  AND m.transcode_status = 'published' AND m.visibility IN ('public', 'subscribers')
		ORDER BY m.created_at DESC LIMIT $3`, creatorID, mediaType, limit)
}

// ListAlbumsByCreator returns a creator's albums, newest first, with an
// empty (non-nil) tracks array — use FindAlbumWithTracks for track lists.
func (r *Repository) ListAlbumsByCreator(ctx context.Context, creatorID uuid.UUID, limit int) ([]Album, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, creator_id, title, genre, cover_url, cover_object_key, release_date, created_at
		FROM albums WHERE creator_id = $1 ORDER BY created_at DESC LIMIT $2`, creatorID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	albums := []Album{}
	for rows.Next() {
		var a Album
		a.Tracks = []Asset{}
		if err := rows.Scan(&a.ID, &a.CreatorID, &a.Title, &a.Genre, &a.CoverURL, &a.CoverObjectKey, &a.ReleaseDate, &a.CreatedAt); err != nil {
			return nil, err
		}
		a.CoverURL = r.resolveCoverURL(a.CoverURL, a.CoverObjectKey)
		albums = append(albums, a)
	}
	return albums, rows.Err()
}

// PlaylistTracks returns a playlist's assets in playlist order.
func (r *Repository) PlaylistTracks(ctx context.Context, playlistID uuid.UUID) ([]Asset, error) {
	return r.queryAssets(ctx, `
		SELECT `+assetColumns+`
		FROM playlist_tracks pt
		JOIN media_assets m ON m.id = pt.asset_id
		JOIN users u ON u.id = m.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = m.creator_id
		WHERE pt.playlist_id = $1
		ORDER BY pt.position ASC`, playlistID)
}

// ---- Creator studio content (media_assets owned by the caller) ----

// ListContentByCreator returns everything the creator registered, any
// status/visibility, newest first, with release language and the
// creator's own saved/bookmark state for Manage Content.
func (r *Repository) ListContentByCreator(ctx context.Context, creatorID uuid.UUID, limit int) ([]Asset, error) {
	assets, err := r.queryAssets(ctx, `
		SELECT `+assetColumns+assetFrom+`
		WHERE m.creator_id = $1
		ORDER BY m.created_at DESC LIMIT $2`, creatorID, limit)
	if err != nil || len(assets) == 0 {
		return assets, err
	}
	ids := make([]uuid.UUID, len(assets))
	byID := make(map[uuid.UUID]*Asset, len(assets))
	for i := range assets {
		ids[i] = assets[i].ID
		byID[assets[i].ID] = &assets[i]
	}
	// Language column arrives with migration 010; absent = unset.
	if rows, err := r.pool.Query(ctx,
		`SELECT id, language FROM media_assets WHERE id = ANY($1)`, ids); err == nil {
		for rows.Next() {
			var id uuid.UUID
			var language *string
			if err := rows.Scan(&id, &language); err == nil && byID[id] != nil {
				byID[id].Language = language
			}
		}
		rows.Close()
	}
	if rows, err := r.pool.Query(ctx,
		`SELECT asset_id FROM saved_tracks WHERE user_id = $1 AND asset_id = ANY($2)`,
		creatorID, ids); err == nil {
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err == nil && byID[id] != nil {
				byID[id].Saved = true
			}
		}
		rows.Close()
	}
	if rows, err := r.pool.Query(ctx,
		`SELECT target_id FROM user_bookmarks
		 WHERE user_id = $1 AND target_type = 'media_asset' AND target_id = ANY($2)`,
		creatorID, ids); err == nil {
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err == nil && byID[id] != nil {
				byID[id].Bookmarked = true
			}
		}
		rows.Close()
	}
	return assets, nil
}

// ContentPatch is a Manage Content edit; nil leaves a field unchanged.
type ContentPatch struct {
	Title       *string
	Description *string
	Genre       *string
	Language    *string
	Access      *string // normalized visibility
	Status      *string // normalized transcode_status
}

// UpdateContent applies a patch to the creator's own asset.
// ErrNotFound when it does not exist or belongs to someone else.
func (r *Repository) UpdateContent(ctx context.Context, creatorID, assetID uuid.UUID, p ContentPatch) (*Asset, error) {
	tag, err := r.pool.Exec(ctx, `
		UPDATE media_assets SET
			title = COALESCE($3, title),
			description = COALESCE($4, description),
			genre = COALESCE($5, genre),
			visibility = COALESCE($6, visibility),
			transcode_status = COALESCE($7, transcode_status)
		WHERE id = $1 AND creator_id = $2`,
		assetID, creatorID, p.Title, p.Description, p.Genre, p.Access, p.Status)
	if err != nil && p.Status != nil && *p.Status == "draft" {
		// Pre-migration-010 check constraint: draft reads back as
		// uploading there, exactly as before.
		uploading := "uploading"
		p.Status = &uploading
		tag, err = r.pool.Exec(ctx, `
			UPDATE media_assets SET
				title = COALESCE($3, title),
				description = COALESCE($4, description),
				genre = COALESCE($5, genre),
				visibility = COALESCE($6, visibility),
				transcode_status = COALESCE($7, transcode_status)
			WHERE id = $1 AND creator_id = $2`,
			assetID, creatorID, p.Title, p.Description, p.Genre, p.Access, p.Status)
	}
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	if p.Language != nil {
		_, _ = r.pool.Exec(ctx,
			`UPDATE media_assets SET language = $3 WHERE id = $1 AND creator_id = $2`,
			assetID, creatorID, p.Language)
	}
	asset, err := r.FindByID(ctx, assetID)
	if err == nil && p.Language != nil {
		asset.Language = p.Language
	}
	return asset, err
}

// ContentInput is a studio upload registration: the object already went
// to storage via the presigned PUT and passed HEAD verification; this
// records the asset row. ObjectKey is the storage key (also mirrored
// into hls_master_url, the older playback-reference column); an
// external HLS URL registration leaves ObjectKey empty and sets
// ExternalURL instead.
type ContentInput struct {
	ObjectKey      string
	ExternalURL    string
	Title          string
	Description    *string
	Genre          *string
	MediaType      string // normalized
	Access         string // normalized visibility
	Status         string // normalized transcode_status
	CoverURL       *string
	CoverObjectKey *string
	ContentType    *string
	SizeBytes      *int64
	DurationSec    *int
	AlbumID        *uuid.UUID
	TrackNumber    *int
	Language       *string
}

func (r *Repository) CreateContent(ctx context.Context, creatorID uuid.UUID, in ContentInput) (*Asset, error) {
	// Genre is persisted as sent, trimmed; empty means no genre (NULL),
	// so genre pages/related never group tracks under "".
	if in.Genre != nil {
		trimmed := strings.TrimSpace(*in.Genre)
		if trimmed == "" {
			in.Genre = nil
		} else {
			in.Genre = &trimmed
		}
	}
	playbackRef := in.ObjectKey
	var objectKey *string
	if in.ObjectKey != "" {
		objectKey = &in.ObjectKey
	} else {
		playbackRef = in.ExternalURL
	}
	var id uuid.UUID
	err := r.pool.QueryRow(ctx, `
		INSERT INTO media_assets
			(creator_id, media_type, title, description, genre, album_id, track_number,
			 duration_sec, visibility, transcode_status, hls_master_url, cover_url,
			 object_key, cover_object_key, content_type, size_bytes, language)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
		RETURNING id`,
		creatorID, in.MediaType, in.Title, in.Description, in.Genre, in.AlbumID, in.TrackNumber,
		in.DurationSec, in.Access, in.Status, playbackRef, in.CoverURL,
		objectKey, in.CoverObjectKey, in.ContentType, in.SizeBytes, in.Language).Scan(&id)
	if err != nil {
		// Pre-migration-010 schema (no language column, draft not in
		// the status check): register exactly as before.
		status := in.Status
		if status == "draft" || status == "rejected" {
			status = "uploading"
		}
		err = r.pool.QueryRow(ctx, `
			INSERT INTO media_assets
				(creator_id, media_type, title, description, genre, album_id, track_number,
				 duration_sec, visibility, transcode_status, hls_master_url, cover_url,
				 object_key, cover_object_key, content_type, size_bytes)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
			RETURNING id`,
			creatorID, in.MediaType, in.Title, in.Description, in.Genre, in.AlbumID, in.TrackNumber,
			in.DurationSec, in.Access, status, playbackRef, in.CoverURL,
			objectKey, in.CoverObjectKey, in.ContentType, in.SizeBytes).Scan(&id)
		if err != nil {
			return nil, err
		}
	}
	asset, err := r.FindByID(ctx, id)
	if err == nil {
		asset.Language = in.Language
	}
	return asset, err
}

// DeleteContent removes one of the creator's own assets and returns it
// so the caller can delete the storage objects behind it. ErrNotFound
// when the asset does not exist or belongs to someone else (no
// existence leak).
func (r *Repository) DeleteContent(ctx context.Context, creatorID, assetID uuid.UUID) (*Asset, error) {
	asset, err := r.FindByID(ctx, assetID)
	if err != nil || asset.CreatorID != creatorID {
		return nil, ErrNotFound
	}
	tag, err := r.pool.Exec(ctx,
		`DELETE FROM media_assets WHERE id = $1 AND creator_id = $2`, assetID, creatorID)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	return asset, nil
}

// ---- Creator albums (music) ----

// AlbumInput is a studio album creation; CoverObjectKey is a verified
// poster upload; CoverURL stores the same object key.
type AlbumInput struct {
	Title          string
	Genre          string
	CoverURL       *string
	CoverObjectKey *string
	ReleaseDate    *string // YYYY-MM-DD
}

func (r *Repository) CreateAlbum(ctx context.Context, creatorID uuid.UUID, in AlbumInput) (*Album, error) {
	var a Album
	a.Tracks = []Asset{}
	err := r.pool.QueryRow(ctx, `
		INSERT INTO albums (creator_id, title, genre, cover_url, cover_object_key, release_date)
		VALUES ($1, $2, $3, $4, $5, $6::date)
		RETURNING id, creator_id, title, genre, cover_url, cover_object_key, release_date, created_at`,
		creatorID, in.Title, in.Genre, in.CoverURL, in.CoverObjectKey, in.ReleaseDate).
		Scan(&a.ID, &a.CreatorID, &a.Title, &a.Genre, &a.CoverURL, &a.CoverObjectKey, &a.ReleaseDate, &a.CreatedAt)
	if err != nil {
		return nil, err
	}
	a.CoverURL = r.resolveCoverURL(a.CoverURL, a.CoverObjectKey)
	return &a, nil
}

// AlbumOwnedBy reports whether the album exists and belongs to the
// creator — content registration must not attach tracks to someone
// else's album.
func (r *Repository) AlbumOwnedBy(ctx context.Context, creatorID, albumID uuid.UUID) (bool, error) {
	var owned bool
	err := r.pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM albums WHERE id = $1 AND creator_id = $2)`,
		albumID, creatorID).Scan(&owned)
	return owned, err
}

// DeleteAlbum removes one of the creator's own albums (its tracks keep
// existing with album_id NULL via the FK) and returns it so the caller
// can delete the cover object. ErrNotFound when not owned.
func (r *Repository) DeleteAlbum(ctx context.Context, creatorID, albumID uuid.UUID) (*Album, error) {
	var a Album
	a.Tracks = []Asset{}
	err := r.pool.QueryRow(ctx, `
		DELETE FROM albums WHERE id = $1 AND creator_id = $2
		RETURNING id, creator_id, title, genre, cover_url, cover_object_key, release_date, created_at`,
		albumID, creatorID).
		Scan(&a.ID, &a.CreatorID, &a.Title, &a.Genre, &a.CoverURL, &a.CoverObjectKey, &a.ReleaseDate, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// ---- GET /music catalog sections ----
//
// /music used to be a bare []Asset of published public tracks, so the
// music page's albums/artists/playlists sections were always empty. It
// now returns {tracks, albums, artists, playlists}: the track objects
// keep every existing Asset field unchanged, and each section only
// carries rows backed by published public tracks (an album/artist/
// playlist with nothing playable is not a catalog entry). Section rows
// carry the names the frontend adapter reads (creator_name/stage_name/
// handle/avatar_url/follower_count/verified_badge, asset_ids, and
// track/album refs whose ids become trackIds/albumIds).

type TrackRef struct {
	ID    uuid.UUID `json:"id"`
	Title string    `json:"title"`
}

type AlbumRef struct {
	ID    uuid.UUID `json:"id"`
	Title string    `json:"title"`
}

type AlbumSummary struct {
	ID            uuid.UUID `json:"id"`
	CreatorID     uuid.UUID `json:"creator_id"`
	Title         string    `json:"title"`
	Genre         string    `json:"genre"`
	CoverURL      *string   `json:"cover_url,omitempty"`
	ReleaseDate   *string   `json:"release_date,omitempty"`
	CreatedAt     string    `json:"created_at"`
	CreatorName   string    `json:"creator_name"`
	CreatorHandle string    `json:"creator_handle"`
	// Handle mirrors CreatorHandle under the name the frontend
	// album adapter reads for artistHandle.
	Handle string `json:"handle,omitempty"`
	// TrackCount is the number of published public/subscriber tracks
	// on the album (the same tracks the refs below list).
	TrackCount int        `json:"track_count"`
	Tracks     []TrackRef `json:"tracks"`
}

type ArtistSummary struct {
	ID            uuid.UUID  `json:"id"`
	Handle        string     `json:"handle"`
	StageName     string     `json:"stage_name"`
	Name          string     `json:"name"`
	AvatarURL     *string    `json:"avatar_url,omitempty"`
	BannerURL     *string    `json:"banner_url,omitempty"`
	Category      string     `json:"category,omitempty"`
	Bio           *string    `json:"bio,omitempty"`
	FollowerCount int        `json:"follower_count"`
	VerifiedBadge bool       `json:"verified_badge"`
	Tracks        []TrackRef `json:"tracks"`
	Albums        []AlbumRef `json:"albums"`
}

type PlaylistSummary struct {
	ID          uuid.UUID   `json:"id"`
	UserID      uuid.UUID   `json:"user_id"`
	Title       string      `json:"title"`
	Description *string     `json:"description,omitempty"`
	CoverURL    *string     `json:"cover_url,omitempty"`
	IsPublic    bool        `json:"is_public"`
	OwnerName   string      `json:"owner_name"`
	CreatedAt   string      `json:"created_at"`
	UpdatedAt   string      `json:"updated_at"`
	AssetIDs    []uuid.UUID `json:"asset_ids"`
	// TrackCount is the number of published public tracks in the
	// playlist; featured ordering ranks by it.
	TrackCount int        `json:"track_count"`
	Tracks     []TrackRef `json:"tracks"`
}

// MusicCatalog is the GET /music response: every music-home section
// in one call. Every section is a JSON array ([] when empty, never
// null). tracks/albums/artists/playlists keep their original shapes
// and ordering; the later sections are additive:
//   - latest_albums: albums by created_at DESC (newest added first)
//   - trending: tracks by play_count DESC (real counted plays)
//   - new_releases: newest tracks (the head of tracks)
//   - featured: is_featured tracks by play_count ([] until set)
//   - genres: genre cards with counts (GET /music/genres shape)
//   - recommendations: personal when signed in (liked/recent
//     artists+genres first), trending for guests;
//     recommendations_based_on says which ("personal" | "trending")
type MusicCatalog struct {
	Tracks                 []Asset           `json:"tracks"`
	Albums                 []AlbumSummary    `json:"albums"`
	Artists                []ArtistSummary   `json:"artists"`
	Playlists              []PlaylistSummary `json:"playlists"`
	LatestAlbums           []AlbumSummary    `json:"latest_albums"`
	Trending               []Asset           `json:"trending"`
	NewReleases            []Asset           `json:"new_releases"`
	Featured               []Asset           `json:"featured"`
	Genres                 []GenreSummary    `json:"genres"`
	Recommendations        []Asset           `json:"recommendations"`
	RecommendationsBasedOn string            `json:"recommendations_based_on"`
}

// ensureSections replaces nil sections with empty slices so the
// frontend can map every section without null checks.
func (c *MusicCatalog) ensureSections() {
	if c.Tracks == nil {
		c.Tracks = []Asset{}
	}
	if c.Albums == nil {
		c.Albums = []AlbumSummary{}
	}
	if c.Artists == nil {
		c.Artists = []ArtistSummary{}
	}
	if c.Playlists == nil {
		c.Playlists = []PlaylistSummary{}
	}
	if c.LatestAlbums == nil {
		c.LatestAlbums = []AlbumSummary{}
	}
	if c.Trending == nil {
		c.Trending = []Asset{}
	}
	if c.NewReleases == nil {
		c.NewReleases = []Asset{}
	}
	if c.Featured == nil {
		c.Featured = []Asset{}
	}
	if c.Genres == nil {
		c.Genres = []GenreSummary{}
	}
	if c.Recommendations == nil {
		c.Recommendations = []Asset{}
	}
	if c.RecommendationsBasedOn == "" {
		c.RecommendationsBasedOn = "trending"
	}
}

const publishedPublicTrack = `m.media_type = 'track' AND m.transcode_status = 'published' AND m.visibility IN ('public', 'subscribers')`

// musicSectionSize is how many rows each additive /music section
// carries; the original tracks/albums/artists/playlists sections keep
// the caller's limit.
const musicSectionSize = 12

// MusicCatalog loads every /music section. userID is the OptionalAuth
// caller (nil for guests) and only personalises recommendations.
// Each section only carries rows backed by published public tracks
// (an album/artist/playlist with nothing playable is not a catalog
// entry).
func (r *Repository) MusicCatalog(ctx context.Context, limit int, userID *uuid.UUID) (MusicCatalog, error) {
	var catalog MusicCatalog
	var err error
	if catalog.Tracks, err = r.ListMusic(ctx, limit); err != nil {
		return MusicCatalog{}, err
	}
	if catalog.Albums, err = r.ListAlbums(ctx, AlbumListFilter{Sort: "release", Limit: limit}); err != nil {
		return MusicCatalog{}, err
	}
	if catalog.LatestAlbums, err = r.ListAlbums(ctx, AlbumListFilter{Sort: "latest", Limit: musicSectionSize}); err != nil {
		return MusicCatalog{}, err
	}
	if catalog.Artists, err = r.ListArtists(ctx, "", limit, 0); err != nil {
		return MusicCatalog{}, err
	}
	if catalog.Playlists, err = r.ListPublicPlaylists(ctx, "latest", limit, 0); err != nil {
		return MusicCatalog{}, err
	}
	if catalog.Trending, err = r.TrendingTracks(ctx, "", musicSectionSize, 0); err != nil {
		return MusicCatalog{}, err
	}
	if catalog.Featured, err = r.FeaturedTracks(ctx, musicSectionSize); err != nil {
		return MusicCatalog{}, err
	}
	if catalog.Genres, err = r.Genres(ctx); err != nil {
		return MusicCatalog{}, err
	}
	// New releases are the head of the newest-first tracks section;
	// no second query for the same rows.
	catalog.NewReleases = catalog.Tracks
	if len(catalog.NewReleases) > musicSectionSize {
		catalog.NewReleases = catalog.NewReleases[:musicSectionSize]
	}
	if userID != nil {
		recs, basedOn, err := r.Recommendations(ctx, userID, musicSectionSize)
		if err != nil {
			return MusicCatalog{}, err
		}
		catalog.Recommendations = recs
		catalog.RecommendationsBasedOn = basedOn
	} else {
		// Guests get trending as recommendations; reuse the section
		// already loaded instead of querying it again.
		catalog.Recommendations = catalog.Trending
		catalog.RecommendationsBasedOn = "trending"
	}
	catalog.ensureSections()
	return catalog, nil
}

// AlbumListFilter drives GET /albums and the /music album sections.
// Sort is "latest" (created_at DESC, the latest-albums section) or
// "release" (release_date DESC, the original albums section);
// anything else means "latest". Genre and Query (title/artist
// search) match case-insensitively; empty means no filter.
type AlbumListFilter struct {
	Genre  string
	Query  string
	Sort   string
	Limit  int
	Offset int
}

// ListAlbums returns albums that have at least one published
// public/subscriber track, with their track refs and counts. Cover
// object keys are resolved to display URLs here and never exposed.
func (r *Repository) ListAlbums(ctx context.Context, f AlbumListFilter) ([]AlbumSummary, error) {
	order := `a.created_at DESC`
	if f.Sort == "release" {
		order = `a.release_date DESC NULLS LAST, a.created_at DESC`
	}
	rows, err := r.pool.Query(ctx, `
		SELECT a.id, a.creator_id, a.title, a.genre, a.cover_url, a.cover_object_key,
		       a.release_date::text, a.created_at::text,
		       COALESCE(cp.stage_name, u.full_name, ''), COALESCE(u.handle, ''),
		       (SELECT COUNT(*) FROM media_assets m
		        WHERE m.album_id = a.id AND `+publishedPublicTrack+`)
		FROM albums a
		JOIN users u ON u.id = a.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = a.creator_id
		WHERE EXISTS (
			SELECT 1 FROM media_assets m
			WHERE m.album_id = a.id AND `+publishedPublicTrack+`
		)
		  AND ($1 = '' OR lower(a.genre) = lower($1))
		  AND ($2 = '' OR a.title ILIKE $2 ESCAPE '\'
		       OR COALESCE(cp.stage_name, u.full_name, '') ILIKE $2 ESCAPE '\'
		       OR COALESCE(u.handle, '') ILIKE $2 ESCAPE '\')
		ORDER BY `+order+`
		LIMIT $3 OFFSET $4`, f.Genre, likePattern(f.Query), f.Limit, f.Offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	albums := []AlbumSummary{}
	ids := []uuid.UUID{}
	for rows.Next() {
		var a AlbumSummary
		var coverObjectKey *string
		a.Tracks = []TrackRef{}
		if err := rows.Scan(&a.ID, &a.CreatorID, &a.Title, &a.Genre, &a.CoverURL, &coverObjectKey,
			&a.ReleaseDate, &a.CreatedAt, &a.CreatorName, &a.CreatorHandle, &a.TrackCount); err != nil {
			return nil, err
		}
		a.CoverURL = r.resolveCoverURL(a.CoverURL, coverObjectKey)
		a.Handle = a.CreatorHandle
		albums = append(albums, a)
		ids = append(ids, a.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return albums, nil
	}
	refs, err := r.albumTrackRefs(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range albums {
		if tracks, ok := refs[albums[i].ID]; ok {
			albums[i].Tracks = tracks
		}
	}
	return albums, nil
}

func (r *Repository) albumTrackRefs(ctx context.Context, albumIDs []uuid.UUID) (map[uuid.UUID][]TrackRef, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT m.album_id, m.id, m.title
		FROM media_assets m
		WHERE m.album_id = ANY($1) AND `+publishedPublicTrack+`
		ORDER BY m.album_id, m.track_number ASC NULLS LAST, m.created_at ASC`, albumIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refs := map[uuid.UUID][]TrackRef{}
	for rows.Next() {
		var albumID uuid.UUID
		var ref TrackRef
		if err := rows.Scan(&albumID, &ref.ID, &ref.Title); err != nil {
			return nil, err
		}
		refs[albumID] = append(refs[albumID], ref)
	}
	return refs, rows.Err()
}

// ListArtists returns creators with at least one published track,
// most-followed first (GET /music/artists, the /music artists
// section, music search when query is set).
func (r *Repository) ListArtists(ctx context.Context, query string, limit, offset int) ([]ArtistSummary, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT u.id, COALESCE(u.handle, ''),
		       COALESCE(cp.stage_name, u.full_name, ''), u.full_name,
		       u.avatar_url, cp.banner_url, COALESCE(cp.category, ''),
		       cp.bio, COALESCE(cp.follower_count, 0),
		       COALESCE(cp.verified_badge, false)
		FROM users u
		LEFT JOIN creator_profiles cp ON cp.user_id = u.id
		WHERE EXISTS (
			SELECT 1 FROM media_assets m
			WHERE m.creator_id = u.id AND `+publishedPublicTrack+`
		)
		  AND ($1 = '' OR COALESCE(cp.stage_name, u.full_name, '') ILIKE $1 ESCAPE '\'
		       OR COALESCE(u.handle, '') ILIKE $1 ESCAPE '\')
		ORDER BY COALESCE(cp.follower_count, 0) DESC, COALESCE(cp.stage_name, u.full_name)
		LIMIT $2 OFFSET $3`, likePattern(query), limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	artists := []ArtistSummary{}
	ids := []uuid.UUID{}
	for rows.Next() {
		var a ArtistSummary
		a.Tracks = []TrackRef{}
		a.Albums = []AlbumRef{}
		if err := rows.Scan(&a.ID, &a.Handle, &a.StageName, &a.Name,
			&a.AvatarURL, &a.BannerURL, &a.Category, &a.Bio,
			&a.FollowerCount, &a.VerifiedBadge); err != nil {
			return nil, err
		}
		a.AvatarURL = r.imageURL(a.AvatarURL)
		a.BannerURL = r.imageURL(a.BannerURL)
		artists = append(artists, a)
		ids = append(ids, a.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return artists, nil
	}
	trackRefs, err := r.creatorTrackRefs(ctx, ids)
	if err != nil {
		return nil, err
	}
	albumRefs, err := r.creatorAlbumRefs(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range artists {
		if tracks, ok := trackRefs[artists[i].ID]; ok {
			artists[i].Tracks = tracks
		}
		if albums, ok := albumRefs[artists[i].ID]; ok {
			artists[i].Albums = albums
		}
	}
	return artists, nil
}

func (r *Repository) creatorTrackRefs(ctx context.Context, creatorIDs []uuid.UUID) (map[uuid.UUID][]TrackRef, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT m.creator_id, m.id, m.title
		FROM media_assets m
		WHERE m.creator_id = ANY($1) AND `+publishedPublicTrack+`
		ORDER BY m.creator_id, m.play_count DESC, m.created_at DESC`, creatorIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refs := map[uuid.UUID][]TrackRef{}
	for rows.Next() {
		var creatorID uuid.UUID
		var ref TrackRef
		if err := rows.Scan(&creatorID, &ref.ID, &ref.Title); err != nil {
			return nil, err
		}
		refs[creatorID] = append(refs[creatorID], ref)
	}
	return refs, rows.Err()
}

func (r *Repository) creatorAlbumRefs(ctx context.Context, creatorIDs []uuid.UUID) (map[uuid.UUID][]AlbumRef, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT a.creator_id, a.id, a.title
		FROM albums a
		WHERE a.creator_id = ANY($1) AND EXISTS (
			SELECT 1 FROM media_assets m
			WHERE m.album_id = a.id AND `+publishedPublicTrack+`
		)
		ORDER BY a.creator_id, a.release_date DESC NULLS LAST, a.created_at DESC`, creatorIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refs := map[uuid.UUID][]AlbumRef{}
	for rows.Next() {
		var creatorID uuid.UUID
		var ref AlbumRef
		if err := rows.Scan(&creatorID, &ref.ID, &ref.Title); err != nil {
			return nil, err
		}
		refs[creatorID] = append(refs[creatorID], ref)
	}
	return refs, rows.Err()
}

// ListPublicPlaylists returns public playlists containing at least
// one published track (GET /playlists, GET /music/playlists, the
// /music playlists section). Sort "featured" ranks by published
// track count then recency — there is no editorial featured flag on
// playlists, so most-content-first is the honest featured order;
// anything else is "latest" (updated_at DESC, the original order).
// Only published public tracks are listed in the refs, so a public
// playlist never leaks private/unpublished track ids/titles.
func (r *Repository) ListPublicPlaylists(ctx context.Context, sort string, limit, offset int) ([]PlaylistSummary, error) {
	order := `p.updated_at DESC`
	if sort == "featured" {
		order = `track_count DESC, p.updated_at DESC`
	}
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
			WHERE pt.playlist_id = p.id AND `+publishedPublicTrack+`
		)
		ORDER BY `+order+`
		LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	playlists := []PlaylistSummary{}
	ids := []uuid.UUID{}
	for rows.Next() {
		var p PlaylistSummary
		p.AssetIDs = []uuid.UUID{}
		p.Tracks = []TrackRef{}
		if err := rows.Scan(&p.ID, &p.UserID, &p.Title, &p.Description,
			&p.CoverURL, &p.IsPublic, &p.OwnerName, &p.CreatedAt, &p.UpdatedAt, &p.TrackCount); err != nil {
			return nil, err
		}
		// A playlist cover stored as an object key resolves like any
		// other cover; the bare key never goes out.
		p.CoverURL = r.resolveCoverURL(p.CoverURL, nil)
		playlists = append(playlists, p)
		ids = append(ids, p.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return playlists, nil
	}
	refRows, err := r.pool.Query(ctx, `
		SELECT pt.playlist_id, m.id, m.title
		FROM playlist_tracks pt
		JOIN media_assets m ON m.id = pt.asset_id
		WHERE pt.playlist_id = ANY($1) AND `+publishedPublicTrack+`
		ORDER BY pt.playlist_id, pt.position ASC`, ids)
	if err != nil {
		return nil, err
	}
	defer refRows.Close()
	refs := map[uuid.UUID][]TrackRef{}
	for refRows.Next() {
		var playlistID uuid.UUID
		var ref TrackRef
		if err := refRows.Scan(&playlistID, &ref.ID, &ref.Title); err != nil {
			return nil, err
		}
		refs[playlistID] = append(refs[playlistID], ref)
	}
	if err := refRows.Err(); err != nil {
		return nil, err
	}
	for i := range playlists {
		if tracks, ok := refs[playlists[i].ID]; ok {
			playlists[i].Tracks = tracks
			for _, track := range tracks {
				playlists[i].AssetIDs = append(playlists[i].AssetIDs, track.ID)
			}
		}
	}
	return playlists, nil
}

// likePattern turns a user search string into a safe ILIKE pattern
// ("" stays "", which the queries above treat as "no filter").
// Wildcards in the input are escaped so searching for "100%" does
// not quietly become a match-everything pattern.
func likePattern(q string) string {
	q = strings.TrimSpace(q)
	if q == "" {
		return ""
	}
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(q) + "%"
}
