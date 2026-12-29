package wallet

import (
	"context"
	"errors"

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
