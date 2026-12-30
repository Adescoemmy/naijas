package user

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"naija-stream-auth/internal/storage"
)

var (
	ErrNotFound    = errors.New("user: not found")
	ErrEmailTaken  = errors.New("user: email already registered")
	ErrHandleTaken = errors.New("user: handle already taken")
)

type Repository struct {
	pool *pgxpool.Pool
	// Storage resolves avatar/banner object keys into display URLs
	// (public base, else signed GET). Nil-safe: dead/bare values are
	// still filtered, external URLs (Google avatar) still pass.
	// Wired in main.go.
	Storage *storage.Client
}

// imageURL resolves a stored avatar/banner value for a response.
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

const selectColumns = `
	id, email, password_hash, full_name, handle, avatar_url, role,
	preferred_currency, playback_quality, email_verified_at, suspended_at,
	created_at, updated_at`

func (r *Repository) scanRow(row pgx.Row) (*User, error) {
	var u User
	err := row.Scan(
		&u.ID, &u.Email, &u.PasswordHash, &u.FullName, &u.Handle, &u.AvatarURL, &u.Role,
		&u.PreferredCurrency, &u.PlaybackQuality, &u.EmailVerifiedAt, &u.SuspendedAt,
		&u.CreatedAt, &u.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	// Stored avatar is an upload key (or a Google URL); responses
	// carry the resolved display URL, never the bare key.
	u.AvatarURL = r.imageURL(u.AvatarURL)
	return &u, nil
}

// FindByEmail looks up a user by email (case-insensitive, thanks to CITEXT).
func (r *Repository) FindByEmail(ctx context.Context, email string) (*User, error) {
	query := `SELECT ` + selectColumns + ` FROM users WHERE email = $1`
	return r.scanRow(r.pool.QueryRow(ctx, query, email))
}

// FindByID looks up a user by primary key.
func (r *Repository) FindByID(ctx context.Context, id uuid.UUID) (*User, error) {
	query := `SELECT ` + selectColumns + ` FROM users WHERE id = $1`
	return r.scanRow(r.pool.QueryRow(ctx, query, id))
}

// ExistsByEmailOrHandle checks uniqueness before insert, so handlers can
// return a clean 409 instead of relying on a raw constraint-violation error.
func (r *Repository) ExistsByEmailOrHandle(ctx context.Context, email, handle string) (emailTaken bool, handleTaken bool, err error) {
	query := `SELECT
		EXISTS(SELECT 1 FROM users WHERE email = $1),
		EXISTS(SELECT 1 FROM users WHERE handle = $2)`
	err = r.pool.QueryRow(ctx, query, email, handle).Scan(&emailTaken, &handleTaken)
	return
}

// Create inserts a new viewer account and returns the full row.
func (r *Repository) Create(ctx context.Context, email, passwordHash, fullName, handle string) (*User, error) {
	query := `
		INSERT INTO users (email, password_hash, full_name, handle, role)
		VALUES ($1, $2, $3, $4, 'viewer')
		RETURNING ` + selectColumns
	return r.scanRow(r.pool.QueryRow(ctx, query, email, passwordHash, fullName, handle))
}

// SetEmailVerified marks a user's email as verified right now.
func (r *Repository) SetEmailVerified(ctx context.Context, id uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `UPDATE users SET email_verified_at = now(), updated_at = now() WHERE id = $1`, id)
	return err
}

// UpdateProfile applies a partial update to a user's own profile fields.
// Pass nil for any field that shouldn't change. Handle lives on users
// (unique CITEXT — a clash surfaces as ErrHandleTaken). Bio/banner/
// location persist on users since migrations/005 for every account
// (previously bio/banner only stuck for creators, via creator_profiles,
// and location had no column); creator_profiles is kept in sync so the
// studio/creator pages show the same values. Before 005 runs the users
// columns do not exist, so the update retries without them and only
// the creator_profiles copy is written — the old behaviour.
func (r *Repository) UpdateProfile(ctx context.Context, id uuid.UUID, fullName, avatarURL, preferredCurrency, playbackQuality, handle, bio, bannerURL, location *string) (*User, error) {
	query := `
		UPDATE users SET
			full_name = COALESCE($2, full_name),
			avatar_url = COALESCE($3, avatar_url),
			preferred_currency = COALESCE($4, preferred_currency),
			playback_quality = COALESCE($5, playback_quality),
			handle = COALESCE($6, handle),
			bio = COALESCE($7, bio),
			banner_url = COALESCE($8, banner_url),
			location = COALESCE($9, location),
			updated_at = now()
		WHERE id = $1
		RETURNING ` + selectColumns
	updated, err := r.scanRow(r.pool.QueryRow(ctx, query, id, fullName, avatarURL, preferredCurrency, playbackQuality, handle, bio, bannerURL, location))
	if err != nil && IsUndefinedColumn(err) {
		legacy := `
			UPDATE users SET
				full_name = COALESCE($2, full_name),
				avatar_url = COALESCE($3, avatar_url),
				preferred_currency = COALESCE($4, preferred_currency),
				playback_quality = COALESCE($5, playback_quality),
				handle = COALESCE($6, handle),
				updated_at = now()
			WHERE id = $1
			RETURNING ` + selectColumns
		updated, err = r.scanRow(r.pool.QueryRow(ctx, legacy, id, fullName, avatarURL, preferredCurrency, playbackQuality, handle))
	}
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return nil, ErrHandleTaken
		}
		return nil, err
	}
	if bio != nil || bannerURL != nil {
		if _, err := r.pool.Exec(ctx, `
			UPDATE creator_profiles SET
				bio = COALESCE($2, bio),
				banner_url = COALESCE($3, banner_url),
				updated_at = now()
			WHERE user_id = $1`, id, bio, bannerURL); err != nil {
			return nil, err
		}
	}
	return updated, nil
}

