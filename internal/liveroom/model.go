package liveroom

import (
	"time"

	"github.com/google/uuid"
)

// Status values match the CHECK constraint on live_rooms.status.
const (
	StatusOffline    = "offline"
	StatusLive       = "live"
	StatusEnded      = "ended"
	StatusTerminated = "terminated"
)

// Audience values match the CHECK constraint on live_rooms.audience.
const (
	AudiencePublic      = "public"
	AudienceFollowers   = "followers"
	AudienceSubscribers = "subscribers"
)

// LiveRoom mirrors the core columns of live_rooms.
type LiveRoom struct {
	ID         uuid.UUID  `json:"id"`
	CreatorID  uuid.UUID  `json:"creator_id"`
	EventID    *uuid.UUID `json:"event_id"`
	Title      string     `json:"title"`
	Category   string     `json:"category"`
	Audience   string     `json:"audience"`
	Status     string     `json:"status"`
	AllowGifts bool       `json:"allow_gifts"`
	// AllowComments/AllowShares/CoverURL are the Go Live Setup toggles
	// + Mobile Go Live cover (allow_comments 001/008, allow_shares and
	// cover_url migration 015). Only creation/broadcast queries fill
	// them; defaults read as allowed.
	AllowComments    bool    `json:"allow_comments"`
	AllowShares      bool    `json:"allow_shares"`
	CoverURL         *string `json:"cover_url,omitempty"`
	StageGoalCoins   int     `json:"stage_goal_coins"`
	StageRaisedCoins int     `json:"stage_raised_coins"`
	ViewerCount      int     `json:"viewer_count"`
	PeakViewerCount  int     `json:"peak_viewer_count"`
	LikeCount        int64   `json:"like_count"`
	PlaybackHLSURL   *string `json:"playback_hls_url,omitempty"`
	// ReplayOn is live_rooms.replay_on (migrations/003): whether the
	// creator wants the replay kept. Only view/broadcast queries fill it.
	ReplayOn  bool       `json:"replay_on"`
	StartedAt *time.Time `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// RoomView is the public live-room card/detail shape: the room plus host
// identity, poster and the caller's own state (policy/liked/bookmarked).
type RoomView struct {
	LiveRoom
	HostName   string  `json:"host_name"`
	HostHandle string  `json:"host_handle"`
	HostAvatar *string `json:"host_avatar,omitempty"`
	// PosterURL comes from the linked event's poster, else the creator's
	// banner. Image mirrors it for card components that read `image`.
	PosterURL      *string `json:"poster_url,omitempty"`
	Image          *string `json:"image,omitempty"`
	PolicyAccepted bool    `json:"policy_accepted"`
	Liked          bool    `json:"liked"`
	Bookmarked     bool    `json:"bookmarked"`
	// Following is whether the caller follows the room's creator
	// (the live viewer's follow button initial state); ShareCount
	// is live_rooms.share_count.
	Following  bool  `json:"following"`
	ShareCount int64 `json:"share_count"`
}
