package payment

import (
	"time"

	"github.com/google/uuid"
)

// Gateway values match the CHECK constraint on transactions.gateway.
const (
	GatewayPaystack    = "paystack"
	GatewayFlutterwave = "flutterwave"
)

// Purpose values match the CHECK constraint on transactions.purpose.
const (
	PurposeEventPass    = "event_pass"
	PurposeCoinBundle   = "coin_bundle"
	PurposeSubscription = "subscription"
)

// Status values match the CHECK constraint on transactions.status.
const (
	StatusPending    = "pending"
	StatusProcessing = "processing"
	StatusSucceeded  = "succeeded"
	StatusFailed     = "failed"
	StatusExpired    = "expired"
	StatusRefunded   = "refunded"
)

// Transaction mirrors a row in the transactions table.
type Transaction struct {
	ID             uuid.UUID  `json:"id"`
	TxRef          string     `json:"tx_ref"`
	UserID         *uuid.UUID `json:"user_id,omitempty"`
	GuestEmail     *string    `json:"guest_email,omitempty"`
	BillingEmail   string     `json:"billing_email,omitempty"`
	Gateway        string     `json:"gateway"`
	PaymentMethod  string     `json:"payment_method"`
	Purpose        string     `json:"purpose"`
	TargetID       string     `json:"target_id"` // UUID (event_pass/coin_bundle) or plan_code (subscription), stored as text
	Currency       string     `json:"currency"`
	AmountMinor    int        `json:"amount_minor"`
	FeeMinor       int        `json:"fee_minor"`
	Status         string     `json:"status"`
	GatewayPayload []byte     `json:"-"` // raw JSON as returned by the gateway; not serialized in API responses
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}
