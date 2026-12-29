package token

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrRefreshNotFound = errors.New("token: refresh token not found or already used")

// RefreshToken mirrors a row in refresh_tokens.
type RefreshToken struct {
	ID         uuid.UUID
	UserID     uuid.UUID
	FamilyID   uuid.UUID
	TokenHash  string
	DeviceInfo *string
	// MFA marks a session that completed the admin OTP step; rotation
	// preserves it so refreshed admin access tokens keep the mfa claim.
	MFA       bool
	ExpiresAt time.Time
	RevokedAt *time.Time
	CreatedAt time.Time
}

func (t *RefreshToken) IsExpired() bool { return time.Now().After(t.ExpiresAt) }
func (t *RefreshToken) IsRevoked() bool { return t.RevokedAt != nil }

type RefreshRepository struct {
	pool *pgxpool.Pool
}

func NewRefreshRepository(pool *pgxpool.Pool) *RefreshRepository {
	return &RefreshRepository{pool: pool}
}

// Create starts a brand-new session: a fresh family_id for a new login,
// or reuse an existing family_id when rotating an existing session's token.
// expires_at is computed in Go and passed as a timestamp (see the same note
// in internal/otp/repository.go).
func (r *RefreshRepository) Create(ctx context.Context, userID, familyID uuid.UUID, tokenHash string, deviceInfo *string, ttl time.Duration) error {
	return r.create(ctx, userID, familyID, tokenHash, deviceInfo, ttl, false)
}

// CreateWithMFA is Create for sessions that completed admin MFA. It needs
// the refresh_tokens.mfa column (migrations/003); before that migration
// runs it falls back to a plain insert so admin login still works — the
// session just loses the mfa claim on refresh until 003 is applied.
func (r *RefreshRepository) CreateWithMFA(ctx context.Context, userID, familyID uuid.UUID, tokenHash string, deviceInfo *string, ttl time.Duration, mfa bool) error {
	return r.create(ctx, userID, familyID, tokenHash, deviceInfo, ttl, mfa)
}

func (r *RefreshRepository) create(ctx context.Context, userID, familyID uuid.UUID, tokenHash string, deviceInfo *string, ttl time.Duration, mfa bool) error {
	expiresAt := time.Now().Add(ttl)
	if mfa {
		_, err := r.pool.Exec(ctx, `
			INSERT INTO refresh_tokens (user_id, family_id, token_hash, device_info, expires_at, mfa)
			VALUES ($1, $2, $3, $4, $5, true)`, userID, familyID, tokenHash, deviceInfo, expiresAt)
		if err == nil {
			return nil
		}
		// Likely pre-003 (no mfa column): fall through to the plain insert.
	}
	_, err := r.pool.Exec(ctx, `
		INSERT INTO refresh_tokens (user_id, family_id, token_hash, device_info, expires_at)
		VALUES ($1, $2, $3, $4, $5)`, userID, familyID, tokenHash, deviceInfo, expiresAt)
	return err
}

// FindByHash looks up a refresh token by its hash (never by raw value).
func (r *RefreshRepository) FindByHash(ctx context.Context, tokenHash string) (*RefreshToken, error) {
	var t RefreshToken
	// mfa column arrives with migrations/003; retry without it so refresh
	// keeps working on a database that has not run 003 yet.
	err := r.pool.QueryRow(ctx, `
		SELECT id, user_id, family_id, token_hash, device_info, COALESCE(mfa, false), expires_at, revoked_at, created_at
		FROM refresh_tokens WHERE token_hash = $1`, tokenHash).Scan(
		&t.ID, &t.UserID, &t.FamilyID, &t.TokenHash, &t.DeviceInfo, &t.MFA, &t.ExpiresAt, &t.RevokedAt, &t.CreatedAt,
	)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		err = r.pool.QueryRow(ctx, `
			SELECT id, user_id, family_id, token_hash, device_info, expires_at, revoked_at, created_at
			FROM refresh_tokens WHERE token_hash = $1`, tokenHash).Scan(
			&t.ID, &t.UserID, &t.FamilyID, &t.TokenHash, &t.DeviceInfo, &t.ExpiresAt, &t.RevokedAt, &t.CreatedAt,
		)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrRefreshNotFound
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// Revoke marks a single refresh token row as revoked (e.g. after rotation).
func (r *RefreshRepository) Revoke(ctx context.Context, id uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `UPDATE refresh_tokens SET revoked_at = now() WHERE id = $1`, id)
	return err
}

