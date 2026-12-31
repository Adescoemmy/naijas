package creator

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/media"
	"naija-stream-auth/internal/middleware"
)

// StudioProfile is GET/PATCH /creator/profile: creator_profiles fields
// plus the user identity fields the studio form edits.
type ProfileLink struct {
	Platform string `json:"platform"`
	URL      string `json:"url"`
}

type StudioProfile struct {
	UserID        uuid.UUID `json:"user_id"`
	FullName      string    `json:"full_name"`
	Handle        string    `json:"handle"`
	Email         string    `json:"email"`
	AvatarURL     *string   `json:"avatar_url,omitempty"`
	StageName     string    `json:"stage_name"`
	Category      string    `json:"category"`
	Bio           *string   `json:"bio,omitempty"`
	BannerURL     *string   `json:"banner_url,omitempty"`
	VerifiedBadge bool      `json:"verified_badge"`
	KycStatus     string    `json:"kyc_status"`
	FollowerCount int       `json:"follower_count"`
	// Location is users.location (migration 005); BaseCity is the
	// application/profile city (migration 010). Links are the
	// supported social links with their platform kept.
	Location       string        `json:"location"`
	BaseCity       string        `json:"base_city"`
	Links          []ProfileLink `json:"links"`
	BroadcastCount int           `json:"broadcast_count"`
}

func (r *Repository) StudioProfile(ctx context.Context, userID uuid.UUID) (*StudioProfile, error) {
	var p StudioProfile
	p.Links = []ProfileLink{}
	var linksRaw []byte
	err := r.pool.QueryRow(ctx, `
		SELECT u.id, u.full_name, u.handle, u.email, u.avatar_url,
			cp.stage_name, cp.category, cp.bio, cp.banner_url,
			cp.verified_badge, cp.kyc_status, cp.follower_count,
			COALESCE(u.location, ''), COALESCE(cp.base_city, ''),
			COALESCE(cp.social_links, '[]'::jsonb),
			(SELECT COUNT(*) FROM live_rooms lr WHERE lr.creator_id = cp.user_id)
		FROM creator_profiles cp JOIN users u ON u.id = cp.user_id
		WHERE cp.user_id = $1`, userID).Scan(
		&p.UserID, &p.FullName, &p.Handle, &p.Email, &p.AvatarURL,
		&p.StageName, &p.Category, &p.Bio, &p.BannerURL,
		&p.VerifiedBadge, &p.KycStatus, &p.FollowerCount,
		&p.Location, &p.BaseCity, &linksRaw, &p.BroadcastCount)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		// Pre-migration-005/010 schema: original column list.
		err = r.pool.QueryRow(ctx, `
			SELECT u.id, u.full_name, u.handle, u.email, u.avatar_url,
				cp.stage_name, cp.category, cp.bio, cp.banner_url,
				cp.verified_badge, cp.kyc_status, cp.follower_count
			FROM creator_profiles cp JOIN users u ON u.id = cp.user_id
			WHERE cp.user_id = $1`, userID).Scan(
			&p.UserID, &p.FullName, &p.Handle, &p.Email, &p.AvatarURL,
			&p.StageName, &p.Category, &p.Bio, &p.BannerURL,
			&p.VerifiedBadge, &p.KycStatus, &p.FollowerCount)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err == nil {
		p.AvatarURL = r.imageURL(p.AvatarURL)
		p.BannerURL = r.imageURL(p.BannerURL)
		if len(linksRaw) > 0 {
			_ = json.Unmarshal(linksRaw, &p.Links)
			if p.Links == nil {
				p.Links = []ProfileLink{}
			}
		}
	}
	return &p, err
}

// ProfilePatch: nil leaves a field unchanged. StageName/Category/Bio/
// BannerURL live on creator_profiles; FullName/AvatarURL on users.
type ProfilePatch struct {
	StageName *string
	Category  *string
	Bio       *string
	BannerURL *string
	FullName  *string
	AvatarURL *string
	// Handle/Location live on users; BaseCity/Links on
	// creator_profiles (migration 010). Nil leaves each unchanged, so
	// editing one field can never revert the others.
	Handle   *string
	Location *string
	BaseCity *string
	Links    *[]ProfileLink
}

var ErrHandleTaken = errors.New("creator: handle already taken")

func (r *Repository) UpdateStudioProfile(ctx context.Context, userID uuid.UUID, p ProfilePatch) (*StudioProfile, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		UPDATE creator_profiles SET
			stage_name = COALESCE($2, stage_name),
			category = COALESCE($3, category),
			bio = COALESCE($4, bio),
			banner_url = COALESCE($5, banner_url),
			updated_at = now()
		WHERE user_id = $1`, userID, p.StageName, p.Category, p.Bio, p.BannerURL)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	if p.Handle != nil {
		var taken bool
		if err := tx.QueryRow(ctx,
			`SELECT EXISTS(SELECT 1 FROM users WHERE lower(handle::text) = lower($2) AND id <> $1)`,
			userID, *p.Handle).Scan(&taken); err != nil {
			return nil, err
		}
		if taken {
			return nil, ErrHandleTaken
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE users SET
			full_name = COALESCE($2, full_name),
			avatar_url = COALESCE($3, avatar_url),
			handle = COALESCE($4, handle),
			updated_at = now()
		WHERE id = $1`, userID, p.FullName, p.AvatarURL, p.Handle); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	// Migration-005/010 fields, best-effort like users.banner_url
	// below: before those migrations the columns do not exist and the
	// core profile above is still saved.
	if p.Location != nil {
		_, _ = r.pool.Exec(ctx,
			`UPDATE users SET location = $2, updated_at = now() WHERE id = $1`,
			userID, p.Location)
	}
	if p.BaseCity != nil {
		_, _ = r.pool.Exec(ctx,
			`UPDATE creator_profiles SET base_city = $2, updated_at = now() WHERE user_id = $1`,
			userID, p.BaseCity)
	}
	if p.Links != nil {
		if raw, err := json.Marshal(*p.Links); err == nil {
			_, _ = r.pool.Exec(ctx,
				`UPDATE creator_profiles SET social_links = $2::jsonb, updated_at = now() WHERE user_id = $1`,
				userID, string(raw))
		}
	}
	// Keep users.banner_url in step (PATCH /me reads it first for
	// the public profile). Best-effort: before migrations/005 the
	// column does not exist and creator_profiles is the only copy.
	if p.BannerURL != nil {
		_, _ = r.pool.Exec(ctx,
			`UPDATE users SET banner_url = $2, updated_at = now() WHERE id = $1`,
			userID, p.BannerURL)
	}
	return r.StudioProfile(ctx, userID)
}

