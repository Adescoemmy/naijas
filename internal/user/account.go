package user

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

// ErrMigration005 is returned by writes that need the migrations/005
// columns/tables when the database has not run it yet. Handlers turn it
// into a clear 501 instead of a generic 500.
var ErrMigration005 = errors.New("user: migrations/005_gaps.sql has not been run yet")

// TwoFactorEnabled reports whether the email-code second login step is
// on. Any error (including pre-005, where the column is missing) reads
// as off so login never breaks waiting on the migration.
func (r *Repository) TwoFactorEnabled(ctx context.Context, id uuid.UUID) bool {
	var enabled bool
	err := r.pool.QueryRow(ctx, `SELECT twofa_enabled FROM users WHERE id = $1`, id).Scan(&enabled)
	return err == nil && enabled
}

// SetTwoFactor flips the 2FA flag. Needs migrations/005.
func (r *Repository) SetTwoFactor(ctx context.Context, id uuid.UUID, enabled bool) error {
	_, err := r.pool.Exec(ctx, `UPDATE users SET twofa_enabled = $2, updated_at = now() WHERE id = $1`, id, enabled)
	if IsUndefinedColumn(err) {
		return ErrMigration005
	}
	return err
}

// UpdatePreferences merges patch into users.preferences (JSONB) and
// returns the stored object. Needs migrations/005.
func (r *Repository) UpdatePreferences(ctx context.Context, id uuid.UUID, patch map[string]interface{}) (map[string]interface{}, error) {
	raw, err := json.Marshal(patch)
	if err != nil {
		return nil, err
	}
	var stored []byte
	err = r.pool.QueryRow(ctx, `
		UPDATE users SET preferences = preferences || $2::jsonb, updated_at = now()
		WHERE id = $1 RETURNING preferences`, id, raw).Scan(&stored)
	if IsUndefinedColumn(err) {
		return nil, ErrMigration005
	}
	if err != nil {
		return nil, err
	}
	out := map[string]interface{}{}
	_ = json.Unmarshal(stored, &out)
	return out, nil
}

