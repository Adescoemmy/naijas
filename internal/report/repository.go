package report

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Target type values match the CHECK constraint on moderation_reports.target_type.
const (
	TargetEvent       = "event"
	TargetLiveRoom    = "live_room"
	TargetMediaAsset  = "media_asset"
	TargetComment     = "comment"
	TargetChatMessage = "chat_message"
	TargetUser        = "user"
)

type Repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

func (r *Repository) Create(ctx context.Context, reporterID uuid.UUID, targetType string, targetID uuid.UUID, reason string, notes *string) (uuid.UUID, error) {
	var id uuid.UUID
	query := `
		INSERT INTO moderation_reports (reporter_id, target_type, target_id, reason, notes)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id`
	err := r.pool.QueryRow(ctx, query, reporterID, targetType, targetID, reason, notes).Scan(&id)
	return id, err
}

// Report mirrors a row in moderation_reports — used by the admin console.
type Report struct {
	ID         uuid.UUID `json:"id"`
	ReporterID uuid.UUID `json:"reporter_id"`
	TargetType string    `json:"target_type"`
	TargetID   uuid.UUID `json:"target_id"`
	Reason     string    `json:"reason"`
	Notes      *string   `json:"notes,omitempty"`
	Status     string    `json:"status"`
	CreatedAt  time.Time `json:"created_at"`
	// Display enrichment for the admin queue (joined, best-effort):
	// who reported it, what the target is called, who owns it.
	ReporterHandle string `json:"reporter_handle,omitempty"`
	TargetTitle    string `json:"target_title,omitempty"`
	OwnerHandle    string `json:"owner_handle,omitempty"`
}