// Broadcast is one of the creator's live_rooms rows for the studio
// broadcasts tab. ReplayOn needs migrations/003.
type Broadcast struct {
	ID               uuid.UUID  `json:"id"`
	EventID          *uuid.UUID `json:"event_id"`
	Title            string     `json:"title"`
	Category         string     `json:"category"`
	Audience         string     `json:"audience"`
	Status           string     `json:"status"`
	ViewerCount      int        `json:"viewer_count"`
	PeakViewerCount  int        `json:"peak_viewer_count"`
	LikeCount        int64      `json:"like_count"`
	StageRaisedCoins int        `json:"stage_raised_coins"`
	StageGoalCoins   int        `json:"stage_goal_coins"`
	PosterURL        *string    `json:"poster_url,omitempty"`
	// Interaction rules from Go Live Setup (migration 015 adds
	// allow_shares/cover; poster falls back to the room cover).
	AllowGifts    bool       `json:"allow_gifts"`
	AllowComments bool       `json:"allow_comments"`
	AllowShares   bool       `json:"allow_shares"`
	ReplayOn      bool       `json:"replay_on"`
	StartedAt     *time.Time `json:"started_at"`
	EndedAt       *time.Time `json:"ended_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	// Archive state (migration 017). Archived broadcasts stay in
	// the creator's management list but leave public surfaces and
	// lose replay until unarchived. Deleted rows never list.
	Archived   bool       `json:"archived"`
	ArchivedAt *time.Time `json:"archived_at,omitempty"`
	// Detail-only counters (GET /creator/broadcasts/{id}).
	CommentCount int `json:"comment_count,omitempty"`
	GiftCount    int `json:"gift_count,omitempty"`
}

func (r *Repository) ListBroadcasts(ctx context.Context, creatorID uuid.UUID, limit int) ([]Broadcast, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT lr.id, lr.event_id, lr.title, lr.category, lr.audience, lr.status,
			lr.viewer_count, lr.peak_viewer_count, lr.like_count,
			lr.stage_raised_coins, lr.stage_goal_coins,
			COALESCE(e.poster_url, lr.cover_url),
			COALESCE(lr.allow_gifts, true), COALESCE(lr.allow_comments, true),
			COALESCE(lr.allow_shares, true),
			COALESCE(lr.replay_on, true), lr.started_at, lr.ended_at, lr.created_at,
			lr.archived_at
		FROM live_rooms lr
		LEFT JOIN events e ON e.id = lr.event_id
		WHERE lr.creator_id = $1 AND lr.deleted_at IS NULL
		ORDER BY (lr.status = 'live') DESC, lr.created_at DESC
		LIMIT $2`, creatorID, limit)
	if err != nil {
		// Pre-migration-017 schema (no archived_at/deleted_at):
		// same list, archived reads as false via the NULL below.
		rows, err = r.pool.Query(ctx, `
			SELECT lr.id, lr.event_id, lr.title, lr.category, lr.audience, lr.status,
				lr.viewer_count, lr.peak_viewer_count, lr.like_count,
				lr.stage_raised_coins, lr.stage_goal_coins,
				COALESCE(e.poster_url, lr.cover_url),
				COALESCE(lr.allow_gifts, true), COALESCE(lr.allow_comments, true),
				COALESCE(lr.allow_shares, true),
				COALESCE(lr.replay_on, true), lr.started_at, lr.ended_at, lr.created_at,
				NULL::timestamptz
			FROM live_rooms lr
			LEFT JOIN events e ON e.id = lr.event_id
			WHERE lr.creator_id = $1
			ORDER BY (lr.status = 'live') DESC, lr.created_at DESC
			LIMIT $2`, creatorID, limit)
	}
	if err != nil {
		// Pre-migration-015 schema (no cover_url/allow_shares).
		rows, err = r.pool.Query(ctx, `
			SELECT lr.id, lr.event_id, lr.title, lr.category, lr.audience, lr.status,
				lr.viewer_count, lr.peak_viewer_count, lr.like_count,
				lr.stage_raised_coins, lr.stage_goal_coins, e.poster_url,
				COALESCE(lr.allow_gifts, true), COALESCE(lr.allow_comments, true),
				true,
				COALESCE(lr.replay_on, true), lr.started_at, lr.ended_at, lr.created_at,
				NULL::timestamptz
			FROM live_rooms lr
			LEFT JOIN events e ON e.id = lr.event_id
			WHERE lr.creator_id = $1
			ORDER BY (lr.status = 'live') DESC, lr.created_at DESC
			LIMIT $2`, creatorID, limit)
		if err != nil {
			return nil, err
		}
	}
	defer rows.Close()
	items := []Broadcast{}
	for rows.Next() {
		var b Broadcast
		if err := rows.Scan(&b.ID, &b.EventID, &b.Title, &b.Category, &b.Audience, &b.Status,
			&b.ViewerCount, &b.PeakViewerCount, &b.LikeCount,
			&b.StageRaisedCoins, &b.StageGoalCoins, &b.PosterURL,
			&b.AllowGifts, &b.AllowComments, &b.AllowShares,
			&b.ReplayOn, &b.StartedAt, &b.EndedAt, &b.CreatedAt, &b.ArchivedAt); err != nil {
			return nil, err
		}
		b.PosterURL = r.imageURL(b.PosterURL)
		b.Archived = b.ArchivedAt != nil
		items = append(items, b)
	}
	return items, rows.Err()
}

