package otp

import (
	"context"
	"crypto/subtle"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNotFound = errors.New("otp: no matching code found")

type Repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

// Create inserts a new OTP row and returns its generated ID, first
// invalidating every still-active code for the same user+purpose.
// That invalidation matters: FindLatestActive only checks the newest
// code, so without it an older code would become "the latest active"
// again once the newer one is consumed — a reset code could be
// replayed after a resend. After Create, exactly one code is live.
//
// expires_at is computed in Go and passed as a timestamp, rather than
// relying on Postgres to parse Go's duration string format as an interval.
func (r *Repository) Create(ctx context.Context, userID uuid.UUID, purpose, codeHash string, ttl time.Duration) (uuid.UUID, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `
		UPDATE otp_codes SET consumed_at = now()
		WHERE user_id = $1 AND purpose = $2 AND consumed_at IS NULL`,
		userID, purpose); err != nil {
		return uuid.Nil, err
	}
	var id uuid.UUID
	expiresAt := time.Now().Add(ttl)
	err = tx.QueryRow(ctx, `
		INSERT INTO otp_codes (user_id, purpose, code_hash, expires_at)
		VALUES ($1, $2, $3, $4)
		RETURNING id`, userID, purpose, codeHash, expiresAt).Scan(&id)
	if err != nil {
		return uuid.Nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

// FindLatestActive returns the newest, not-yet-consumed OTP row for a user+purpose.
func (r *Repository) FindLatestActive(ctx context.Context, userID uuid.UUID, purpose string) (*Code, error) {
	query := `
		SELECT id, user_id, purpose, code_hash, attempts, expires_at, consumed_at, created_at
		FROM otp_codes
		WHERE user_id = $1 AND purpose = $2 AND consumed_at IS NULL
		ORDER BY created_at DESC
		LIMIT 1`

	var c Code
	err := r.pool.QueryRow(ctx, query, userID, purpose).Scan(
		&c.ID, &c.UserID, &c.Purpose, &c.CodeHash, &c.Attempts, &c.ExpiresAt, &c.ConsumedAt, &c.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// VerifyAndConsume checks a submitted code against the live OTP for
// user+purpose and consumes it on success. It enforces, in the
// database rather than by read-then-write in Go:
//
//   - expiry (expires_at > now() in the claim UPDATE),
//   - attempt lockout (the claim only succeeds while attempts <
//     maxAttempts, and increments atomically, so parallel guesses
//     cannot slip past the cap the way a stale read could),
//   - single use (consuming is a conditional UPDATE; a concurrent
//     redemption of the same code loses and reports false).
//
// A wrong guess that reaches maxAttempts invalidates the code, so the
// user must request a fresh one. maxAttempts <= 0 means 5.
func (r *Repository) VerifyAndConsume(ctx context.Context, userID uuid.UUID, purpose, submittedCode string, maxAttempts int) (bool, error) {
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	code, err := r.FindLatestActive(ctx, userID, purpose)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if code.IsExpired() {
		return false, nil
	}

	// Claim one attempt atomically. No row back means the code was
	// consumed, expired, or hit the attempt cap since the read above.
	var attempts int
	err = r.pool.QueryRow(ctx, `
		UPDATE otp_codes SET attempts = attempts + 1
		WHERE id = $1 AND consumed_at IS NULL AND expires_at > now() AND attempts < $2
		RETURNING attempts`, code.ID, maxAttempts).Scan(&attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = r.Invalidate(ctx, code.ID)
		return false, nil
	}
	if err != nil {
		return false, err
	}

	if subtle.ConstantTimeCompare([]byte(Hash(submittedCode)), []byte(code.CodeHash)) != 1 {
		if attempts >= maxAttempts {
			_ = r.Invalidate(ctx, code.ID)
		}
		return false, nil
	}

	consumed, err := r.markConsumed(ctx, code.ID)
	if err != nil {
		return false, err
	}
	return consumed, nil
}

// IncrementAttempts bumps the attempts counter by 1 and returns the new value.
func (r *Repository) IncrementAttempts(ctx context.Context, id uuid.UUID) (int, error) {
	var attempts int
	query := `UPDATE otp_codes SET attempts = attempts + 1 WHERE id = $1 RETURNING attempts`
	err := r.pool.QueryRow(ctx, query, id).Scan(&attempts)
	return attempts, err
}

// MarkConsumed flags a code as used so it can never be redeemed again.
func (r *Repository) MarkConsumed(ctx context.Context, id uuid.UUID) error {
	_, err := r.markConsumed(ctx, id)
	return err
}

// markConsumed is the conditional single-use claim: it reports false
// when the code was already consumed by a concurrent request.
func (r *Repository) markConsumed(ctx context.Context, id uuid.UUID) (bool, error) {
	tag, err := r.pool.Exec(ctx,
		`UPDATE otp_codes SET consumed_at = now() WHERE id = $1 AND consumed_at IS NULL`, id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// Invalidate marks a code consumed without it having been successfully used —
// e.g. once attempts exceed the configured maximum, forcing a resend.
func (r *Repository) Invalidate(ctx context.Context, id uuid.UUID) error {
	return r.MarkConsumed(ctx, id)
}