// RevokeFamily revokes every token in a family — call this the moment a
// revoked/expired token is presented again, since that's the signature of
// a stolen refresh token being replayed.
func (r *RefreshRepository) RevokeFamily(ctx context.Context, familyID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `UPDATE refresh_tokens SET revoked_at = now() WHERE family_id = $1 AND revoked_at IS NULL`, familyID)
	return err
}

// RevokeAllForUser kills every session a user has — call this on password reset.
func (r *RefreshRepository) RevokeAllForUser(ctx context.Context, userID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `UPDATE refresh_tokens SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, userID)
	return err
}

// RevokeIfActive atomically revokes a token only if it is still live,
// reporting whether this caller won the claim. Refresh rotation uses
// it so two concurrent presentations of the same token cannot both
// rotate: the loser is indistinguishable from a replayed stolen
// token and is treated as reuse (whole family revoked). That makes
// single-flight refresh on the frontend a requirement, not a nicety.
func (r *RefreshRepository) RevokeIfActive(ctx context.Context, id uuid.UUID) (bool, error) {
	tag, err := r.pool.Exec(ctx,
		`UPDATE refresh_tokens SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL`, id)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// Session is one signed-in device for the profile screen: a refresh
// token family (rotation keeps the family, so one row per family —
// the newest live token). ID is the family id; revoking it signs that
// device out. Token hashes are never exposed.
type Session struct {
	ID         uuid.UUID `json:"id"`
	DeviceInfo *string   `json:"device_info,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	Current    bool      `json:"current"`
}

// ListSessions returns the user's live sessions, newest first.
// currentFamily (from the caller's refresh cookie, uuid.Nil when
// unknown) marks the session making the request.
func (r *RefreshRepository) ListSessions(ctx context.Context, userID, currentFamily uuid.UUID) ([]Session, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT DISTINCT ON (family_id) family_id, device_info, created_at, expires_at
		FROM refresh_tokens
		WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > now()
		ORDER BY family_id, created_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sessions := []Session{}
	for rows.Next() {
		var s Session
		if err := rows.Scan(&s.ID, &s.DeviceInfo, &s.CreatedAt, &s.ExpiresAt); err != nil {
			return nil, err
		}
		s.Current = currentFamily != uuid.Nil && s.ID == currentFamily
		sessions = append(sessions, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Current session first, then newest.
	for i := 1; i < len(sessions); i++ {
		for j := i; j > 0 && sessionLess(sessions[j], sessions[j-1]); j-- {
			sessions[j], sessions[j-1] = sessions[j-1], sessions[j]
		}
	}
	return sessions, nil
}

func sessionLess(a, b Session) bool {
	if a.Current != b.Current {
		return a.Current
	}
	return a.CreatedAt.After(b.CreatedAt)
}

// RevokeSessionFamily signs one device out. Scoped to the owner so a
// guessed family id cannot revoke someone else's session. Returns
// false when no live session matched.
func (r *RefreshRepository) RevokeSessionFamily(ctx context.Context, userID, familyID uuid.UUID) (bool, error) {
	tag, err := r.pool.Exec(ctx, `
		UPDATE refresh_tokens SET revoked_at = now()
		WHERE user_id = $1 AND family_id = $2 AND revoked_at IS NULL`, userID, familyID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// RevokeOtherSessions signs out every device except keepFamily — used
// after a password change so a stolen session does not survive it.
func (r *RefreshRepository) RevokeOtherSessions(ctx context.Context, userID, keepFamily uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE refresh_tokens SET revoked_at = now()
		WHERE user_id = $1 AND family_id <> $2 AND revoked_at IS NULL`, userID, keepFamily)
	return err
}