// DeleteDownload removes the caller's offline-download licenses for one
// asset (all devices — the library UI deletes by media id). Returns
// false when there was nothing to delete.
func (r *Repository) DeleteDownload(ctx context.Context, userID, assetID uuid.UUID) (bool, error) {
	tag, err := r.pool.Exec(ctx, `DELETE FROM offline_downloads WHERE user_id = $1 AND asset_id = $2`, userID, assetID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// Export is the GET /me/export payload: everything the account holds,
// in plain JSON the user can keep. Secrets (password hash, token
// hashes, payout bank details) are never included.
type Export struct {
	ExportedAt    time.Time           `json:"exported_at"`
	Profile       PublicView          `json:"profile"`
	Bookmarks     []map[string]string `json:"bookmarks"`
	SavedTracks   []map[string]string `json:"saved_tracks"`
	WatchHistory  []map[string]string `json:"watch_history"`
	Following     []map[string]string `json:"following"`
	Notifications []map[string]string `json:"notifications"`
	ForumPosts    []map[string]string `json:"forum_posts"`
	Transactions  []map[string]string `json:"transactions"`
	Downloads     []map[string]string `json:"downloads"`
}

// ExportData gathers the export rows. Each section is best-effort: a
// missing optional table (pre-migration) yields an empty section
// rather than failing the whole export.
func (r *Repository) ExportData(ctx context.Context, u *User) (*Export, error) {
	out := &Export{
		ExportedAt:    time.Now().UTC(),
		Profile:       r.PublicViewFor(ctx, u),
		Bookmarks:     []map[string]string{},
		SavedTracks:   []map[string]string{},
		WatchHistory:  []map[string]string{},
		Following:     []map[string]string{},
		Notifications: []map[string]string{},
		ForumPosts:    []map[string]string{},
		Transactions:  []map[string]string{},
		Downloads:     []map[string]string{},
	}
	sections := []struct {
		query string
		dest  *[]map[string]string
	}{
		{`SELECT target_type, target_id::text, created_at::text FROM user_bookmarks WHERE user_id = $1 ORDER BY created_at DESC`, &out.Bookmarks},
		{`SELECT m.title, COALESCE(u2.handle, ''), s.saved_at::text FROM saved_tracks s JOIN media_assets m ON m.id = s.asset_id LEFT JOIN users u2 ON u2.id = m.creator_id WHERE s.user_id = $1 ORDER BY s.saved_at DESC`, &out.SavedTracks},
		{`SELECT m.title, m.media_type, w.progress_sec::text, w.completed::text, w.watched_at::text FROM watch_history w JOIN media_assets m ON m.id = w.asset_id WHERE w.user_id = $1 ORDER BY w.watched_at DESC LIMIT 500`, &out.WatchHistory},
		{`SELECT u2.full_name, u2.handle, f.created_at::text FROM creator_follows f JOIN users u2 ON u2.id = f.creator_id WHERE f.follower_id = $1 ORDER BY f.created_at DESC`, &out.Following},
		{`SELECT kind, title, body, created_at::text FROM notifications WHERE user_id = $1 ORDER BY created_at DESC LIMIT 500`, &out.Notifications},
		{`SELECT topic, body, created_at::text FROM forum_posts WHERE author_id = $1 ORDER BY created_at DESC`, &out.ForumPosts},
		{`SELECT tx_ref, purpose, currency, amount_minor::text, status, created_at::text FROM transactions WHERE user_id = $1 ORDER BY created_at DESC LIMIT 500`, &out.Transactions},
		{`SELECT m.title, d.device_id, d.expires_at::text FROM offline_downloads d JOIN media_assets m ON m.id = d.asset_id WHERE d.user_id = $1 ORDER BY d.created_at DESC`, &out.Downloads},
	}
	keys := [][]string{
		{"target_type", "target_id", "created_at"},
		{"title", "creator_handle", "saved_at"},
		{"title", "media_type", "progress_sec", "completed", "watched_at"},
		{"name", "handle", "followed_at"},
		{"kind", "title", "body", "created_at"},
		{"topic", "body", "created_at"},
		{"tx_ref", "purpose", "currency", "amount_minor", "status", "created_at"},
		{"title", "device_id", "expires_at"},
	}
	for i, section := range sections {
		rows, err := r.pool.Query(ctx, section.query, u.ID)
		if err != nil {
			continue
		}
		func() {
			defer rows.Close()
			for rows.Next() {
				values := make([]*string, len(keys[i]))
				dest := make([]interface{}, len(keys[i]))
				for j := range values {
					dest[j] = &values[j]
				}
				if err := rows.Scan(dest...); err != nil {
					continue
				}
				row := map[string]string{}
				for j, key := range keys[i] {
					if values[j] != nil {
						row[key] = *values[j]
					}
				}
				*section.dest = append(*section.dest, row)
			}
		}()
	}
	return out, nil
}

// BlockedUser is one row of GET /me/blocked-users. It reuses the
// creator_blocked_users table (creator_id = the blocking user): the
// table is a plain user->user block list, and the profile-settings
// Blocked Accounts section needs it for viewers too, not only
// KYC-approved creators (who also have /creator/blocked-users).
type BlockedUser struct {
	UserID    uuid.UUID `json:"user_id"`
	FullName  string    `json:"full_name"`
	Handle    string    `json:"handle"`
	AvatarURL *string   `json:"avatar_url,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// ListBlockedUsers returns the caller's blocked accounts, newest first.
func (r *Repository) ListBlockedUsers(ctx context.Context, userID uuid.UUID) ([]BlockedUser, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT b.blocked_id, COALESCE(u.full_name, ''), COALESCE(u.handle, ''), u.avatar_url, b.created_at
		FROM creator_blocked_users b
		LEFT JOIN users u ON u.id = b.blocked_id
		WHERE b.creator_id = $1
		ORDER BY b.created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	blocked := []BlockedUser{}
	for rows.Next() {
		var b BlockedUser
		if err := rows.Scan(&b.UserID, &b.FullName, &b.Handle, &b.AvatarURL, &b.CreatedAt); err != nil {
			return nil, err
		}
		b.AvatarURL = r.imageURL(b.AvatarURL)
		blocked = append(blocked, b)
	}
	return blocked, rows.Err()
}

// BlockUser adds blockedID to the caller's block list.
func (r *Repository) BlockUser(ctx context.Context, userID, blockedID uuid.UUID) error {
	_, err := r.pool.Exec(ctx,
		`INSERT INTO creator_blocked_users (creator_id, blocked_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
		userID, blockedID)
	return err
}

// UnblockUser removes blockedID from the caller's block list.
func (r *Repository) UnblockUser(ctx context.Context, userID, blockedID uuid.UUID) error {
	_, err := r.pool.Exec(ctx,
		`DELETE FROM creator_blocked_users WHERE creator_id = $1 AND blocked_id = $2`,
		userID, blockedID)
	return err
}
