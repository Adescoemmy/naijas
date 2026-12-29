package wallet

import (
	"time"

	"github.com/google/uuid"
)

// tx_type values match the CHECK constraint on coin_ledger.tx_type.
const (
	TxTypeRecharge   = "recharge"
	TxTypeGiftSent   = "gift_sent"
	TxTypeGiftRefund = "gift_refund"
	TxTypePromoBonus = "promo_bonus"
)

// Wallet mirrors a row in coin_wallets.
type Wallet struct {
	UserID    uuid.UUID `json:"user_id"`
	Balance   int       `json:"balance"`
	UpdatedAt time.Time `json:"updated_at"`
}

// LedgerEntry mirrors a row in coin_ledger — an immutable audit trail that
// coin_wallets.balance must always reconcile against.
type LedgerEntry struct {
	ID           uuid.UUID
	UserID       uuid.UUID
	Delta        int
	BalanceAfter int
	TxType       string
	ReferenceID  uuid.UUID
	CreatedAt    time.Time
}