// SetBroadcastReplay flips live_rooms.replay_on for the creator's own room.
func (r *Repository) SetBroadcastReplay(ctx context.Context, creatorID, roomID uuid.UUID, replayOn bool) error {
	tag, err := r.pool.Exec(ctx, `
		UPDATE live_rooms SET replay_on = $3 WHERE id = $1 AND creator_id = $2`,
		roomID, creatorID, replayOn)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// ErrBroadcastLive is returned when archive/delete targets a room
// that is still on air; the creator must end it first.
var ErrBroadcastLive = errors.New("broadcast is live")

// GetBroadcast returns one of the creator's own broadcasts with
// comment/gift counters for the management detail view.
func (r *Repository) GetBroadcast(ctx context.Context, creatorID, roomID uuid.UUID) (*Broadcast, error) {
	items, err := r.ListBroadcasts(ctx, creatorID, 500)
	if err != nil {
		return nil, err
	}
	for i := range items {
		if items[i].ID == roomID {
			b := items[i]
			_ = r.pool.QueryRow(ctx,
				`SELECT COUNT(*) FROM live_chat_messages WHERE room_id = $1 AND deleted_at IS NULL`,
				roomID).Scan(&b.CommentCount)
			_ = r.pool.QueryRow(ctx,
				`SELECT COUNT(*) FROM gift_transactions WHERE room_id = $1`,
				roomID).Scan(&b.GiftCount)
			return &b, nil
		}
	}
	return nil, ErrNotFound
}

// SetBroadcastArchived archives/unarchives a past broadcast.
// Archiving also hides the replay; unarchiving does not silently
// re-publish it (the creator flips Replay back on deliberately).
func (r *Repository) SetBroadcastArchived(ctx context.Context, creatorID, roomID uuid.UUID, archived bool) error {
	var status string
	err := r.pool.QueryRow(ctx,
		`SELECT status FROM live_rooms WHERE id = $1 AND creator_id = $2 AND deleted_at IS NULL`,
		roomID, creatorID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if status == "live" {
		return ErrBroadcastLive
	}
	if archived {
		_, err = r.pool.Exec(ctx,
			`UPDATE live_rooms SET archived_at = now(), replay_on = false WHERE id = $1 AND creator_id = $2`,
			roomID, creatorID)
	} else {
		_, err = r.pool.Exec(ctx,
			`UPDATE live_rooms SET archived_at = NULL WHERE id = $1 AND creator_id = $2`,
			roomID, creatorID)
	}
	return err
}

// DeleteBroadcast soft-deletes a past broadcast: it leaves every
// list and public surface, while chat/gift/ledger history stays
// intact for accounting and moderation.
func (r *Repository) DeleteBroadcast(ctx context.Context, creatorID, roomID uuid.UUID) error {
	var status string
	err := r.pool.QueryRow(ctx,
		`SELECT status FROM live_rooms WHERE id = $1 AND creator_id = $2 AND deleted_at IS NULL`,
		roomID, creatorID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if status == "live" {
		return ErrBroadcastLive
	}
	_, err = r.pool.Exec(ctx,
		`UPDATE live_rooms SET deleted_at = now(), replay_on = false WHERE id = $1 AND creator_id = $2`,
		roomID, creatorID)
	return err
}

// AudienceComment is a recent chat message on one of the creator's rooms.
type AudienceComment struct {
	ID          uuid.UUID `json:"id"`
	RoomID      uuid.UUID `json:"room_id"`
	UserID      uuid.UUID `json:"user_id"`
	Handle      string    `json:"handle"`
	FullName    string    `json:"full_name"`
	AvatarURL   *string   `json:"avatar_url,omitempty"`
	MessageType string    `json:"message_type"`
	Body        string    `json:"body"`
	IsPinned    bool      `json:"is_pinned"`
	// Status is visible|pinned|removed, derived from
	// deleted_at/is_pinned so the studio list can show it directly.
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	// RoomTitle + Flagged/ReportCount drive Audience & Chat
	// Moderation ("On: Friday Session · 4m ago", Flagged tab).
	RoomTitle   string `json:"room_title"`
	Flagged     bool   `json:"flagged"`
	ReportCount int    `json:"report_count"`
}

// BlockedUser is one restricted viewer with identity for the studio list.
type BlockedUser struct {
	UserID    uuid.UUID `json:"user_id"`
	FullName  string    `json:"full_name"`
	Handle    string    `json:"handle"`
	AvatarURL *string   `json:"avatar_url,omitempty"`
	Reason    *string   `json:"reason,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// AudienceReport is a moderation report touching the creator's rooms,
// events, media or the creator themself.
type AudienceReport struct {
	ID         uuid.UUID `json:"id"`
	ReporterID uuid.UUID `json:"reporter_id"`
	TargetType string    `json:"target_type"`
	TargetID   uuid.UUID `json:"target_id"`
	Reason     string    `json:"reason"`
	Notes      *string   `json:"notes,omitempty"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
}

func (r *Repository) AudienceComments(ctx context.Context, creatorID uuid.UUID, limit int) ([]AudienceComment, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT m.id, m.room_id, m.user_id, COALESCE(u.handle, ''), COALESCE(u.full_name, ''),
			u.avatar_url, m.message_type, m.body, m.is_pinned, m.created_at,
			lr.title,
			(SELECT COUNT(*) FROM moderation_reports mr
				WHERE mr.target_id = m.id
					AND mr.target_type IN ('chat_message', 'comment')
					AND mr.status IN ('open', 'held'))
		FROM live_chat_messages m
		JOIN live_rooms lr ON lr.id = m.room_id
		LEFT JOIN users u ON u.id = m.user_id
		WHERE lr.creator_id = $1 AND m.deleted_at IS NULL
		ORDER BY m.created_at DESC LIMIT $2`, creatorID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	comments := []AudienceComment{}
	for rows.Next() {
		var c AudienceComment
		if err := rows.Scan(&c.ID, &c.RoomID, &c.UserID, &c.Handle, &c.FullName,
			&c.AvatarURL, &c.MessageType, &c.Body, &c.IsPinned, &c.CreatedAt,
			&c.RoomTitle, &c.ReportCount); err != nil {
			return nil, err
		}
		c.AvatarURL = r.imageURL(c.AvatarURL)
		c.Flagged = c.ReportCount > 0
		c.Status = commentStatus(c.IsPinned, nil)
		comments = append(comments, c)
	}
	return comments, rows.Err()
}

func (r *Repository) ListBlockedUsers(ctx context.Context, creatorID uuid.UUID) ([]BlockedUser, error) {
	// reason arrives with migration 008; fall back to the pre-008
	// column list so the studio list keeps working before it runs.
	for _, withReason := range []bool{true, false} {
		reasonCol := "b.reason"
		if !withReason {
			reasonCol = "NULL::text"
		}
		rows, err := r.pool.Query(ctx, `
			SELECT b.blocked_id, COALESCE(u.full_name, ''), COALESCE(u.handle, ''),
				u.avatar_url, `+reasonCol+`, b.created_at
			FROM creator_blocked_users b
			LEFT JOIN users u ON u.id = b.blocked_id
			WHERE b.creator_id = $1
			ORDER BY b.created_at DESC`, creatorID)
		if err != nil {
			if withReason {
				continue
			}
			return nil, err
		}
		blocked := []BlockedUser{}
		scanErr := func() error {
			defer rows.Close()
			for rows.Next() {
				var b BlockedUser
				if err := rows.Scan(&b.UserID, &b.FullName, &b.Handle, &b.AvatarURL, &b.Reason, &b.CreatedAt); err != nil {
					return err
				}
				b.AvatarURL = r.imageURL(b.AvatarURL)
				blocked = append(blocked, b)
			}
			return rows.Err()
		}()
		if scanErr != nil {
			if withReason {
				continue
			}
			return nil, scanErr
		}
		return blocked, nil
	}
	return []BlockedUser{}, nil
}

// ModerateAudienceComment applies a studio moderation status to one
// chat message on the creator's own room: removed|hidden soft-deletes
// it, visible|approved restores it, pinned restores + pins it (one
// pin per room). ErrNotFound when the message is not on their room.
func (r *Repository) ModerateAudienceComment(ctx context.Context, creatorID, messageID uuid.UUID, status string) (*AudienceComment, error) {
	var roomID uuid.UUID
	err := r.pool.QueryRow(ctx, `
		SELECT m.room_id FROM live_chat_messages m
		JOIN live_rooms lr ON lr.id = m.room_id
		WHERE m.id = $1 AND lr.creator_id = $2`, messageID, creatorID).Scan(&roomID)
	if err != nil {
		return nil, ErrNotFound
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	switch status {
	case "removed", "hidden":
		_, err = tx.Exec(ctx, `
			UPDATE live_chat_messages SET deleted_at = now(), is_pinned = false
			WHERE id = $1`, messageID)
	case "visible", "approved":
		_, err = tx.Exec(ctx, `
			UPDATE live_chat_messages SET deleted_at = NULL WHERE id = $1`, messageID)
	case "pinned":
		if _, err = tx.Exec(ctx, `
			UPDATE live_chat_messages SET is_pinned = false
			WHERE room_id = $1 AND is_pinned = true`, roomID); err == nil {
			_, err = tx.Exec(ctx, `
				UPDATE live_chat_messages SET deleted_at = NULL, is_pinned = true
				WHERE id = $1`, messageID)
		}
	default:
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	var c AudienceComment
	var deletedAt *time.Time
	err = r.pool.QueryRow(ctx, `
		SELECT m.id, m.room_id, m.user_id, COALESCE(u.handle, ''), COALESCE(u.full_name, ''),
			u.avatar_url, m.message_type, m.body, m.is_pinned, m.deleted_at, m.created_at
		FROM live_chat_messages m
		LEFT JOIN users u ON u.id = m.user_id
		WHERE m.id = $1`, messageID).Scan(
		&c.ID, &c.RoomID, &c.UserID, &c.Handle, &c.FullName,
		&c.AvatarURL, &c.MessageType, &c.Body, &c.IsPinned, &deletedAt, &c.CreatedAt)
	if err != nil {
		return nil, err
	}
	c.AvatarURL = r.imageURL(c.AvatarURL)
	c.Status = commentStatus(c.IsPinned, deletedAt)
	return &c, nil
}

func commentStatus(isPinned bool, deletedAt *time.Time) string {
	if deletedAt != nil {
		return "removed"
	}
	if isPinned {
		return "pinned"
	}
	return "visible"
}

func (r *Repository) AudienceReports(ctx context.Context, creatorID uuid.UUID, limit int) ([]AudienceReport, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, reporter_id, target_type, target_id, reason, notes, status, created_at
		FROM moderation_reports
		WHERE (target_type = 'user' AND target_id = $1)
		   OR (target_type = 'live_room' AND target_id IN (SELECT id FROM live_rooms WHERE creator_id = $1))
		   OR (target_type = 'event' AND target_id IN (SELECT id FROM events WHERE creator_id = $1))
		   OR (target_type = 'media_asset' AND target_id IN (SELECT id FROM media_assets WHERE creator_id = $1))
		   OR (target_type IN ('chat_message', 'comment') AND target_id IN (
				SELECT m.id FROM live_chat_messages m
				JOIN live_rooms lr ON lr.id = m.room_id WHERE lr.creator_id = $1))
		ORDER BY created_at DESC LIMIT $2`, creatorID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reports := []AudienceReport{}
	for rows.Next() {
		var rep AudienceReport
		if err := rows.Scan(&rep.ID, &rep.ReporterID, &rep.TargetType, &rep.TargetID,
			&rep.Reason, &rep.Notes, &rep.Status, &rep.CreatedAt); err != nil {
			return nil, err
		}
		reports = append(reports, rep)
	}
	return reports, rows.Err()
}

func (r *Repository) ListModerationKeywords(ctx context.Context, creatorID uuid.UUID) ([]string, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT keyword FROM moderation_keywords WHERE creator_id = $1 ORDER BY keyword ASC`, creatorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keywords := []string{}
	for rows.Next() {
		var kw string
		if err := rows.Scan(&kw); err != nil {
			return nil, err
		}
		keywords = append(keywords, kw)
	}
	return keywords, rows.Err()
}

// CreatorApplication is the admin creators list row (pending first).
type CreatorApplication struct {
	UserID          uuid.UUID `json:"user_id"`
	FullName        string    `json:"full_name"`
	Handle          string    `json:"handle"`
	Email           string    `json:"email"`
	AvatarURL       *string   `json:"avatar_url,omitempty"`
	StageName       string    `json:"stage_name"`
	Category        string    `json:"category"`
	Bio             *string   `json:"bio,omitempty"`
	BannerURL       *string   `json:"banner_url,omitempty"`
	KycStatus       string    `json:"kyc_status"`
	VerifiedBadge   bool      `json:"verified_badge"`
	FollowerCount   int       `json:"follower_count"`
	RejectionReason *string   `json:"rejection_reason,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// ListApplications returns every creator application/profile for the admin
// console, pending/under_review first then newest.
func (r *Repository) ListApplications(ctx context.Context, limit int) ([]CreatorApplication, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT cp.user_id, u.full_name, u.handle, u.email, u.avatar_url,
			cp.stage_name, cp.category, cp.bio, cp.banner_url, cp.kyc_status,
			cp.verified_badge, cp.follower_count, cp.kyc_rejection_reason,
			cp.created_at, cp.updated_at
		FROM creator_profiles cp JOIN users u ON u.id = cp.user_id
		ORDER BY (cp.kyc_status IN ('pending', 'under_review')) DESC, cp.created_at DESC
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	apps := []CreatorApplication{}
	for rows.Next() {
		var a CreatorApplication
		if err := rows.Scan(&a.UserID, &a.FullName, &a.Handle, &a.Email, &a.AvatarURL,
			&a.StageName, &a.Category, &a.Bio, &a.BannerURL, &a.KycStatus,
			&a.VerifiedBadge, &a.FollowerCount, &a.RejectionReason,
			&a.CreatedAt, &a.UpdatedAt); err != nil {
			return nil, err
		}
		a.AvatarURL = r.imageURL(a.AvatarURL)
		a.BannerURL = r.imageURL(a.BannerURL)
		apps = append(apps, a)
	}
	return apps, rows.Err()
}

// ---- Handlers ----

func studioCreatorID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return uuid.Nil, false
	}
	return id, true
}

func (h *Handler) GetProfile(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	profile, err := h.Creators.StudioProfile(r.Context(), creatorID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "creator profile not found")
		return
	}
	httputil.JSON(w, http.StatusOK, profile)
}

type patchProfileRequest struct {
	StageName *string        `json:"stage_name"`
	Category  *string        `json:"category"`
	Bio       *string        `json:"bio"`
	Handle    *string        `json:"handle"`
	Location  *string        `json:"location"`
	BaseCity  *string        `json:"base_city"`
	Links     *[]ProfileLink `json:"links"`
	// Banner/Avatar accept the creator's own uploaded image (object
	// key or display URL); *_object_key are the explicit spellings.
	BannerURL       *string `json:"banner_url"`
	BannerObjectKey *string `json:"banner_object_key"`
	FullName        *string `json:"full_name"`
	AvatarURL       *string `json:"avatar_url"`
	AvatarObjectKey *string `json:"avatar_object_key"`
}

func (h *Handler) PatchProfile(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	var req patchProfileRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	avatarRef := req.AvatarURL
	if req.AvatarObjectKey != nil {
		avatarRef = req.AvatarObjectKey
	}
	bannerRef := req.BannerURL
	if req.BannerObjectKey != nil {
		bannerRef = req.BannerObjectKey
	}
	if avatarRef != nil || bannerRef != nil {
		if h.Uploads == nil {
			httputil.ErrorCode(w, http.StatusNotImplemented, "STORAGE_NOT_CONFIGURED",
				"uploads are not configured yet — storage credentials are missing")
			return
		}
		current, err := h.Creators.StudioProfile(r.Context(), creatorID)
		if err != nil {
			httputil.Error(w, http.StatusNotFound, "creator profile not found")
			return
		}
		avatar, err := h.Uploads.ImageField(r.Context(), creatorID, avatarRef, current.AvatarURL)
		if err != nil {
			writeUploadError(w, err)
			return
		}
		req.AvatarURL = avatar
		banner, err := h.Uploads.ImageField(r.Context(), creatorID, bannerRef, current.BannerURL)
		if err != nil {
			writeUploadError(w, err)
			return
		}
		req.BannerURL = banner
	}
	if req.Handle != nil {
		handle := strings.TrimSpace(strings.TrimPrefix(*req.Handle, "@"))
		if handle == "" {
			httputil.Error(w, http.StatusBadRequest, "handle must not be empty")
			return
		}
		req.Handle = &handle
	}
	if req.Links != nil {
		cleaned := []ProfileLink{}
		for _, link := range *req.Links {
			link.Platform = strings.TrimSpace(link.Platform)
			link.URL = strings.TrimSpace(link.URL)
			if link.URL == "" {
				continue
			}
			if link.Platform == "" {
				link.Platform = "Website"
			}
			cleaned = append(cleaned, link)
		}
		req.Links = &cleaned
	}
	profile, err := h.Creators.UpdateStudioProfile(r.Context(), creatorID, ProfilePatch{
		StageName: req.StageName, Category: req.Category, Bio: req.Bio,
		BannerURL: req.BannerURL, FullName: req.FullName, AvatarURL: req.AvatarURL,
		Handle: req.Handle, Location: req.Location, BaseCity: req.BaseCity,
		Links: req.Links,
	})
	if errors.Is(err, ErrHandleTaken) {
		httputil.Error(w, http.StatusConflict, "that handle is already taken")
		return
	}
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "creator profile not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, profile)
}

// ListContent backs GET /creator/content: bare array of owned assets.
func (h *Handler) ListContent(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	if h.Media == nil {
		httputil.JSON(w, http.StatusOK, []media.Asset{})
		return
	}
	assets, err := h.Media.ListContentByCreator(r.Context(), creatorID, 100)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if assets == nil {
		assets = []media.Asset{}
	}
	httputil.JSON(w, http.StatusOK, assets)
}

type createContentRequest struct {
	ObjectKey      string  `json:"object_key"`
	URL            string  `json:"url"` // alias for object_key
	HLSMasterURL   string  `json:"hls_master_url"`
	Title          string  `json:"title"`
	Description    *string `json:"description"`
	Genre          *string `json:"genre"`
	MediaType      string  `json:"media_type"`
	Access         string  `json:"access"`
	Visibility     string  `json:"visibility"` // alias for access
	Status         string  `json:"status"`
	CoverURL       *string `json:"cover_url"`
	CoverObjectKey string  `json:"cover_object_key"`
	DurationSec    *int    `json:"duration_sec"`
	// DurationSeconds is the same field under the name the upload
	// form sends (the browser reads it off the audio file). Either
	// name works; duration_sec wins when both are sent.
	DurationSeconds *int    `json:"duration_seconds"`
	AlbumID         *string `json:"album_id"`
	TrackNumber     *int    `json:"track_number"`
	Language        *string `json:"language"`
}

// durationSec resolves the duration_sec / duration_seconds aliases.
func (req createContentRequest) durationSec() *int {
	if req.DurationSec != nil {
		return req.DurationSec
	}
	return req.DurationSeconds
}

// CreateContent backs POST /creator/content: registers a track/video
// whose bytes already went to storage via the presigned upload. The
// object (and poster, when sent) is HEAD-verified first — kind, real
// size and stored type must match — so a presign alone, someone
// else's key, or an oversized file can never enter the catalog.
// External http(s) playback URLs still register without storage.
func (h *Handler) CreateContent(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	var req createContentRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	objectRef := strings.TrimSpace(req.ObjectKey)
	if objectRef == "" {
		objectRef = strings.TrimSpace(req.URL)
	}
	if objectRef == "" {
		objectRef = strings.TrimSpace(req.HLSMasterURL)
	}
	if objectRef == "" || strings.TrimSpace(req.Title) == "" {
		httputil.Error(w, http.StatusBadRequest, "object_key and title are required")
		return
	}
	if len(strings.TrimSpace(req.Title)) > 200 {
		httputil.Error(w, http.StatusBadRequest, "title is too long")
		return
	}
	if d := req.durationSec(); d != nil && *d < 0 {
		httputil.Error(w, http.StatusBadRequest, "duration_sec must not be negative")
		return
	}
	if req.TrackNumber != nil && *req.TrackNumber < 0 {
		httputil.Error(w, http.StatusBadRequest, "track_number must not be negative")
		return
	}
	mediaType, ok := media.NormalizeMediaType(req.MediaType)
	if req.MediaType == "" {
		mediaType, ok = media.TypeVideo, true
	}
	if !ok {
		httputil.Error(w, http.StatusBadRequest, "media_type must be track, video or replay")
		return
	}
	accessRaw := req.Access
	if accessRaw == "" {
		accessRaw = req.Visibility
	}
	access, ok := media.NormalizeAccess(accessRaw)
	if !ok {
		httputil.Error(w, http.StatusBadRequest, "access must be public, unlisted or subscribers")
		return
	}
	status, ok := media.NormalizeContentStatus(req.Status)
	if !ok {
		httputil.Error(w, http.StatusBadRequest, "status must be draft, uploading, processing, published or failed")
		return
	}
	var albumID *uuid.UUID
	if req.AlbumID != nil && *req.AlbumID != "" {
		parsed, err := uuid.Parse(*req.AlbumID)
		if err != nil {
			httputil.Error(w, http.StatusBadRequest, "invalid album_id")
			return
		}
		if mediaType != media.TypeTrack {
			httputil.Error(w, http.StatusBadRequest, "only music tracks can belong to an album")
			return
		}
		albumID = &parsed
	}
	if h.Media == nil {
		httputil.Error(w, http.StatusInternalServerError, "content store is not configured")
		return
	}
	if albumID != nil {
		owned, err := h.Media.AlbumOwnedBy(r.Context(), creatorID, *albumID)
		if err != nil {
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
		if !owned {
			httputil.Error(w, http.StatusBadRequest, "album_id is not one of your albums")
			return
		}
	}
	in, err := h.contentInputFromRequest(r, creatorID, req, mediaType, access, status, albumID)
	if err != nil {
		writeUploadError(w, err)
		return
	}
	asset, err := h.Media.CreateContent(r.Context(), creatorID, in)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if h.Uploads != nil {
		if in.ObjectKey != "" {
			h.Uploads.MarkRegistered(r.Context(), in.ObjectKey, asset.ID)
		}
		if in.CoverObjectKey != nil {
			h.Uploads.MarkRegistered(r.Context(), *in.CoverObjectKey, asset.ID)
		}
	}
	httputil.JSON(w, http.StatusCreated, asset)
}

type patchContentRequest struct {
	Title       *string `json:"title"`
	Description *string `json:"description"`
	Genre       *string `json:"genre"`
	Language    *string `json:"language"`
	Access      *string `json:"access"`
	Visibility  *string `json:"visibility"`
	Status      *string `json:"status"`
}

// PatchContent backs PATCH /creator/content/{id}: the Manage Content
// edit form (title/description/genre/language/access/status) on the
// creator's own asset, prefilled from the list row.
func (h *Handler) PatchContent(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	assetID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid content id")
		return
	}
	var req patchContentRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Title != nil && strings.TrimSpace(*req.Title) == "" {
		httputil.Error(w, http.StatusBadRequest, "title must not be empty")
		return
	}
	patch := media.ContentPatch{
		Title: req.Title, Description: req.Description,
		Genre: req.Genre, Language: req.Language,
	}
	accessRaw := req.Access
	if accessRaw == nil {
		accessRaw = req.Visibility
	}
	if accessRaw != nil {
		access, ok := media.NormalizeAccess(*accessRaw)
		if !ok {
			httputil.Error(w, http.StatusBadRequest, "access must be public, unlisted or subscribers")
			return
		}
		patch.Access = &access
	}
	if req.Status != nil {
		status, ok := media.NormalizeContentStatus(*req.Status)
		if !ok || status == "rejected" {
			httputil.Error(w, http.StatusBadRequest, "status must be draft or published")
			return
		}
		patch.Status = &status
	}
	if h.Media == nil {
		httputil.Error(w, http.StatusInternalServerError, "content store is not configured")
		return
	}
	asset, err := h.Media.UpdateContent(r.Context(), creatorID, assetID, patch)
	if errors.Is(err, media.ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "content not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, asset)
}

// DeleteContent backs DELETE /creator/content/{id} and
// DELETE /creator/content?id=… (owner only). Removes the DB row and
// the storage objects behind it (file + poster); the response says
// honestly whether storage deletion succeeded.
func (h *Handler) DeleteContent(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	rawID := chi.URLParam(r, "id")
	if rawID == "" {
		rawID = r.URL.Query().Get("id")
	}
	if rawID == "" && r.Body != nil {
		var body struct {
			ID string `json:"id"`
		}
		if raw, err := io.ReadAll(r.Body); err == nil && len(raw) > 0 {
			_ = json.Unmarshal(raw, &body)
			rawID = body.ID
		}
	}
	assetID, err := uuid.Parse(rawID)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid content id")
		return
	}
	if h.Media == nil {
		httputil.Error(w, http.StatusInternalServerError, "content store is not configured")
		return
	}
	asset, err := h.Media.DeleteContent(r.Context(), creatorID, assetID)
	if errors.Is(err, media.ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "content not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	storageDeleted, failed := h.deleteStorageObjects(r, asset.ObjectKey, asset.CoverObjectKey)
	resp := map[string]interface{}{
		"message":         "content deleted",
		"deleted":         true,
		"storage_deleted": storageDeleted,
	}
	if len(failed) > 0 {
		resp["warning"] = "content deleted but some storage objects could not be removed"
		resp["orphaned_object_keys"] = failed
	}
	httputil.JSON(w, http.StatusOK, resp)
}

type broadcastsResponse struct {
	Items  []Broadcast `json:"items"`
	Active *Broadcast  `json:"active"`
}

// ListBroadcasts backs GET /creator/broadcasts: {items, active}.
func (h *Handler) ListBroadcasts(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	items, err := h.Creators.ListBroadcasts(r.Context(), creatorID, 100)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if items == nil {
		items = []Broadcast{}
	}
	var active *Broadcast
	for i := range items {
		if items[i].Status == "live" {
			active = &items[i]
			break
		}
	}
	httputil.JSON(w, http.StatusOK, broadcastsResponse{Items: items, Active: active})
}

type patchReplayRequest struct {
	ReplayOn        *bool `json:"replay_on"`
	ReplayAvailable *bool `json:"replay_available"` // alias
}

// PatchBroadcastReplay backs PATCH /creator/broadcasts/{id}/replay.
func (h *Handler) PatchBroadcastReplay(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	roomID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid broadcast id")
		return
	}
	var req patchReplayRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	replayOn := req.ReplayOn
	if replayOn == nil {
		replayOn = req.ReplayAvailable
	}
	if replayOn == nil {
		httputil.Error(w, http.StatusBadRequest, "replay_on is required")
		return
	}
	err = h.Creators.SetBroadcastReplay(r.Context(), creatorID, roomID, *replayOn)
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "broadcast not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{"id": roomID, "replay_on": *replayOn})
}

// GetBroadcast backs GET /creator/broadcasts/{id} (view one past
// broadcast with its counters).
func (h *Handler) GetBroadcast(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	roomID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid broadcast id")
		return
	}
	b, err := h.Creators.GetBroadcast(r.Context(), creatorID, roomID)
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "broadcast not found")
		return
	}
	if err != nil {
		httputil.ServerError(w, r, err)
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{"broadcast": b})
}

