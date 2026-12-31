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

// HistoryEntry is one coin_ledger row shaped for the wallet screens'
// "Recent Activity" list (Journey 8 step 10). Label/detail are
// resolved server-side from the referenced gift/transaction so the
// client never invents copy for a real ledger row.
type HistoryEntry struct {
	ID           uuid.UUID `json:"id"`
	Delta        int       `json:"delta"`
	BalanceAfter int       `json:"balance_after"`
	TxType       string    `json:"tx_type"`
	Label        string    `json:"label"`
	Detail       string    `json:"detail,omitempty"`
	ReferenceID  uuid.UUID `json:"reference_id"`
	CreatedAt    time.Time `json:"created_at"`
}
