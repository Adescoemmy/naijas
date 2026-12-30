package forum

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"naija-stream-auth/internal/storage"
)

// Topic values match the CHECK constraint on forum_posts.topic.
const (
	TopicGist     = "gist"
	TopicPolitics = "politics"
	TopicCulture  = "culture"
)

var ErrNotFound = errors.New("forum: not found")

// ErrMigration005: forum_reactions arrives with migrations/005.
var ErrMigration005 = errors.New("forum: migrations/005_gaps.sql has not been run yet")

type Post struct {
	ID            uuid.UUID `json:"id"`
	AuthorID      uuid.UUID `json:"author_id"`
	AuthorName    string    `json:"author_name"`
	AuthorHandle  string    `json:"author_handle"`
	AvatarURL     *string   `json:"avatar_url,omitempty"`
	Topic         string    `json:"topic"`
	Body          string    `json:"body"`
	IsPinned      bool      `json:"is_pinned"`
	ShareCount    int       `json:"share_count"`
	ReplyCount    int       `json:"reply_count"`
	ReactionCount int       `json:"reaction_count"`
	Reacted       bool      `json:"reacted"`
	CreatedAt     time.Time `json:"created_at"`
	// Replies is only populated by the detail endpoint.
	Replies []Reply `json:"replies,omitempty"`
}

type Reply struct {
	ID           uuid.UUID `json:"id"`
	PostID       uuid.UUID `json:"post_id"`
	UserID       uuid.UUID `json:"user_id"`
	AuthorName   string    `json:"author_name"`
	AuthorHandle string    `json:"author_handle"`
	AvatarURL    *string   `json:"avatar_url,omitempty"`
	Body         string    `json:"body"`
	CreatedAt    time.Time `json:"created_at"`
}

type Repository struct {
	pool *pgxpool.Pool
	// Storage resolves image object keys into display URLs.
	// Nil-safe filtering still applies. Wired in main.go.
	Storage *storage.Client
}

func (r *Repository) imageURL(stored *string) *string {
	if r == nil {
		var client *storage.Client
		return client.ResolveImageURL(stored)
	}
	return r.Storage.ResolveImageURL(stored)
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

// postColumns is the shared SELECT list for list + detail. $VIEWER is
// replaced with the viewer placeholder for the reacted check. The
// reaction subqueries need forum_reactions (005); callers retry with
// postColumnsLegacy on undefined-table so browsing works pre-005.
const postColumns = `
	p.id, p.author_id, COALESCE(u.full_name, ''), COALESCE(u.handle, ''), u.avatar_url,
	p.topic, p.body, p.is_pinned, p.share_count,
	(SELECT COUNT(*) FROM forum_replies fr WHERE fr.post_id = p.id),
	(SELECT COUNT(*) FROM forum_reactions rx WHERE rx.post_id = p.id),
	EXISTS(SELECT 1 FROM forum_reactions rx WHERE rx.post_id = p.id AND rx.user_id = $VIEWER),
	p.created_at`

const postColumnsLegacy = `
	p.id, p.author_id, COALESCE(u.full_name, ''), COALESCE(u.handle, ''), u.avatar_url,
	p.topic, p.body, p.is_pinned, p.share_count,
	(SELECT COUNT(*) FROM forum_replies fr WHERE fr.post_id = p.id),
	0, false,
	p.created_at`

func (r *Repository) scanPost(rows pgx.Rows) (Post, error) {
	var p Post
	err := rows.Scan(&p.ID, &p.AuthorID, &p.AuthorName, &p.AuthorHandle, &p.AvatarURL,
		&p.Topic, &p.Body, &p.IsPinned, &p.ShareCount, &p.ReplyCount,
		&p.ReactionCount, &p.Reacted, &p.CreatedAt)
	if err == nil {
		p.AvatarURL = r.imageURL(p.AvatarURL)
	}
	return p, err
}

func isUndefinedTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "42703")
}

func (r *Repository) queryPosts(ctx context.Context, query string, args ...interface{}) ([]Post, error) {
	rows, err := r.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	posts := []Post{}
	for rows.Next() {
		p, err := r.scanPost(rows)
		if err != nil {
			return nil, err
		}
		posts = append(posts, p)
	}
	return posts, rows.Err()
}

// ListPosts returns posts (pinned first) with author display fields
// and reply/reaction counts. viewerID may be uuid.Nil for guests —
// reacted is then always false.
func (r *Repository) ListPosts(ctx context.Context, topic string, limit int, viewerID uuid.UUID) ([]Post, error) {
	query := `
		SELECT ` + strings.Replace(postColumns, "$VIEWER", "$3", 1) + `
		FROM forum_posts p
		LEFT JOIN users u ON u.id = p.author_id
		WHERE ($1 = '' OR p.topic = $1)
		ORDER BY p.is_pinned DESC, p.created_at DESC
		LIMIT $2`
	posts, err := r.queryPosts(ctx, query, topic, limit, viewerID)
	if err != nil && isUndefinedTable(err) {
		legacy := `
			SELECT ` + postColumnsLegacy + `
			FROM forum_posts p
			LEFT JOIN users u ON u.id = p.author_id
			WHERE ($1 = '' OR p.topic = $1)
			ORDER BY p.is_pinned DESC, p.created_at DESC
			LIMIT $2`
		return r.queryPosts(ctx, legacy, topic, limit)
	}
	return posts, err
}

