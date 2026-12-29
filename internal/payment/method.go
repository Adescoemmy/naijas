package payment

import (
	"errors"
	"strings"
	"time"
)

// Payment method values stored in transactions.payment_method. These are
// our own names; each gateway calls them something slightly different, so
// the mapping to gateway vocabulary lives here and nowhere else.
const (
	MethodCard         = "card"
	MethodBankTransfer = "bank_transfer"
	MethodUSSD         = "ussd"
	MethodMobileWallet = "mobile_wallet"
)

// BankTransferTTL is how long a bank-transfer checkout stays payable.
// Transfers are slow to arrive, but holding a session open indefinitely
// would let people pay into a stale reference — 15 minutes is the window
// the frontend countdown shows.
const BankTransferTTL = 15 * time.Minute

var ErrInvalidPaymentMethod = errors.New("payment: payment_method must be card, bank_transfer, ussd or mobile_wallet")

// NormalizePaymentMethod defaults an empty value to card (older clients
// that don't send the field yet) and rejects anything unknown, so a typo
// fails fast at checkout instead of silently charging by card.
func NormalizePaymentMethod(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", MethodCard:
		return MethodCard, nil
	case MethodBankTransfer, MethodUSSD, MethodMobileWallet:
		return strings.ToLower(strings.TrimSpace(raw)), nil
	default:
		return "", ErrInvalidPaymentMethod
	}
}

// PaystackChannels intentionally returns nil: all payments are handled
// by the Paystack popup, which presents card, bank transfer and USSD
// itself. Sending a channels list would restrict the popup to one
// method, so the stored payment_method no longer limits checkout.
func PaystackChannels(method string) []string {
	return nil
}

// FlutterwavePaymentOptions intentionally returns "": like Paystack,
// the gateway presents every enabled method itself instead of our
// frontend pre-selecting one.
func FlutterwavePaymentOptions(method string) string {
	return ""
}

// CheckoutExpiry picks the session deadline: bank transfers get the short
// fixed window, everything else uses the caller's normal checkout TTL.
func CheckoutExpiry(method string, now time.Time, ttl time.Duration) time.Time {
	if method == MethodBankTransfer {
		return now.Add(BankTransferTTL)
	}
	if ttl <= 0 {
		ttl = 30 * time.Minute // same default main.go passes; never expire instantly
	}
	return now.Add(ttl)
}

// ExpiresInSeconds is the countdown the frontend renders; clamped at zero
// so an overdue session never shows a negative timer.
func ExpiresInSeconds(expiresAt *time.Time, now time.Time) int {
	if expiresAt == nil {
		return 0
	}
	secs := int(expiresAt.Sub(now).Seconds())
	if secs < 0 {
		return 0
	}
	return secs
}

// IsExpiredBankTransfer reports whether a pending bank-transfer session
// has run past its window and should be flipped to expired on read.
func IsExpiredBankTransfer(tx *Transaction, now time.Time) bool {
	return tx != nil && tx.Status == StatusPending &&
		tx.PaymentMethod == MethodBankTransfer &&
		tx.ExpiresAt != nil && !tx.ExpiresAt.After(now)
}
