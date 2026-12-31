package liveroom

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ChatMessage mirrors a row in live_chat_messages, joined with the sender's
// public identity so the frontend can render it without a second lookup.
// MessageType is 'chat' for normal messages; 'super_chat' (paid, pinned
// style) and 'gift_alert' rows are written by their own flows.
type ChatMessage struct {
	ID             uuid.UUID `json:"id"`
	RoomID         uuid.UUID `json:"room_id"`
	UserID         uuid.UUID `json:"user_id"`
	Handle         string    `json:"handle"`
	FullName       string    `json:"full_name"`
	AvatarURL      *string   `json:"avatar_url,omitempty"`
	MessageType    string    `json:"message_type"`
	Body           string    `json:"body"`
	IsPinned       bool      `json:"is_pinned"`
	SuperChatCoins int       `json:"super_chat_coins"`
	CreatedAt      time.Time `json:"created_at"`
}

const chatColumns = `
	m.id, m.room_id, m.user_id,
	COALESCE(u.handle, ''), COALESCE(u.full_name, ''), u.avatar_url,
	m.message_type, m.body, m.is_pinned, COALESCE(m.super_chat_coins, 0),
	m.created_at`

func (r *Repository) scanChatMessage(row pgx.Row) (*ChatMessage, error) {
	var msg ChatMessage
	err := row.Scan(
		&msg.ID, &msg.RoomID, &msg.UserID,
		&msg.Handle, &msg.FullName, &msg.AvatarURL,
		&msg.MessageType, &msg.Body, &msg.IsPinned, &msg.SuperChatCoins,
		&msg.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err == nil {
		msg.AvatarURL = r.imageURL(msg.AvatarURL)
	}
	return &msg, err
}

// InsertChatMessage stores one normal chat message and returns it with the
// sender's identity attached, ready to broadcast and return to the poster.
func (r *Repository) InsertChatMessage(ctx context.Context, roomID, userID uuid.UUID, body string) (*ChatMessage, error) {
	query := `
		WITH inserted AS (
			INSERT INTO live_chat_messages (room_id, user_id, message_type, body)
			VALUES ($1, $2, 'chat', $3)
			RETURNING *
		)
		SELECT ` + chatColumns + `
		FROM inserted m
		LEFT JOIN users u ON u.id = m.user_id`
	return r.scanChatMessage(r.pool.QueryRow(ctx, query, roomID, userID, body))
}

// ListChatMessages returns a room's visible (not soft-deleted) messages.
// top=false ("all"): the most recent `limit`, oldest first, so the
// frontend can append them straight into the feed.
// top=true ("top"): ranked — pinned first, then super chats by size, then
// the rest newest first — matching the spec's Top chat tab.
func (r *Repository) ListChatMessages(ctx context.Context, roomID uuid.UUID, top bool, limit int) ([]ChatMessage, error) {
	orderBy := `m.created_at DESC`
	if top {
		orderBy = `m.is_pinned DESC, (m.message_type = 'super_chat') DESC,
			COALESCE(m.super_chat_coins, 0) DESC, m.created_at DESC`
	}
	query := `
		SELECT ` + chatColumns + `
		FROM live_chat_messages m
		LEFT JOIN users u ON u.id = m.user_id
		WHERE m.room_id = $1 AND m.deleted_at IS NULL
		ORDER BY ` + orderBy + `
		LIMIT $2`

	rows, err := r.pool.Query(ctx, query, roomID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	messages := []ChatMessage{}
	for rows.Next() {
		msg, err := r.scanChatMessage(rows)
		if err != nil {
			return nil, err
		}
		messages = append(messages, *msg)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if !top {
		// Fetched newest-first to get the latest page; flip to
		// chronological for display.
		for i, j := 0, len(messages)-1; i < j; i, j = i+1, j-1 {
			messages[i], messages[j] = messages[j], messages[i]
		}
	}
	return messages, nil
}

// PinChatMessage pins one message in a room, unpinning whatever was pinned
// before — one pinned message at a time, like every live platform does it.
// Returns ErrNotFound if the message isn't in this room (or was deleted).
func (r *Repository) PinChatMessage(ctx context.Context, roomID, messageID uuid.UUID) (*ChatMessage, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx,
		`UPDATE live_chat_messages SET is_pinned = false WHERE room_id = $1 AND is_pinned = true`,
		roomID); err != nil {
		return nil, err
	}
	tag, err := tx.Exec(ctx,
		`UPDATE live_chat_messages SET is_pinned = true
		 WHERE id = $1 AND room_id = $2 AND deleted_at IS NULL`,
		messageID, roomID)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return r.findChatMessage(ctx, messageID)
}

// UnpinChatMessage clears the pin on one message. Returns ErrNotFound if
// the message isn't in this room.
func (r *Repository) UnpinChatMessage(ctx context.Context, roomID, messageID uuid.UUID) error {
	tag, err := r.pool.Exec(ctx,
		`UPDATE live_chat_messages SET is_pinned = false WHERE id = $1 AND room_id = $2`,
		messageID, roomID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *Repository) findChatMessage(ctx context.Context, messageID uuid.UUID) (*ChatMessage, error) {
	query := `
		SELECT ` + chatColumns + `
		FROM live_chat_messages m
		LEFT JOIN users u ON u.id = m.user_id
		WHERE m.id = $1`
	return r.scanChatMessage(r.pool.QueryRow(ctx, query, messageID))
}

// AllowComments reads live_rooms.allow_comments on its own rather than
// widening the shared roomColumns scan — chat is the only consumer so far.
func (r *Repository) AllowComments(ctx context.Context, roomID uuid.UUID) (bool, error) {
	var allowed bool
	err := r.pool.QueryRow(ctx,
		`SELECT COALESCE(allow_comments, true) FROM live_rooms WHERE id = $1`, roomID).Scan(&allowed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	return allowed, err
}

// HasAcceptedPolicy reports whether the user has accepted the live-chat
// policy for this room (policy_acceptances).
func (r *Repository) HasAcceptedPolicy(ctx context.Context, userID, roomID uuid.UUID) (bool, error) {
	var accepted bool
	err := r.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM policy_acceptances WHERE user_id = $1 AND room_id = $2
		)`, userID, roomID).Scan(&accepted)
	return accepted, err
}

// AcceptPolicy records a policy acceptance. Upsert-shaped (ON CONFLICT DO
// NOTHING) so tapping accept twice, or racing two tabs, is harmless.
func (r *Repository) AcceptPolicy(ctx context.Context, userID, roomID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO policy_acceptances (user_id, room_id)
		VALUES ($1, $2)
		ON CONFLICT DO NOTHING`, userID, roomID)
	return err
}

// IsBlockedByCreator reports whether the room's creator has blocked this
// user (creator_blocked_users) — blocked users can't chat in their rooms.
func (r *Repository) IsBlockedByCreator(ctx context.Context, creatorID, userID uuid.UUID) (bool, error) {
	var blocked bool
	err := r.pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM creator_blocked_users WHERE creator_id = $1 AND blocked_id = $2
		)`, creatorID, userID).Scan(&blocked)
	return blocked, err
}

// ModerationKeywords returns a creator's blocked-keyword list
// (moderation_keywords), enforced on every chat message in their rooms.
func (r *Repository) ModerationKeywords(ctx context.Context, creatorID uuid.UUID) ([]string, error) {
	rows, err := r.pool.Query(ctx,
		`SELECT keyword FROM moderation_keywords WHERE creator_id = $1`, creatorID)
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
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Admin Console global keyword filter (Content Moderation):
	// platform_settings moderation_keywords apply in every room while
	// keyword_auto_hold is on. Best-effort — a missing settings row
	// (pre-migration-011) just means no global list yet.
	var global []string
	var autoHold bool
	if err := r.pool.QueryRow(ctx, `
		SELECT COALESCE((SELECT value_json FROM platform_settings
			WHERE key = 'moderation_keywords'), '[]'::jsonb),
			COALESCE((SELECT (value_json)::boolean FROM platform_settings
			WHERE key = 'keyword_auto_hold'), true)`).Scan(&global, &autoHold); err == nil && autoHold {
		keywords = append(keywords, global...)
	}
	return keywords, nil
}
