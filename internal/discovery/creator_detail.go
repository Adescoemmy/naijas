package discovery

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// Content sections for GET /creators/{handle}. The summary shapes are
// defined locally instead of reusing event.EventSummary / media.Asset /
// liveroom.RoomView: those packages' routes import creator (and the
// discovery handler already imports all three), so keeping the profile
// queries here avoids an import cycle and lets each section carry only
// the fields a profile card needs. Column names follow
// migrations/001_full_schema.sql (002/003 add nothing used here, so the
// endpoint works before they run).

// CreatorStats holds real row counts for the profile header. The
// filters match the sections below: public-facing event statuses,
// published+public media, all of the creator's albums.
type CreatorStats struct {
	EventsCount int `json:"events_count"`
	TracksCount int `json:"tracks_count"`
	VideosCount int `json:"videos_count"` // video + replay media
	AlbumsCount int `json:"albums_count"`
	PostsCount  int `json:"posts_count"` // forum_posts by the creator
	// Profile header metrics (CreatorProfile design): posts + public
	// live sessions, forum reposts (forum share_count), all shares
	// (forum/event/media/room share_count) and media playbacks.
	PostsLiveSessionsCount int64 `json:"posts_live_sessions_count"`
	RepostsCount           int64 `json:"reposts_count"`
	SharesCount            int64 `json:"shares_count"`
	PlaybacksCount         int64 `json:"playbacks_count"`
}

// CreatorEventSummary is one event card on the profile. ViewerCount is
// the highest viewer_count among the event's live rooms (events has no
// viewer column of its own); 0 when no room exists yet.
type CreatorEventSummary struct {
	ID            uuid.UUID  `json:"id"`
	CreatorID     uuid.UUID  `json:"creator_id"`
	Slug          string     `json:"slug"`
	Title         string     `json:"title"`
	Category      string     `json:"category"`
	PosterURL     *string    `json:"poster_url,omitempty"`
	Status        string     `json:"status"`
	StartsAt      time.Time  `json:"starts_at"`
	EndsAt        *time.Time `json:"ends_at,omitempty"`
	ViewerCount   int        `json:"viewer_count"`
	WaitlistCount int        `json:"waitlist_count"`
	IsFeatured    bool       `json:"is_featured"`
}

// CreatorBroadcast is one live/recent room card. live_rooms has no
// poster column, so PosterURL is the linked event's poster, else the
// creator's banner (same fallback as liveroom.RoomView); ThumbnailURL
// mirrors it for card components that read `thumbnail_url`.
type CreatorBroadcast struct {
	ID              uuid.UUID  `json:"id"`
	CreatorID       uuid.UUID  `json:"creator_id"`
	EventID         *uuid.UUID `json:"event_id"`
	Title           string     `json:"title"`
	Category        string     `json:"category"`
	Status          string     `json:"status"`
	ViewerCount     int        `json:"viewer_count"`
	PeakViewerCount int        `json:"peak_viewer_count"`
	PosterURL       *string    `json:"poster_url,omitempty"`
	ThumbnailURL    *string    `json:"thumbnail_url,omitempty"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
	EndedAt         *time.Time `json:"ended_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
}

// CreatorMediaSummary is one track or video/replay card. CoverURL is
// media_assets.cover_url; PosterURL and ThumbnailURL mirror it so track
// cards (poster) and video cards (thumbnail) can each read their name.
type CreatorMediaSummary struct {
	ID           uuid.UUID  `json:"id"`
	CreatorID    uuid.UUID  `json:"creator_id"`
	MediaType    string     `json:"media_type"` // track | video | replay
	Title        string     `json:"title"`
	Genre        *string    `json:"genre,omitempty"`
	AlbumID      *uuid.UUID `json:"album_id,omitempty"`
	CoverURL     *string    `json:"cover_url,omitempty"`
	PosterURL    *string    `json:"poster_url,omitempty"`
	ThumbnailURL *string    `json:"thumbnail_url,omitempty"`
	DurationSec  *int       `json:"duration_sec,omitempty"`
	PlayCount    int64      `json:"play_count"`
	CreatedAt    time.Time  `json:"created_at"`
}

// CreatorAlbumSummary is one album card; TrackCount counts the album's
// published, public tracks (what a visitor can actually play).
type CreatorAlbumSummary struct {
	ID          uuid.UUID  `json:"id"`
	CreatorID   uuid.UUID  `json:"creator_id"`
	Title       string     `json:"title"`
	Genre       string     `json:"genre"`
	CoverURL    *string    `json:"cover_url,omitempty"`
	ReleaseDate *time.Time `json:"release_date,omitempty"`
	TrackCount  int        `json:"track_count"`
	CreatedAt   time.Time  `json:"created_at"`
}