type patchArchiveRequest struct {
	Archived *bool `json:"archived"`
}

// PatchBroadcastArchive backs PATCH /creator/broadcasts/{id}/archive
// {archived: true|false}.
func (h *Handler) PatchBroadcastArchive(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	roomID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid broadcast id")
		return
	}
	var req patchArchiveRequest
	if err := httputil.DecodeLenient(r, &req); err != nil || req.Archived == nil {
		httputil.Error(w, http.StatusBadRequest, "archived is required")
		return
	}
	err = h.Creators.SetBroadcastArchived(r.Context(), creatorID, roomID, *req.Archived)
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "broadcast not found")
		return
	}
	if errors.Is(err, ErrBroadcastLive) {
		httputil.Error(w, http.StatusConflict, "end the live broadcast before archiving it")
		return
	}
	if err != nil {
		httputil.ServerError(w, r, err)
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{"id": roomID, "archived": *req.Archived})
}

// DeleteBroadcast backs DELETE /creator/broadcasts/{id}.
func (h *Handler) DeleteBroadcast(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	roomID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid broadcast id")
		return
	}
	err = h.Creators.DeleteBroadcast(r.Context(), creatorID, roomID)
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "broadcast not found")
		return
	}
	if errors.Is(err, ErrBroadcastLive) {
		httputil.Error(w, http.StatusConflict, "end the live broadcast before deleting it")
		return
	}
	if err != nil {
		httputil.ServerError(w, r, err)
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{"id": roomID, "deleted": true})
}

