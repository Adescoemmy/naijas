package guest

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNotFound = errors.New("guest: not found")

// Repository owns the guest-only queries: transactions with a guest_email
// instead of a user_id, and the guest_magic_tokens table. Tier/event reads
// reuse event.Repository (see Handler.Events) rather than duplicating them.
type Repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

// CreateGuestTransaction inserts a pending event-pass transaction for a
// buyer with no account: user_id stays NULL, guest_email carries identity.
// target_id stores the tier id, exactly like the signed-in checkout, so
// the existing webhook fulfilment can find the event the same way.
func (r *Repository) CreateGuestTransaction(ctx context.Context, txRef, guestEmail, gateway, paymentMethod, tierID, currency string, amountMinor int, expiresAt time.Time) (uuid.UUID, error) {
	query := `
		INSERT INTO transactions (tx_ref, user_id, guest_email, gateway, payment_method, purpose, target_id, currency, amount_minor, status, expires_at)
		VALUES ($1, NULL, $2, $3, $4, 'event_pass', $5, $6, $7, 'pending', $8)
		RETURNING id`
	var id uuid.UUID
	err := r.pool.QueryRow(ctx, query, txRef, guestEmail, gateway, paymentMethod, tierID, currency, amountMinor, expiresAt).Scan(&id)
	return id, err
}

// HasGuestPass reports whether this email already paid for this event as a
// guest — blocks buying the same pass twice from the checkout page.
func (r *Repository) HasGuestPass(ctx context.Context, guestEmail string, eventID uuid.UUID) (bool, error) {
	// target_id holds the tier id as text; join through the tier to the event.
	query := `
		SELECT EXISTS(
			SELECT 1 FROM transactions tx
			JOIN event_ticket_tiers tier ON tier.id::text = tx.target_id
			WHERE tx.guest_email = $1 AND tier.event_id = $2
			  AND tx.purpose = 'event_pass' AND tx.status = 'succeeded'
		)`
	var exists bool
	err := r.pool.QueryRow(ctx, query, guestEmail, eventID).Scan(&exists)
	return exists, err
}

// MagicTokenRecord mirrors a guest_magic_tokens row (hash only, never raw).
type MagicTokenRecord struct {
	ID            uuid.UUID
	Email         string
	EventID       *uuid.UUID
	TransactionID *uuid.UUID
	TokenHash     string
	ExpiresAt     time.Time
	UsedAt        *time.Time
	CreatedAt     time.Time
}

// CreateMagicToken stores the hash of an issued watch link.
func (r *Repository) CreateMagicToken(ctx context.Context, email string, eventID, transactionID uuid.UUID, tokenHash string, expiresAt time.Time) error {
	query := `
		INSERT INTO guest_magic_tokens (email, event_id, transaction_id, token_hash, expires_at)
		VALUES ($1, $2, $3, $4, $5)`
	_, err := r.pool.Exec(ctx, query, email, eventID, transactionID, tokenHash, expiresAt)
	return err
}

// FindMagicTokenByHash looks a presented link up by its hash.
func (r *Repository) FindMagicTokenByHash(ctx context.Context, tokenHash string) (*MagicTokenRecord, error) {
	query := `
		SELECT id, email, event_id, transaction_id, token_hash, expires_at, used_at, created_at
		FROM guest_magic_tokens WHERE token_hash = $1`
	var rec MagicTokenRecord
	err := r.pool.QueryRow(ctx, query, tokenHash).Scan(
		&rec.ID, &rec.Email, &rec.EventID, &rec.TransactionID, &rec.TokenHash,
		&rec.ExpiresAt, &rec.UsedAt, &rec.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

// HasLiveMagicToken reports whether an unexpired link already exists for a
// transaction — webhook retries must not mint (and email) a second link.
func (r *Repository) HasLiveMagicToken(ctx context.Context, transactionID uuid.UUID) (bool, error) {
	query := `SELECT EXISTS(SELECT 1 FROM guest_magic_tokens WHERE transaction_id = $1 AND expires_at > now())`
	var exists bool
	err := r.pool.QueryRow(ctx, query, transactionID).Scan(&exists)
	return exists, err
}

// MarkMagicTokenUsed stamps first use. The link stays usable until it
// expires — a buyer refreshing the watch page must not lock themselves
// out — so used_at is an audit stamp, not a one-time burn.
func (r *Repository) MarkMagicTokenUsed(ctx context.Context, id uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `UPDATE guest_magic_tokens SET used_at = COALESCE(used_at, now()) WHERE id = $1`, id)
	return err
}

// TransactionStatus returns a transaction's status and guest email, for
// the watch endpoint's entitlement check.
func (r *Repository) TransactionStatus(ctx context.Context, transactionID uuid.UUID) (status string, guestEmail *string, err error) {
	query := `SELECT status, guest_email FROM transactions WHERE id = $1`
	err = r.pool.QueryRow(ctx, query, transactionID).Scan(&status, &guestEmail)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, ErrNotFound
	}
	return status, guestEmail, err
}

// PlaybackURL finds the stream URL for an event: the live room's HLS URL
// while live, or the same room's URL afterwards as the replay. Returns
// found=false when the event has no room/URL yet (not started, or the
// replay has not been published) — the caller still returns entitlement.
func (r *Repository) PlaybackURL(ctx context.Context, eventID uuid.UUID) (string, bool, error) {
	query := `
		SELECT playback_hls_url FROM live_rooms
		WHERE event_id = $1 AND playback_hls_url IS NOT NULL AND playback_hls_url <> ''
		  AND status IN ('live', 'ended')
		ORDER BY (status = 'live') DESC, created_at DESC
		LIMIT 1`
	var playbackURL string
	err := r.pool.QueryRow(ctx, query, eventID).Scan(&playbackURL)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return playbackURL, true, nil
}

// GuestTransaction is the status-polling view of a guest purchase.
type GuestTransaction struct {
	TxRef         string
	Status        string
	GuestEmail    string
	Currency      string
	AmountMinor   int
	Gateway       string
	PaymentMethod string
	TierID        string
	ExpiresAt     *time.Time
	CreatedAt     time.Time
}

// FindGuestTransactionByRef looks a guest transaction up by tx_ref.
// Only rows with a guest_email match, so this can never read a
// signed-in buyer's transaction.
func (r *Repository) FindGuestTransactionByRef(ctx context.Context, txRef string) (*GuestTransaction, error) {
	var tx GuestTransaction
	err := r.pool.QueryRow(ctx, `
		SELECT tx_ref, status, guest_email, currency, amount_minor, gateway,
			COALESCE(payment_method, 'card'), target_id, expires_at, created_at
		FROM transactions
		WHERE tx_ref = $1 AND guest_email IS NOT NULL`, txRef).Scan(
		&tx.TxRef, &tx.Status, &tx.GuestEmail, &tx.Currency, &tx.AmountMinor,
		&tx.Gateway, &tx.PaymentMethod, &tx.TierID, &tx.ExpiresAt, &tx.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &tx, nil
}
