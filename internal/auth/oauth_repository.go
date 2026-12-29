package auth

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"naija-stream-auth/internal/user"
)

// OAuthRepository owns the oauth_accounts table (provider identities linked
// to local users) plus the one user insert OAuth needs. It lives in auth,
// not user, because nothing outside sign-in should touch linked identities.
type OAuthRepository struct {
	pool *pgxpool.Pool
}

func NewOAuthRepository(pool *pgxpool.Pool) *OAuthRepository {
	return &OAuthRepository{pool: pool}
}

// FindUserID returns the local user linked to a provider identity.
// found=false (with a nil error) means this Google account has never
// signed in here before — the caller then tries linking by email.
func (r *OAuthRepository) FindUserID(ctx context.Context, provider, providerUserID string) (userID uuid.UUID, found bool, err error) {
	query := `SELECT user_id FROM oauth_accounts WHERE provider = $1 AND provider_user_id = $2`
	err = r.pool.QueryRow(ctx, query, provider, providerUserID).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, err
	}
	return userID, true, nil
}

// Link records that a provider identity belongs to a local user.
// ON CONFLICT DO NOTHING keeps a double-submit (or a race between two
// first sign-ins) from failing the login that already succeeded.
func (r *OAuthRepository) Link(ctx context.Context, userID uuid.UUID, provider, providerUserID string) error {
	query := `
		INSERT INTO oauth_accounts (user_id, provider, provider_user_id)
		VALUES ($1, $2, $3)
		ON CONFLICT DO NOTHING`
	_, err := r.pool.Exec(ctx, query, userID, provider, providerUserID)
	return err
}

// CreateVerifiedUser inserts a viewer whose email Google has already
// verified, so email_verified_at is set at birth and no OTP round-trip is
// needed. passwordHash must be a hash of a random secret nobody knows —
// OAuth users have no usable password until they set one via reset.
func (r *OAuthRepository) CreateVerifiedUser(ctx context.Context, email, passwordHash, fullName, handle string, avatarURL *string) (*user.User, error) {
	// Column list mirrors user.Repository's selectColumns; duplicated here
	// because that constant is unexported and this insert is auth-only.
	query := `
		INSERT INTO users (email, password_hash, full_name, handle, avatar_url, role, email_verified_at)
		VALUES ($1, $2, $3, $4, $5, 'viewer', now())
		RETURNING id, email, password_hash, full_name, handle, avatar_url, role,
			preferred_currency, playback_quality, email_verified_at, suspended_at,
			created_at, updated_at`
	var u user.User
	err := r.pool.QueryRow(ctx, query, email, passwordHash, fullName, handle, avatarURL).Scan(
		&u.ID, &u.Email, &u.PasswordHash, &u.FullName, &u.Handle, &u.AvatarURL, &u.Role,
		&u.PreferredCurrency, &u.PlaybackQuality, &u.EmailVerifiedAt, &u.SuspendedAt,
		&u.CreatedAt, &u.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &u, nil
}