const creatorSectionLimit = 12

// publicEventStatuses are the event statuses a visitor may see on a
// profile — everything except draft/archived/terminated.
const publicEventStatuses = `('live', 'starting_soon', 'scheduled', 'replay_available', 'ended')`

// ensureSections guarantees every section serializes as [] rather than
// null, keeps live_rooms aliased to broadcasts, and derives is_live
// from live_room_id so the two can never disagree.
func (c *CreatorDetail) ensureSections() {
	if c.Events == nil {
		c.Events = []CreatorEventSummary{}
	}
	if c.Broadcasts == nil {
		c.Broadcasts = []CreatorBroadcast{}
	}
	c.LiveRooms = c.Broadcasts
	if c.Tracks == nil {
		c.Tracks = []CreatorMediaSummary{}
	}
	if c.Albums == nil {
		c.Albums = []CreatorAlbumSummary{}
	}
	if c.Videos == nil {
		c.Videos = []CreatorMediaSummary{}
	}
	if c.Posts == nil {
		c.Posts = []CreatorPost{}
	}
	if c.SuggestedCreators == nil {
		c.SuggestedCreators = []CreatorSummary{}
	}
	c.IsLive = c.LiveRoomID != nil
}

// loadCreatorSections fills following_count, live state, stats and the
// content sections for an already-loaded profile.
func (r *Repository) loadCreatorSections(ctx context.Context, c *CreatorDetail) error {
	if err := r.loadCreatorCounts(ctx, c); err != nil {
		return err
	}
	var err error
	if c.Events, err = r.creatorEvents(ctx, c.UserID); err != nil {
		return err
	}
	if c.Broadcasts, err = r.creatorBroadcasts(ctx, c.UserID); err != nil {
		return err
	}
	if c.Tracks, err = r.creatorMedia(ctx, c.UserID, `m.media_type = 'track'`); err != nil {
		return err
	}
	if c.Videos, err = r.creatorMedia(ctx, c.UserID, `m.media_type IN ('video', 'replay')`); err != nil {
		return err
	}
	if c.Albums, err = r.creatorAlbums(ctx, c.UserID); err != nil {
		return err
	}
	if c.Posts, err = r.creatorPosts(ctx, c.UserID); err != nil {
		return err
	}
	if c.SuggestedCreators, err = r.suggestedCreators(ctx, c); err != nil {
		return err
	}
	return nil
}

// loadCreatorCounts reads following_count, the current live room and
// the stats counts in one round trip.
func (r *Repository) loadCreatorCounts(ctx context.Context, c *CreatorDetail) error {
	return r.pool.QueryRow(ctx, `
		SELECT
			(SELECT COUNT(*) FROM creator_follows WHERE follower_id = $1),
			(SELECT lr.id FROM live_rooms lr
			  WHERE lr.creator_id = $1 AND lr.status = 'live' AND lr.audience = 'public'
			  ORDER BY lr.viewer_count DESC, lr.created_at DESC LIMIT 1),
			(SELECT COUNT(*) FROM events
			  WHERE creator_id = $1 AND status IN `+publicEventStatuses+`),
			(SELECT COUNT(*) FROM media_assets
			  WHERE creator_id = $1 AND media_type = 'track'
			    AND transcode_status = 'published' AND visibility = 'public'),
			(SELECT COUNT(*) FROM media_assets
			  WHERE creator_id = $1 AND media_type IN ('video', 'replay')
			    AND transcode_status = 'published' AND visibility = 'public'),
			(SELECT COUNT(*) FROM albums WHERE creator_id = $1),
			(SELECT COUNT(*) FROM forum_posts WHERE author_id = $1),
			(SELECT COUNT(*) FROM forum_posts WHERE author_id = $1)
				+ (SELECT COUNT(*) FROM live_rooms
					WHERE creator_id = $1 AND audience = 'public'
						AND status IN ('live', 'offline', 'ended')),
			(SELECT COALESCE(SUM(share_count), 0) FROM forum_posts WHERE author_id = $1),
			(SELECT COALESCE(SUM(share_count), 0) FROM forum_posts WHERE author_id = $1)
				+ (SELECT COALESCE(SUM(share_count), 0) FROM events WHERE creator_id = $1)
				+ (SELECT COALESCE(SUM(share_count), 0) FROM media_assets WHERE creator_id = $1)
				+ (SELECT COALESCE(SUM(share_count), 0) FROM live_rooms WHERE creator_id = $1),
			(SELECT COALESCE(SUM(play_count), 0) FROM media_assets WHERE creator_id = $1)`,
		c.UserID).Scan(
		&c.FollowingCount, &c.LiveRoomID,
		&c.Stats.EventsCount, &c.Stats.TracksCount,
		&c.Stats.VideosCount, &c.Stats.AlbumsCount, &c.Stats.PostsCount,
		&c.Stats.PostsLiveSessionsCount, &c.Stats.RepostsCount,
		&c.Stats.SharesCount, &c.Stats.PlaybacksCount,
	)
}

