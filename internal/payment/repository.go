package payment

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNotFound = errors.New("payment: transaction not found")

type Repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

const txColumns = `
	id, tx_ref, user_id, guest_email, gateway, payment_method, purpose, target_id,
	currency, amount_minor, fee_minor, status, gateway_payload, expires_at, created_at, updated_at`

func scanTx(row pgx.Row) (*Transaction, error) {
	var t Transaction
	err := row.Scan(
		&t.ID, &t.TxRef, &t.UserID, &t.GuestEmail, &t.Gateway, &t.PaymentMethod, &t.Purpose, &t.TargetID,
		&t.Currency, &t.AmountMinor, &t.FeeMinor, &t.Status, &t.GatewayPayload, &t.ExpiresAt, &t.CreatedAt, &t.UpdatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &t, err
}

// Create inserts a new pending transaction before redirecting the user to
// the gateway. paymentMethod is the method the user actually picked — it
// used to be hardcoded to 'card', which made bank-transfer/USSD sessions
// indistinguishable in the ledger.
func (r *Repository) Create(ctx context.Context, txRef string, userID uuid.UUID, gateway, paymentMethod, purpose, targetID, currency string, amountMinor int, expiresAt time.Time) (*Transaction, error) {
	method, err := NormalizePaymentMethod(paymentMethod)
	if err != nil {
		return nil, err
	}
	query := `
		INSERT INTO transactions (tx_ref, user_id, gateway, payment_method, purpose, target_id, currency, amount_minor, status, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'pending', $9)
		RETURNING ` + txColumns
	return scanTx(r.pool.QueryRow(ctx, query, txRef, userID, gateway, method, purpose, targetID, currency, amountMinor, expiresAt))
}

// SetBillingEmail persists the checkout billing email on the
// transaction (transactions.billing_email, migrations/009). Before
// 009 runs it falls back to gateway_payload so the email the payer
// typed is never silently dropped.
func (r *Repository) SetBillingEmail(ctx context.Context, txRef, email string) error {
	if email == "" {
		return nil
	}
	_, err := r.pool.Exec(ctx, `UPDATE transactions SET billing_email = $2, updated_at = now() WHERE tx_ref = $1`, txRef, email)
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "42703" {
		raw, _ := json.Marshal(map[string]string{"billing_email": email})
		_, err = r.pool.Exec(ctx, `UPDATE transactions SET gateway_payload = COALESCE(gateway_payload, '{}'::jsonb) || $2::jsonb, updated_at = now() WHERE tx_ref = $1`, txRef, raw)
	}
	return err
}

// BillingEmail reads back the persisted billing email ("" when none).
func (r *Repository) BillingEmail(ctx context.Context, txRef string) string {
	var email *string
	err := r.pool.QueryRow(ctx, `SELECT billing_email FROM transactions WHERE tx_ref = $1`, txRef).Scan(&email)
	if err == nil && email != nil {
		return *email
	}
	var payload []byte
	if err := r.pool.QueryRow(ctx, `SELECT gateway_payload FROM transactions WHERE tx_ref = $1`, txRef).Scan(&payload); err == nil && len(payload) > 0 {
		var decoded map[string]interface{}
		if json.Unmarshal(payload, &decoded) == nil {
			if value, ok := decoded["billing_email"].(string); ok {
				return value
			}
		}
	}
	return ""
}

// FindByID looks up a transaction by primary key (the admin console
// addresses transactions by id, webhooks by tx_ref).
func (r *Repository) FindByID(ctx context.Context, id uuid.UUID) (*Transaction, error) {
	query := `SELECT ` + txColumns + ` FROM transactions WHERE id = $1`
	return scanTx(r.pool.QueryRow(ctx, query, id))
}

// FindByIDOrTxRef accepts either identifier — used by the admin refund
// endpoint, whose route param has been treated as a tx_ref so far.
func (r *Repository) FindByIDOrTxRef(ctx context.Context, idOrTxRef string) (*Transaction, error) {
	if id, err := uuid.Parse(idOrTxRef); err == nil {
		if tx, err := r.FindByID(ctx, id); err == nil {
			return tx, nil
		}
	}
	return r.FindByTxRef(ctx, idOrTxRef)
}

// MarkExpired flips a still-pending session to expired. The status guard
// means a payment that landed in the meantime is never overwritten.
func (r *Repository) MarkExpired(ctx context.Context, txRef string) error {
	query := `UPDATE transactions SET status = 'expired', updated_at = now() WHERE tx_ref = $1 AND status = 'pending'`
	_, err := r.pool.Exec(ctx, query, txRef)
	return err
}

// FindByTxRef looks up a transaction by its reference — this is what
// gateway webhooks give you back to identify which transaction they're about.
func (r *Repository) FindByTxRef(ctx context.Context, txRef string) (*Transaction, error) {
	query := `SELECT ` + txColumns + ` FROM transactions WHERE tx_ref = $1`
	return scanTx(r.pool.QueryRow(ctx, query, txRef))
}

// MarkSucceeded sets a transaction to succeeded and stores the gateway's
// raw payload for audit purposes. Only call this after independently
// re-querying the gateway to confirm the charge actually succeeded (see
// payment/paystack.go VerifyTransaction) — from the signed webhook or
// the verify endpoint, both go through here.
//
// The status guard is the idempotency claim: webhook and verify can race
// for the same reference, and exactly one of them gets claimed=true and
// fulfils (grant pass / credit coins / start subscription); the loser
// must not fulfil again. 'expired' is claimable too — a bank transfer
// that lands after the session window is still real money paid for this
// reference, so a late success fulfils instead of vanishing.
func (r *Repository) MarkSucceeded(ctx context.Context, txRef string, feeMinor int, payload []byte) (claimed bool, err error) {
	query := `
		UPDATE transactions
		SET status = 'succeeded', fee_minor = $2, gateway_payload = $3, updated_at = now()
		WHERE tx_ref = $1 AND status IN ('pending', 'expired')`
	tag, err := r.pool.Exec(ctx, query, txRef, feeMinor, payload)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// ListPage returns transactions for the admin console's export view, newest first.
func (r *Repository) ListPage(ctx context.Context, limit, offset int) ([]Transaction, error) {
	query := `SELECT ` + txColumns + ` FROM transactions ORDER BY created_at DESC LIMIT $1 OFFSET $2`
	rows, err := r.pool.Query(ctx, query, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	txs := []Transaction{}
	for rows.Next() {
		var t Transaction
		if err := rows.Scan(
			&t.ID, &t.TxRef, &t.UserID, &t.GuestEmail, &t.Gateway, &t.PaymentMethod, &t.Purpose, &t.TargetID,
			&t.Currency, &t.AmountMinor, &t.FeeMinor, &t.Status, &t.GatewayPayload, &t.ExpiresAt, &t.CreatedAt, &t.UpdatedAt,
		); err != nil {
			return nil, err
		}
		txs = append(txs, t)
	}
	return txs, rows.Err()
}

// RefundTransaction marks a transaction refunded in the ledger. Callers
// must call the gateway's refund API FIRST (see refund.go) and only flip
// this once the gateway has accepted — this method alone moves no money.
func (r *Repository) RefundTransaction(ctx context.Context, txRef string) error {
	query := `UPDATE transactions SET status = 'refunded', updated_at = now() WHERE tx_ref = $1 AND status = 'succeeded'`
	tag, err := r.pool.Exec(ctx, query, txRef)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkFailed sets a still-pending transaction to failed, storing the
// gateway payload for debugging. claimed=false means another path
// (webhook/verify/expiry) already settled this reference — leave it.
func (r *Repository) MarkFailed(ctx context.Context, txRef string, payload []byte) (claimed bool, err error) {
	query := `
		UPDATE transactions
		SET status = 'failed', gateway_payload = $2, updated_at = now()
		WHERE tx_ref = $1 AND status = 'pending'`
	tag, err := r.pool.Exec(ctx, query, txRef, payload)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