type audienceResponse struct {
	Comments        []AudienceComment `json:"comments"`
	RestrictedUsers []BlockedUser     `json:"restricted_users"`
	Reports         []AudienceReport  `json:"reports"`
}

// Audience backs GET /creator/audience.
func (h *Handler) Audience(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	comments, err := h.Creators.AudienceComments(ctx, creatorID, 50)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	restricted, err := h.Creators.ListBlockedUsers(ctx, creatorID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	reports, err := h.Creators.AudienceReports(ctx, creatorID, 50)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if comments == nil {
		comments = []AudienceComment{}
	}
	if restricted == nil {
		restricted = []BlockedUser{}
	}
	if reports == nil {
		reports = []AudienceReport{}
	}
	httputil.JSON(w, http.StatusOK, audienceResponse{
		Comments: comments, RestrictedUsers: restricted, Reports: reports,
	})
}

// ListBlockedUsers backs GET /creator/blocked-users (bare array).
func (h *Handler) ListBlockedUsers(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	blocked, err := h.Creators.ListBlockedUsers(r.Context(), creatorID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if blocked == nil {
		blocked = []BlockedUser{}
	}
	httputil.JSON(w, http.StatusOK, blocked)
}

// UnblockUser backs DELETE /creator/blocked-users/{id}.
func (h *Handler) UnblockUser(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	blockedID, _, err := h.Creators.ResolveUserRef(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "user not found")
		return
	}
	if err := h.Creators.UnblockUser(r.Context(), creatorID, blockedID); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"blocked": false, "user_id": blockedID,
	})
}

// GetModerationKeywords backs GET /creator/moderation-keywords,
// mirroring the PUT body's shape: {"keywords": [...]}.
func (h *Handler) GetModerationKeywords(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := studioCreatorID(w, r)
	if !ok {
		return
	}
	keywords, err := h.Creators.ListModerationKeywords(r.Context(), creatorID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if keywords == nil {
		keywords = []string{}
	}
	httputil.JSON(w, http.StatusOK, map[string][]string{"keywords": keywords})
}