// creatorEvents lists live first, then starting-soon/scheduled by start
// time, then replay/ended most recent first.
func (r *Repository) creatorEvents(ctx context.Context, creatorID uuid.UUID) ([]CreatorEventSummary, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT e.id, e.creator_id, e.slug, e.title, e.category, e.poster_url,
		       e.status, e.starts_at, e.ends_at,
		       COALESCE((SELECT MAX(lr.viewer_count) FROM live_rooms lr
		                  WHERE lr.event_id = e.id), 0),
		       e.waitlist_count, e.is_featured
		FROM events e
		WHERE e.creator_id = $1 AND e.status IN `+publicEventStatuses+`
		ORDER BY CASE e.status
		           WHEN 'live' THEN 0
		           WHEN 'starting_soon' THEN 1
		           WHEN 'scheduled' THEN 2
		           ELSE 3
		         END,
		         CASE WHEN e.status IN ('starting_soon', 'scheduled')
		              THEN e.starts_at END ASC,
		         e.starts_at DESC
		LIMIT $2`, creatorID, creatorSectionLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	events := []CreatorEventSummary{}
	for rows.Next() {
		var e CreatorEventSummary
		if err := rows.Scan(
			&e.ID, &e.CreatorID, &e.Slug, &e.Title, &e.Category, &e.PosterURL,
			&e.Status, &e.StartsAt, &e.EndsAt, &e.ViewerCount,
			&e.WaitlistCount, &e.IsFeatured,
		); err != nil {
			return nil, err
		}
		e.PosterURL = r.imageURL(e.PosterURL)
		events = append(events, e)
	}
	return events, rows.Err()
}

// creatorBroadcasts lists public rooms, live first then most recent;
// terminated rooms are moderation state, not profile content.
func (r *Repository) creatorBroadcasts(ctx context.Context, creatorID uuid.UUID) ([]CreatorBroadcast, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT lr.id, lr.creator_id, lr.event_id, lr.title, lr.category,
		       lr.status, lr.viewer_count, lr.peak_viewer_count,
		       e.poster_url, cp.banner_url,
		       lr.started_at, lr.ended_at, lr.created_at
		FROM live_rooms lr
		LEFT JOIN events e ON e.id = lr.event_id
		LEFT JOIN creator_profiles cp ON cp.user_id = lr.creator_id
		WHERE lr.creator_id = $1 AND lr.audience = 'public'
		  AND lr.status IN ('live', 'offline', 'ended')
		  AND lr.archived_at IS NULL AND lr.deleted_at IS NULL
		ORDER BY (lr.status = 'live') DESC,
		         COALESCE(lr.started_at, lr.created_at) DESC
		LIMIT $2`, creatorID, creatorSectionLimit)
	if err != nil {
		// Pre-migration-017 schema: no archive columns yet.
		rows, err = r.pool.Query(ctx, `
			SELECT lr.id, lr.creator_id, lr.event_id, lr.title, lr.category,
			       lr.status, lr.viewer_count, lr.peak_viewer_count,
			       e.poster_url, cp.banner_url,
			       lr.started_at, lr.ended_at, lr.created_at
			FROM live_rooms lr
			LEFT JOIN events e ON e.id = lr.event_id
			LEFT JOIN creator_profiles cp ON cp.user_id = lr.creator_id
			WHERE lr.creator_id = $1 AND lr.audience = 'public'
			  AND lr.status IN ('live', 'offline', 'ended')
			ORDER BY (lr.status = 'live') DESC,
			         COALESCE(lr.started_at, lr.created_at) DESC
			LIMIT $2`, creatorID, creatorSectionLimit)
		if err != nil {
			return nil, err
		}
	}
	defer rows.Close()

	broadcasts := []CreatorBroadcast{}
	for rows.Next() {
		var b CreatorBroadcast
		var bannerURL *string
		if err := rows.Scan(
			&b.ID, &b.CreatorID, &b.EventID, &b.Title, &b.Category,
			&b.Status, &b.ViewerCount, &b.PeakViewerCount, &b.PosterURL, &bannerURL,
			&b.StartedAt, &b.EndedAt, &b.CreatedAt,
		); err != nil {
			return nil, err
		}
		// Event poster first, creator banner as fallback — resolved
		// in Go so a dead poster URL cannot shadow a real banner.
		b.PosterURL = r.imageURL(b.PosterURL)
		if b.PosterURL == nil {
			b.PosterURL = r.imageURL(bannerURL)
		}
		b.ThumbnailURL = b.PosterURL
		broadcasts = append(broadcasts, b)
	}
	return broadcasts, rows.Err()
}