// GetPost returns one post with its replies (oldest first), author
// fields on both. ErrNotFound when the post does not exist.
func (r *Repository) GetPost(ctx context.Context, postID, viewerID uuid.UUID) (*Post, error) {
	query := `
		SELECT ` + strings.Replace(postColumns, "$VIEWER", "$2", 1) + `
		FROM forum_posts p
		LEFT JOIN users u ON u.id = p.author_id
		WHERE p.id = $1`
	posts, err := r.queryPosts(ctx, query, postID, viewerID)
	if err != nil && isUndefinedTable(err) {
		legacy := `
			SELECT ` + postColumnsLegacy + `
			FROM forum_posts p
			LEFT JOIN users u ON u.id = p.author_id
			WHERE p.id = $1`
		posts, err = r.queryPosts(ctx, legacy, postID)
	}
	if err != nil {
		return nil, err
	}
	if len(posts) == 0 {
		return nil, ErrNotFound
	}
	post := posts[0]
	replies, err := r.ListReplies(ctx, postID)
	if err != nil {
		return nil, err
	}
	post.Replies = replies
	post.ReplyCount = len(replies)
	return &post, nil
}

// ListReplies returns a post's replies with author display fields.
func (r *Repository) ListReplies(ctx context.Context, postID uuid.UUID) ([]Reply, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT fr.id, fr.post_id, fr.user_id, COALESCE(u.full_name, ''),
			COALESCE(u.handle, ''), u.avatar_url, fr.body, fr.created_at
		FROM forum_replies fr
		LEFT JOIN users u ON u.id = fr.user_id
		WHERE fr.post_id = $1
		ORDER BY fr.created_at ASC`, postID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	replies := []Reply{}
	for rows.Next() {
		var rep Reply
		if err := rows.Scan(&rep.ID, &rep.PostID, &rep.UserID, &rep.AuthorName,
			&rep.AuthorHandle, &rep.AvatarURL, &rep.Body, &rep.CreatedAt); err != nil {
			return nil, err
		}
		rep.AvatarURL = r.imageURL(rep.AvatarURL)
		replies = append(replies, rep)
	}
	return replies, rows.Err()
}

func (r *Repository) CreatePost(ctx context.Context, authorID uuid.UUID, topic, body string) (*Post, error) {
	var id uuid.UUID
	err := r.pool.QueryRow(ctx, `
		INSERT INTO forum_posts (author_id, topic, body)
		VALUES ($1, $2, $3) RETURNING id`, authorID, topic, body).Scan(&id)
	if err != nil {
		return nil, err
	}
	return r.GetPost(ctx, id, authorID)
}

func (r *Repository) CreateReply(ctx context.Context, postID, userID uuid.UUID, body string) (*Reply, error) {
	var rep Reply
	err := r.pool.QueryRow(ctx, `
		INSERT INTO forum_replies (post_id, user_id, body)
		VALUES ($1, $2, $3)
		RETURNING id, post_id, user_id, body, created_at`, postID, userID, body).
		Scan(&rep.ID, &rep.PostID, &rep.UserID, &rep.Body, &rep.CreatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" {
			return nil, ErrNotFound
		}
		return nil, err
	}
	_ = r.pool.QueryRow(ctx, `SELECT COALESCE(full_name, ''), COALESCE(handle, ''), avatar_url FROM users WHERE id = $1`, userID).
		Scan(&rep.AuthorName, &rep.AuthorHandle, &rep.AvatarURL)
	rep.AvatarURL = r.imageURL(rep.AvatarURL)
	return &rep, nil
}

// ToggleReaction adds the caller's reaction, or removes it when it
// already exists. Returns the new count + state. ErrNotFound for a
// missing post, ErrMigration005 before the table exists.
func (r *Repository) ToggleReaction(ctx context.Context, postID, userID uuid.UUID) (count int, reacted bool, err error) {
	var exists bool
	err = r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM forum_posts WHERE id = $1)`, postID).Scan(&exists)
	if err != nil {
		return 0, false, err
	}
	if !exists {
		return 0, false, ErrNotFound
	}
	tag, err := r.pool.Exec(ctx, `DELETE FROM forum_reactions WHERE post_id = $1 AND user_id = $2`, postID, userID)
	if err != nil {
		if isUndefinedTable(err) {
			return 0, false, ErrMigration005
		}
		return 0, false, err
	}
	if tag.RowsAffected() == 0 {
		if _, err := r.pool.Exec(ctx, `
			INSERT INTO forum_reactions (post_id, user_id) VALUES ($1, $2)
			ON CONFLICT (post_id, user_id) DO NOTHING`, postID, userID); err != nil {
			if isUndefinedTable(err) {
				return 0, false, ErrMigration005
			}
			return 0, false, err
		}
		reacted = true
	}
	err = r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM forum_reactions WHERE post_id = $1`, postID).Scan(&count)
	return count, reacted, err
}

// IncrementShareCount is used by POST /shares/redirect when the shared
// entity is a forum post (the only entity the schema tracks a share
// counter for).
func (r *Repository) IncrementShareCount(ctx context.Context, postID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `UPDATE forum_posts SET share_count = share_count + 1 WHERE id = $1`, postID)
	return err
}
