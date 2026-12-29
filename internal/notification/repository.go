package notification

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Kind values match the CHECK constraint on notifications.kind.
const (
	KindLiveAlert     = "live_alert"
	KindTicketReceipt = "ticket_receipt"
	KindCoinCredit    = "coin_credit"
	KindCreatorUpdate = "creator_update"
	KindSystem        = "system"
)

type Notification struct {
	ID        uuid.UUID  `json:"id"`
	Kind      string     `json:"kind"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	ActionURL *string    `json:"action_url,omitempty"`
	ReadAt    *time.Time `json:"read_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

type Repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

// ErrMigration005: notifications.cleared_at arrives with migrations/005.
var ErrMigration005 = errors.New("notification: migrations/005_gaps.sql has not been run yet")

func isUndefinedColumn(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42703"
}

// ListForUser returns uncleared notifications, newest first. Before
// migrations/005 there is no cleared_at, so the query retries without
// the filter and simply lists everything.
func (r *Repository) ListForUser(ctx context.Context, userID uuid.UUID, limit int) ([]Notification, error) {
	query := `
		SELECT id, kind, title, body, action_url, read_at, created_at
		FROM notifications WHERE user_id = $1 AND cleared_at IS NULL
		ORDER BY created_at DESC LIMIT $2`
	rows, err := r.pool.Query(ctx, query, userID, limit)
	if err != nil && isUndefinedColumn(err) {
		rows, err = r.pool.Query(ctx, `
			SELECT id, kind, title, body, action_url, read_at, created_at
			FROM notifications WHERE user_id = $1 ORDER BY created_at DESC LIMIT $2`, userID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := []Notification{}
	for rows.Next() {
		var n Notification
		if err := rows.Scan(&n.ID, &n.Kind, &n.Title, &n.Body, &n.ActionURL, &n.ReadAt, &n.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, n)
	}
	return items, rows.Err()
}

// MarkRead marks the given notification ids (owned by userID) as read.
// Passing an empty slice marks ALL of the user's notifications read.
func (r *Repository) MarkRead(ctx context.Context, userID uuid.UUID, ids []uuid.UUID) error {
	if len(ids) == 0 {
		_, err := r.pool.Exec(ctx, `UPDATE notifications SET read_at = now() WHERE user_id = $1 AND read_at IS NULL`, userID)
		return err
	}
	_, err := r.pool.Exec(ctx, `UPDATE notifications SET read_at = now() WHERE user_id = $1 AND id = ANY($2) AND read_at IS NULL`, userID, ids)
	return err
}

// Create inserts a notification — used internally by other modules
// (e.g. a ticket_receipt notification after a successful event-pass purchase).
// Not directly exposed as its own endpoint.
func (r *Repository) Create(ctx context.Context, userID uuid.UUID, kind, title, body string, actionURL *string) error {
	query := `INSERT INTO notifications (user_id, kind, title, body, action_url) VALUES ($1, $2, $3, $4, $5)`
	_, err := r.pool.Exec(ctx, query, userID, kind, title, body, actionURL)
	return err
}

// RegisterPushToken upserts a device push token — used by POST /devices/push-token.
func (r *Repository) RegisterPushToken(ctx context.Context, userID uuid.UUID, platform, token string) error {
	query := `
		INSERT INTO device_push_tokens (user_id, platform, token)
		VALUES ($1, $2, $3)
		ON CONFLICT (token) DO UPDATE SET user_id = EXCLUDED.user_id, platform = EXCLUDED.platform, updated_at = now()`
	_, err := r.pool.Exec(ctx, query, userID, platform, token)
	return err
}

// ClearedCount is how many notifications Restore would bring back.
// Zero before migrations/005.
func (r *Repository) ClearedCount(ctx context.Context, userID uuid.UUID) int {
	var count int
	err := r.pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM notifications WHERE user_id = $1 AND cleared_at IS NOT NULL`, userID).Scan(&count)
	if err != nil {
		return 0
	}
	return count
}

// Clear soft-deletes every visible notification (cleared_at = now).
// Rows stay in the table so Restore can undo it.
func (r *Repository) Clear(ctx context.Context, userID uuid.UUID) (int, error) {
	tag, err := r.pool.Exec(ctx,
		`UPDATE notifications SET cleared_at = now() WHERE user_id = $1 AND cleared_at IS NULL`, userID)
	if isUndefinedColumn(err) {
		return 0, ErrMigration005
	}
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// Restore brings back every cleared notification.
func (r *Repository) Restore(ctx context.Context, userID uuid.UUID) (int, error) {
	tag, err := r.pool.Exec(ctx,
		`UPDATE notifications SET cleared_at = NULL WHERE user_id = $1 AND cleared_at IS NOT NULL`, userID)
	if isUndefinedColumn(err) {
		return 0, ErrMigration005
	}
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}