// ListOpen returns reports awaiting admin action, oldest first.
func (r *Repository) ListOpen(ctx context.Context, limit int) ([]Report, error) {
	query := `
		SELECT mr.id, mr.reporter_id, mr.target_type, mr.target_id, mr.reason,
			mr.notes, mr.status, mr.created_at,
			COALESCE(rep.handle, ''),
			COALESCE(e.title, lr.title, ma.title, vc.body, lcm.body, fp.body, tu.full_name, ''),
			COALESCE(owner.handle, '')
		FROM moderation_reports mr
		LEFT JOIN users rep ON rep.id = mr.reporter_id
		LEFT JOIN events e ON mr.target_type = 'event' AND e.id = mr.target_id
		LEFT JOIN live_rooms lr ON mr.target_type = 'live_room' AND lr.id = mr.target_id
		LEFT JOIN media_assets ma ON mr.target_type = 'media_asset' AND ma.id = mr.target_id
		LEFT JOIN video_comments vc ON mr.target_type = 'comment' AND vc.id = mr.target_id
		LEFT JOIN live_chat_messages lcm ON mr.target_type = 'chat_message' AND lcm.id = mr.target_id
		LEFT JOIN forum_posts fp ON mr.target_type = 'forum_post' AND fp.id = mr.target_id
		LEFT JOIN users tu ON mr.target_type = 'user' AND tu.id = mr.target_id
		LEFT JOIN users owner ON owner.id = COALESCE(
			e.creator_id, lr.creator_id, ma.creator_id, vc.user_id, lcm.user_id, fp.author_id, tu.id)
		WHERE mr.status = 'open' ORDER BY mr.created_at ASC LIMIT $1`
	rows, err := r.pool.Query(ctx, query, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	reports := []Report{}
	for rows.Next() {
		var rep Report
		if err := rows.Scan(&rep.ID, &rep.ReporterID, &rep.TargetType, &rep.TargetID, &rep.Reason, &rep.Notes, &rep.Status, &rep.CreatedAt, &rep.ReporterHandle, &rep.TargetTitle, &rep.OwnerHandle); err != nil {
			return nil, err
		}
		reports = append(reports, rep)
	}
	return reports, rows.Err()
}

// Resolve marks a report resolved (status: warned, removed, or dismissed) by an admin.
func (r *Repository) Resolve(ctx context.Context, id, resolverID uuid.UUID, status string) error {
	query := `UPDATE moderation_reports SET status = $2, resolved_by = $3, resolved_at = now() WHERE id = $1`
	_, err := r.pool.Exec(ctx, query, id, status, resolverID)
	return err
}

// TargetForumPost arrives with migrations/005 (CHECK constraint).
const TargetForumPost = "forum_post"

// ResolveResult describes what enforcement actually did, so the admin
// UI can say "removed and blocked" instead of guessing.
type ResolveResult struct {
	Resolution  string     `json:"resolution"`
	TargetType  string     `json:"target_type"`
	ActionTaken string     `json:"action_taken"`
	BlockedUser *uuid.UUID `json:"blocked_user_id,omitempty"`
}

// ownerQuery finds the user responsible for a report target.
func ownerQuery(targetType string) string {
	switch targetType {
	case TargetEvent:
		return `SELECT creator_id FROM events WHERE id = $1`
	case TargetLiveRoom:
		return `SELECT creator_id FROM live_rooms WHERE id = $1`
	case TargetMediaAsset:
		return `SELECT creator_id FROM media_assets WHERE id = $1`
	case TargetComment:
		// A comment id may be a video comment or a forum reply.
		return `SELECT user_id FROM (
			SELECT user_id FROM video_comments WHERE id = $1
			UNION ALL SELECT user_id FROM forum_replies WHERE id = $1) c LIMIT 1`
	case TargetChatMessage:
		return `SELECT user_id FROM live_chat_messages WHERE id = $1`
	case TargetForumPost:
		return `SELECT author_id FROM forum_posts WHERE id = $1`
	case TargetUser:
		return `SELECT id FROM users WHERE id = $1`
	}
	return ""
}

// removalStatement is the content-removal write per target type.
// Media goes unlisted + failed so every catalog/chart query (which
// filters published+public) drops it; events/rooms terminate; chat
// and video comments soft-delete; forum posts/replies hard-delete
// (no deleted_at column); a user target is suspended.
func removalStatement(targetType string) (query, action string) {
	switch targetType {
	case TargetEvent:
		return `UPDATE events SET status = 'terminated', updated_at = now() WHERE id = $1`, "event terminated"
	case TargetLiveRoom:
		return `UPDATE live_rooms SET status = 'terminated', ended_at = COALESCE(ended_at, now()) WHERE id = $1`, "live room terminated"
	case TargetMediaAsset:
		return `UPDATE media_assets SET visibility = 'unlisted', transcode_status = 'failed', is_featured = false WHERE id = $1`, "media removed from catalog"
	case TargetComment:
		return `UPDATE video_comments SET deleted_at = now() WHERE id = $1 AND deleted_at IS NULL`, "comment deleted"
	case TargetChatMessage:
		return `UPDATE live_chat_messages SET deleted_at = now(), is_pinned = false WHERE id = $1 AND deleted_at IS NULL`, "chat message deleted"
	case TargetForumPost:
		return `DELETE FROM forum_posts WHERE id = $1`, "forum post deleted"
	case TargetUser:
		return `UPDATE users SET suspended_at = now(), updated_at = now() WHERE id = $1 AND role IN ('viewer', 'creator')`, "user suspended"
	}
	return "", ""
}

// ResolveWithAction resolves a report and enforces it in one
// transaction:
//   - removed: the target content is deleted/terminated (above);
//     with blockUser, the responsible account is also suspended and
//     signed out everywhere (the designed "Delete & Block User").
//     Admin-role accounts are never suspended this way.
//   - warned: the responsible user gets a system notification.
//   - dismissed: no enforcement, report only.
//
// Resolving an already-resolved report is a no-op returning its
// stored status, so double-clicks cannot re-delete or re-warn.
func (r *Repository) ResolveWithAction(ctx context.Context, id, resolverID uuid.UUID, resolution string, blockUser bool) (*ResolveResult, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	var targetType, status string
	var targetID uuid.UUID
	err = tx.QueryRow(ctx, `
		SELECT target_type, target_id, status FROM moderation_reports
		WHERE id = $1 FOR UPDATE`, id).Scan(&targetType, &targetID, &status)
	if err != nil {
		return nil, err
	}
	result := &ResolveResult{Resolution: resolution, TargetType: targetType, ActionTaken: "report marked " + resolution}
	if status != "open" {
		result.Resolution = status
		result.ActionTaken = "already resolved as " + status
		return result, tx.Commit(ctx)
	}

	// Responsible user (best-effort: content may already be gone).
	var ownerID *uuid.UUID
	if q := ownerQuery(targetType); q != "" {
		var owner uuid.UUID
		if err := tx.QueryRow(ctx, q, targetID).Scan(&owner); err == nil {
			ownerID = &owner
		}
	}

	switch resolution {
	case "removed":
		if q, action := removalStatement(targetType); q != "" {
			if _, err := tx.Exec(ctx, q, targetID); err != nil {
				return nil, err
			}
			result.ActionTaken = action
		}
		if targetType == TargetComment {
			// Forum-reply half of the comment target.
			if _, err := tx.Exec(ctx, `DELETE FROM forum_replies WHERE id = $1`, targetID); err != nil {
				return nil, err
			}
		}
		if blockUser && ownerID != nil && targetType != TargetUser {
			tag, err := tx.Exec(ctx, `
				UPDATE users SET suspended_at = now(), updated_at = now()
				WHERE id = $1 AND role IN ('viewer', 'creator')`, *ownerID)
			if err != nil {
				return nil, err
			}
			if tag.RowsAffected() > 0 {
				if _, err := tx.Exec(ctx, `
					UPDATE refresh_tokens SET revoked_at = now()
					WHERE user_id = $1 AND revoked_at IS NULL`, *ownerID); err != nil {
					return nil, err
				}
				result.BlockedUser = ownerID
				result.ActionTaken += "; owner suspended and signed out"
			}
		}
		if targetType == TargetUser && ownerID != nil {
			if _, err := tx.Exec(ctx, `
				UPDATE refresh_tokens SET revoked_at = now()
				WHERE user_id = $1 AND revoked_at IS NULL`, *ownerID); err != nil {
				return nil, err
			}
			result.BlockedUser = ownerID
		}
	case "warned":
		if ownerID != nil {
			if _, err := tx.Exec(ctx, `
				INSERT INTO notifications (user_id, kind, title, body)
				VALUES ($1, 'system', 'Content warning',
					'Our moderation team reviewed reported content on your account. Please keep to the community rules — repeated violations can lead to removal or suspension.')`,
				*ownerID); err != nil {
				return nil, err
			}
			result.ActionTaken = "owner warned by notification"
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE moderation_reports SET status = $2, resolved_by = $3, resolved_at = now()
		WHERE id = $1`, id, resolution, resolverID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return result, nil
}
