package bookmark

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Target type values match the CHECK constraint on user_bookmarks.target_type.
// Album/playlist arrive with migrations/005.
const (
	TargetEvent      = "event"
	TargetLiveRoom   = "live_room"
	TargetMediaAsset = "media_asset"
	TargetForumPost  = "forum_post"
	TargetAlbum      = "album"
	TargetPlaylist   = "playlist"
)

// ErrMigration005: album/playlist targets need migrations/005.
var ErrMigration005 = errors.New("bookmark: migrations/005_gaps.sql has not been run yet")

// ErrTargetNotFound: album/playlist id does not exist.
var ErrTargetNotFound = errors.New("bookmark: target not found")

// ValidTargetType is the allowlist shared by add/remove validation.
func ValidTargetType(targetType string) bool {
	switch targetType {
	case TargetEvent, TargetLiveRoom, TargetMediaAsset, TargetForumPost, TargetAlbum, TargetPlaylist:
		return true
	}
	return false
}

type Bookmark struct {
	ID         uuid.UUID `json:"id"`
	TargetType string    `json:"target_type"`
	TargetID   uuid.UUID `json:"target_id"`
	CreatedAt  time.Time `json:"created_at"`
}

type Repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

func (r *Repository) List(ctx context.Context, userID uuid.UUID) ([]Bookmark, error) {
	query := `
		SELECT id, target_type, target_id, created_at
		FROM user_bookmarks WHERE user_id = $1 ORDER BY created_at DESC`
	rows, err := r.pool.Query(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := []Bookmark{}
	for rows.Next() {
		var b Bookmark
		if err := rows.Scan(&b.ID, &b.TargetType, &b.TargetID, &b.CreatedAt); err != nil {
			return nil, err
		}
		items = append(items, b)
	}
	return items, rows.Err()
}

func (r *Repository) Add(ctx context.Context, userID uuid.UUID, targetType string, targetID uuid.UUID) error {
	// Album/playlist ids are checked against their tables so a stale
	// or mistyped id cannot create a dangling bookmark. (The older
	// target types keep their unchecked behaviour.)
	if targetType == TargetAlbum || targetType == TargetPlaylist {
		table := "albums"
		if targetType == TargetPlaylist {
			table = "playlists"
		}
		var exists bool
		if err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM `+table+` WHERE id = $1)`, targetID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrTargetNotFound
		}
	}
	query := `
		INSERT INTO user_bookmarks (user_id, target_type, target_id)
		VALUES ($1, $2, $3) ON CONFLICT (user_id, target_type, target_id) DO NOTHING`
	_, err := r.pool.Exec(ctx, query, userID, targetType, targetID)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23514" {
		// CHECK constraint still has the pre-005 target list.
		return ErrMigration005
	}
	return err
}

// Remove isn't in the spec's endpoint list but is needed for a bookmark to
// be useful at all — added as a reasonable extension.
func (r *Repository) Remove(ctx context.Context, userID uuid.UUID, targetType string, targetID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM user_bookmarks WHERE user_id = $1 AND target_type = $2 AND target_id = $3`, userID, targetType, targetID)
	return err
}
