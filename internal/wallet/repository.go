package wallet

import (
	"context"
	"errors"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrInsufficientBalance = errors.New("wallet: insufficient coin balance")
	ErrNotFound            = errors.New("wallet: not found")
)

type Repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

// GetOrCreate ensures a wallet row exists for a user (new accounts start at
// zero) and returns the current balance.
func (r *Repository) GetOrCreate(ctx context.Context, userID uuid.UUID) (*Wallet, error) {
	_, err := r.pool.Exec(ctx, `INSERT INTO coin_wallets (user_id) VALUES ($1) ON CONFLICT (user_id) DO NOTHING`, userID)
	if err != nil {
		return nil, err
	}

	var w Wallet
	err = r.pool.QueryRow(ctx, `SELECT user_id, balance, updated_at FROM coin_wallets WHERE user_id = $1`, userID).
		Scan(&w.UserID, &w.Balance, &w.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &w, err
}

// Credit adds coins to a user's wallet (recharge, promo bonus, or a refund)
// and records the matching ledger entry, inside a single SERIALIZABLE
// transaction so balance and ledger can never drift apart.
func (r *Repository) Credit(ctx context.Context, userID uuid.UUID, amount int, txType string, referenceID uuid.UUID) error {
	if amount <= 0 {
		return errors.New("wallet: credit amount must be positive")
	}
	return r.applyDelta(ctx, userID, amount, txType, referenceID)
}

// Debit removes coins from a user's wallet (spending on a gift) and records
// the matching ledger entry. Fails with ErrInsufficientBalance rather than
// letting balance go negative — the CHECK (balance >= 0) constraint is a
// last line of defense, this is the actual business-logic guard.
func (r *Repository) Debit(ctx context.Context, userID uuid.UUID, amount int, txType string, referenceID uuid.UUID) error {
	if amount <= 0 {
		return errors.New("wallet: debit amount must be positive")
	}
	return r.applyDelta(ctx, userID, -amount, txType, referenceID)
}

func (r *Repository) applyDelta(ctx context.Context, userID uuid.UUID, delta int, txType string, referenceID uuid.UUID) error {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) // no-op if already committed

	// Lock the wallet row for the duration of this transaction.
	var currentBalance int
	err = tx.QueryRow(ctx, `SELECT balance FROM coin_wallets WHERE user_id = $1 FOR UPDATE`, userID).Scan(&currentBalance)
	if errors.Is(err, pgx.ErrNoRows) {
		// Wallet doesn't exist yet — create it at zero, then proceed.
		if _, err := tx.Exec(ctx, `INSERT INTO coin_wallets (user_id, balance) VALUES ($1, 0)`, userID); err != nil {
			return err
		}
		currentBalance = 0
	} else if err != nil {
		return err
	}

	newBalance := currentBalance + delta
	if newBalance < 0 {
		return ErrInsufficientBalance
	}

	if _, err := tx.Exec(ctx, `UPDATE coin_wallets SET balance = $1, updated_at = now() WHERE user_id = $2`, newBalance, userID); err != nil {
		return err
	}

	query := `
		INSERT INTO coin_ledger (user_id, delta, balance_after, tx_type, reference_id)
		VALUES ($1, $2, $3, $4, $5)`
	if _, err := tx.Exec(ctx, query, userID, delta, newBalance, txType, referenceID); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

// ListHistory returns the caller's most recent ledger entries,
// newest first, for the wallet "Recent Activity" list. Gift debits
// resolve to the gift name/quantity and recharges to the Paystack
// transaction reference; anything unresolved still returns the raw
// ledger row with a generic label rather than being dropped.
func (r *Repository) ListHistory(ctx context.Context, userID uuid.UUID, limit int) ([]HistoryEntry, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	query := `
		SELECT l.id, l.delta, l.balance_after, l.tx_type, l.reference_id, l.created_at,
		       COALESCE(gc.name, ''), COALESCE(gt.quantity, 0),
		       COALESCE(tx.tx_ref, '')
		FROM coin_ledger l
		LEFT JOIN gift_transactions gt ON gt.id = l.reference_id
		LEFT JOIN gift_catalog gc ON gc.code = gt.gift_code
		LEFT JOIN transactions tx ON tx.id = l.reference_id
		WHERE l.user_id = $1
		ORDER BY l.created_at DESC, l.id DESC
		LIMIT $2`
	rows, err := r.pool.Query(ctx, query, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	entries := []HistoryEntry{}
	for rows.Next() {
		var e HistoryEntry
		var giftName, txRef string
		var quantity int
		if err := rows.Scan(&e.ID, &e.Delta, &e.BalanceAfter, &e.TxType, &e.ReferenceID, &e.CreatedAt, &giftName, &quantity, &txRef); err != nil {
			return nil, err
		}
		switch e.TxType {
		case TxTypeRecharge:
			e.Label = "Paystack Wallet Top-Up"
			if txRef != "" {
				e.Detail = "Ref " + txRef
			}
		case TxTypeGiftSent:
			if giftName != "" && quantity > 0 {
				e.Label = "Gift sent"
				e.Detail = giftName
				if quantity > 1 {
					e.Detail = giftName + " ×" + strconv.Itoa(quantity)
				}
			} else {
				e.Label = "Gift sent"
			}
		case TxTypeGiftRefund:
			e.Label = "Gift refund"
			e.Detail = giftName
		case TxTypePromoBonus:
			e.Label = "Promo bonus"
		default:
			e.Label = "Wallet activity"
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}