// IsUndefinedColumn reports whether err is Postgres 42703 — used to
// degrade gracefully on a database that has not run migrations/005 yet.
func IsUndefinedColumn(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42703"
}

// UpdateRole changes a user's role — used when a user applies as a creator
// (role becomes 'creator' immediately; kyc_status, in creator_profiles,
// is what actually gates creator-only routes via RequireCreator) and by
// the admin console's PATCH /admin/users/:id.
func (r *Repository) UpdateRole(ctx context.Context, id uuid.UUID, role string) error {
	_, err := r.pool.Exec(ctx, `UPDATE users SET role = $2, updated_at = now() WHERE id = $1`, id, role)
	return err
}

// SetSuspended sets or clears a user's suspension — used by the admin console.
func (r *Repository) SetSuspended(ctx context.Context, id uuid.UUID, suspended bool) error {
	if suspended {
		_, err := r.pool.Exec(ctx, `UPDATE users SET suspended_at = now(), updated_at = now() WHERE id = $1`, id)
		return err
	}
	_, err := r.pool.Exec(ctx, `UPDATE users SET suspended_at = NULL, updated_at = now() WHERE id = $1`, id)
	return err
}

// CountAll returns the total number of users — used by the admin overview.
func (r *Repository) CountAll(ctx context.Context) (int, error) {
	var count int
	err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM users`).Scan(&count)
	return count, err
}

// DailyCount is one day of a daily-count series (admin overview chart).
type DailyCount struct {
	Date  string `json:"date"`
	Value int    `json:"value"`
}

// DailySignups returns new-user counts per day for the last `days` days
// (Africa/Lagos dates, oldest first, zero-count days included) — the
// admin overview's engagement series. Real rows only; a quiet day is 0,
// never interpolated.
func (r *Repository) DailySignups(ctx context.Context, days int) ([]DailyCount, error) {
	if days < 1 {
		days = 1
	}
	rows, err := r.pool.Query(ctx, `
		SELECT to_char(day, 'YYYY-MM-DD'), COUNT(u.id)::int
		FROM generate_series(
			(now() AT TIME ZONE 'Africa/Lagos')::date - ($1::int - 1),
			(now() AT TIME ZONE 'Africa/Lagos')::date,
			interval '1 day'
		) AS day
		LEFT JOIN users u
			ON (u.created_at AT TIME ZONE 'Africa/Lagos')::date = day::date
		GROUP BY day
		ORDER BY day`, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	series := []DailyCount{}
	for rows.Next() {
		var point DailyCount
		if err := rows.Scan(&point.Date, &point.Value); err != nil {
			return nil, err
		}
		series = append(series, point)
	}
	return series, rows.Err()
}

// ListPage returns a page of users for the admin console, newest first.
func (r *Repository) ListPage(ctx context.Context, limit, offset int) ([]User, error) {
	query := `SELECT ` + selectColumns + ` FROM users ORDER BY created_at DESC LIMIT $1 OFFSET $2`
	rows, err := r.pool.Query(ctx, query, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	users := []User{}
	for rows.Next() {
		var u User
		if err := rows.Scan(
			&u.ID, &u.Email, &u.PasswordHash, &u.FullName, &u.Handle, &u.AvatarURL, &u.Role,
			&u.PreferredCurrency, &u.PlaybackQuality, &u.EmailVerifiedAt, &u.SuspendedAt,
			&u.CreatedAt, &u.UpdatedAt,
		); err != nil {
			return nil, err
		}
		u.AvatarURL = r.imageURL(u.AvatarURL)
		users = append(users, u)
	}
	return users, rows.Err()
}

// UpdatePasswordHash replaces a user's stored password hash (used on reset).
func (r *Repository) UpdatePasswordHash(ctx context.Context, id uuid.UUID, newHash string) error {
	_, err := r.pool.Exec(ctx, `UPDATE users SET password_hash = $1, updated_at = now() WHERE id = $2`, newHash, id)
	return err
}
