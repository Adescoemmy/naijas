package media

import (
	"time"

	"github.com/google/uuid"
)

// Type values match the CHECK constraint on media_assets.media_type.
const (
	TypeTrack  = "track"
	TypeVideo  = "video"
	TypeReplay = "replay"
)

type Asset struct {
	ID          uuid.UUID `json:"id"`
	CreatorID   uuid.UUID `json:"creator_id"`
	MediaType   string    `json:"media_type"`
	Title       string    `json:"title"`
	Description *string   `json:"description,omitempty"`
	Genre       *string   `json:"genre,omitempty"`
	// Language is the release language from Upload Content
	// (migration 010); nil on rows/catalogs that never set it.
	Language *string `json:"language,omitempty"`
	// Saved/Bookmarked are the caller's own state, filled on the
	// studio content list (saved_tracks / user_bookmarks).
	Saved       bool       `json:"saved"`
	Bookmarked  bool       `json:"bookmarked"`
	AlbumID     *uuid.UUID `json:"album_id,omitempty"`
	TrackNumber *int       `json:"track_number,omitempty"`
	DurationSec *int       `json:"duration_sec,omitempty"`
	// Visibility is the stored access level (public/unlisted/subscribers);
	// Access mirrors it under the name the studio upload form uses.
	Visibility string `json:"visibility"`
	Access     string `json:"access"`
	// Status is transcode_status (uploading/processing/published/failed).
	Status       string  `json:"status"`
	HLSMasterURL *string `json:"hls_master_url,omitempty"`
	// ObjectKey mirrors the stored playback/object reference so the studio
	// can round-trip the key it registered after a presigned upload.
	ObjectKey *string `json:"object_key,omitempty"`
	CoverURL  *string `json:"cover_url,omitempty"`
	// CoverObjectKey is the poster upload behind CoverURL (studio
	// round-trip + deletion); stripped from public catalog responses.
	CoverObjectKey *string `json:"cover_object_key,omitempty"`
	ContentType    *string `json:"content_type,omitempty"`
	SizeBytes      *int64  `json:"size_bytes,omitempty"`
	PlayCount      int64   `json:"play_count"`
	DownloadCount  int64   `json:"download_count"`
	// LikeCount is the saved_tracks total for this asset (the same
	// rows behind track likes, so video/replay likes persist the
	// same way); Liked is the caller's own state, filled on detail
	// and list responses for signed-in callers. ShareCount is
	// media_assets.share_count.
	LikeCount  int64 `json:"like_count"`
	Liked      bool  `json:"liked"`
	ShareCount int64 `json:"share_count"`
	// Creator identity for cards, joined from users/creator_profiles.
	CreatorName   string    `json:"creator_name,omitempty"`
	CreatorHandle string    `json:"creator_handle,omitempty"`
	CreatorAvatar *string   `json:"creator_avatar,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

type Album struct {
	ID        uuid.UUID `json:"id"`
	CreatorID uuid.UUID `json:"creator_id"`
	Title     string    `json:"title"`
	Genre     string    `json:"genre"`
	CoverURL  *string   `json:"cover_url,omitempty"`
	// CoverObjectKey is the uploaded album cover behind CoverURL.
	CoverObjectKey *string    `json:"cover_object_key,omitempty"`
	ReleaseDate    *time.Time `json:"release_date,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	Tracks         []Asset    `json:"tracks"`
	// Artist identity for the album header (detail only; list rows
	// leave these empty). Bio is the artist bio/location slot source.
	ArtistName          string  `json:"artist_name,omitempty"`
	ArtistHandle        string  `json:"artist_handle,omitempty"`
	ArtistAvatar        *string `json:"artist_avatar,omitempty"`
	ArtistBanner        *string `json:"artist_banner,omitempty"`
	ArtistCategory      string  `json:"artist_category,omitempty"`
	ArtistBio           *string `json:"artist_bio,omitempty"`
	ArtistFollowerCount int     `json:"artist_follower_count,omitempty"`
	ArtistVerified      bool    `json:"artist_verified,omitempty"`
	// Playlists featuring this album's tracks (detail only).
	Playlists []PlaylistSummary `json:"playlists,omitempty"`
}

type Playlist struct {
	ID          uuid.UUID `json:"id"`
	UserID      uuid.UUID `json:"user_id"`
	Title       string    `json:"title"`
	Description *string   `json:"description,omitempty"`
	CoverURL    *string   `json:"cover_url,omitempty"`
	IsPublic    bool      `json:"is_public"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type HistoryEntry struct {
	AssetID     uuid.UUID `json:"asset_id"`
	ProgressSec int       `json:"progress_sec"`
	Completed   bool      `json:"completed"`
	WatchedAt   time.Time `json:"watched_at"`
	// Display fields joined from media_assets/users so continue-watching
	// and library history can render without a second lookup. Additive:
	// the original four fields keep their names and shapes.
	Title         string  `json:"title,omitempty"`
	MediaType     string  `json:"media_type,omitempty"` // track | video | replay
	CoverURL      *string `json:"cover_url,omitempty"`
	DurationSec   *int    `json:"duration_sec,omitempty"`
	CreatorName   string  `json:"creator_name,omitempty"`
	CreatorHandle string  `json:"creator_handle,omitempty"`
}

// DownloadEntry is one offline_downloads row joined with its asset, for
// the library downloads section (GET /me/library "downloads").
type DownloadEntry struct {
	ID          uuid.UUID `json:"id"`
	AssetID     uuid.UUID `json:"asset_id"`
	Title       string    `json:"title"`
	MediaType   string    `json:"media_type"`
	CoverURL    *string   `json:"cover_url,omitempty"`
	CreatorName string    `json:"creator_name,omitempty"`
	DurationSec *int      `json:"duration_sec,omitempty"`
	SizeBytes   int64     `json:"size_bytes"`
	ExpiresAt   time.Time `json:"expires_at"`
	CreatedAt   time.Time `json:"created_at"`
}

// RecentlyPlayedEntry is one track in GET /me/recently-played: the
// full Asset fields (flattened) plus when this user last played it
// and how many counted plays they gave it (watch_history, 006).
type RecentlyPlayedEntry struct {
	Asset
	PlayedAt    time.Time `json:"played_at"`
	ProgressSec int       `json:"progress_sec"`
	Completed   bool      `json:"completed"`
	TimesPlayed int       `json:"times_played"`
}

// GenreSummary is one row of GET /music/genres: a genre that has at
// least one published track or album, with the counts a genre card
// needs. CoverURL is the most-played track's cover in that genre.
type GenreSummary struct {
	Genre       string  `json:"genre"`
	TrackCount  int64   `json:"track_count"`
	AlbumCount  int64   `json:"album_count"`
	ArtistCount int64   `json:"artist_count"`
	TotalPlays  int64   `json:"total_plays"`
	CoverURL    *string `json:"cover_url,omitempty"`
}