// creatorMedia lists published, public media matching typeFilter (a
// fixed internal fragment, never user input), most played first.
func (r *Repository) creatorMedia(ctx context.Context, creatorID uuid.UUID, typeFilter string) ([]CreatorMediaSummary, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT m.id, m.creator_id, m.media_type, m.title, m.genre, m.album_id,
		       m.cover_url, m.cover_object_key, m.duration_sec, m.play_count, m.created_at
		FROM media_assets m
		WHERE m.creator_id = $1 AND `+typeFilter+`
		  AND m.transcode_status = 'published' AND m.visibility = 'public'
		ORDER BY m.play_count DESC, m.created_at DESC
		LIMIT $2`, creatorID, creatorSectionLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	media := []CreatorMediaSummary{}
	for rows.Next() {
		var m CreatorMediaSummary
		var coverObjectKey *string
		if err := rows.Scan(
			&m.ID, &m.CreatorID, &m.MediaType, &m.Title, &m.Genre, &m.AlbumID,
			&m.CoverURL, &coverObjectKey, &m.DurationSec, &m.PlayCount, &m.CreatedAt,
		); err != nil {
			return nil, err
		}
		m.CoverURL = r.imageWithKey(m.CoverURL, coverObjectKey)
		m.PosterURL = m.CoverURL
		m.ThumbnailURL = m.CoverURL
		media = append(media, m)
	}
	return media, rows.Err()
}

func (r *Repository) creatorAlbums(ctx context.Context, creatorID uuid.UUID) ([]CreatorAlbumSummary, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT a.id, a.creator_id, a.title, a.genre, a.cover_url, a.cover_object_key,
		       a.release_date, a.created_at,
		       (SELECT COUNT(*) FROM media_assets m
		         WHERE m.album_id = a.id AND m.media_type = 'track'
		           AND m.transcode_status = 'published' AND m.visibility = 'public')
		FROM albums a
		WHERE a.creator_id = $1
		ORDER BY a.created_at DESC
		LIMIT $2`, creatorID, creatorSectionLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	albums := []CreatorAlbumSummary{}
	for rows.Next() {
		var a CreatorAlbumSummary
		var coverObjectKey *string
		if err := rows.Scan(
			&a.ID, &a.CreatorID, &a.Title, &a.Genre, &a.CoverURL, &coverObjectKey,
			&a.ReleaseDate, &a.CreatedAt, &a.TrackCount,
		); err != nil {
			return nil, err
		}
		a.CoverURL = r.imageWithKey(a.CoverURL, coverObjectKey)
		albums = append(albums, a)
	}
	return albums, rows.Err()
}

// suggestedCreators picks other approved creators, same category first,
// then most-followed.
func (r *Repository) suggestedCreators(ctx context.Context, c *CreatorDetail) ([]CreatorSummary, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT `+creatorColumns+`
		FROM creator_profiles cp JOIN users u ON u.id = cp.user_id
		WHERE cp.kyc_status = 'approved' AND cp.user_id <> $1
		ORDER BY (cp.category = $2) DESC, cp.follower_count DESC
		LIMIT 3`, c.UserID, c.Category)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	creators := []CreatorSummary{}
	for rows.Next() {
		var s CreatorSummary
		if err := rows.Scan(&s.UserID, &s.Handle, &s.StageName, &s.Category, &s.AvatarURL, &s.VerifiedBadge, &s.FollowerCount, &s.BannerURL, &s.IsLive, &s.Kind, &s.Activity, &s.LiveRoomID); err != nil {
			return nil, err
		}
		r.resolveCreator(&s)
		creators = append(creators, s)
	}
	return creators, rows.Err()
}
