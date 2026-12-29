package creator

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Transfer clients, declared as interfaces here because creator cannot
// import payment (payment -> event -> creator would be a cycle). The
// concrete *payment.PaystackClient / *payment.FlutterwaveClient satisfy
// these structurally, so main.go can assign them directly.
type PaystackTransferer interface {
	Configured() bool
	CreateTransferRecipient(accountName, accountNumber, bankCode, currency string) (string, error)
	InitiateTransfer(amountMinor int, recipientCode, reference, reason string) (string, error)
}

type FlutterwaveTransferer interface {
	Configured() bool
	InitiateTransfer(accountBank, accountNumber string, amountMinor int, currency, reference, narration string) (string, error)
}

// PayoutBankDetails is where a creator's money goes. It is only ever sent
// to the gateway — never logged, never returned in an API response.
type PayoutBankDetails struct {
	Gateway       string // "paystack" or "flutterwave"
	BankCode      string
	AccountNumber string
	AccountName   string
}

func (d *PayoutBankDetails) complete() bool {
	return d != nil && d.BankCode != "" && d.AccountNumber != "" && d.AccountName != ""
}

// PayoutBankDetails reads the payout destination saved on the creator
// profile (payout_gateway / payout_bank_code / payout_account_number /
// payout_account_name). If those columns don't exist yet in the live
// schema, or the creator hasn't filled them in, this returns (nil, nil):
// the payout then falls back to pending manual review instead of failing.
func (r *Repository) PayoutBankDetails(ctx context.Context, creatorID uuid.UUID) (*PayoutBankDetails, error) {
	var gateway, bankCode, accountNumber, accountName *string
	err := r.pool.QueryRow(ctx, `
		SELECT payout_gateway, payout_bank_code, payout_account_number, payout_account_name
		FROM creator_profiles WHERE user_id = $1`, creatorID).
		Scan(&gateway, &bankCode, &accountNumber, &accountName)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		// Most likely the payout columns aren't in the schema yet. Treat
		// as "no details on file" — manual review — rather than a 500.
		return nil, nil
	}
	d := &PayoutBankDetails{}
	if gateway != nil {
		d.Gateway = *gateway
	}
	if bankCode != nil {
		d.BankCode = *bankCode
	}
	if accountNumber != nil {
		d.AccountNumber = *accountNumber
	}
	if accountName != nil {
		d.AccountName = *accountName
	}
	if !d.complete() {
		return nil, nil
	}
	return d, nil
}

// UpdatePayoutStatus moves a payout row between pending / processing /
// paid / failed as the gateway transfer progresses.
func (r *Repository) UpdatePayoutStatus(ctx context.Context, payoutID uuid.UUID, status string) error {
	_, err := r.pool.Exec(ctx,
		`UPDATE creator_payouts SET status = $2, updated_at = now() WHERE id = $1`, payoutID, status)
	if err != nil {
		// updated_at may not exist on creator_payouts yet; retry without it
		// so the status — the part that matters — still lands.
		_, err = r.pool.Exec(ctx,
			`UPDATE creator_payouts SET status = $2 WHERE id = $1`, payoutID, status)
	}
	return err
}

// attemptPayoutTransfer tries to actually move the money. It returns
// attempted=false (with no error) when a gateway transfer isn't possible
// — no bank details, gateway not configured, or a currency the gateway
// route doesn't support — meaning the payout stays pending for manual
// review by finance. An attempted transfer that the gateway rejects
// returns the error; the bookkeeping row is kept either way.
func (h *Handler) attemptPayoutTransfer(payoutID uuid.UUID, currency string, amountMinor int, details *PayoutBankDetails) (attempted bool, err error) {
	if !details.complete() {
		return false, nil
	}
	// Our payout row id doubles as the gateway reference, so a retry after
	// a timeout can be reconciled instead of paying the creator twice.
	reference := "payout-" + payoutID.String()

	switch details.Gateway {
	case "flutterwave":
		if h.Flutterwave == nil || !h.Flutterwave.Configured() {
			return false, nil
		}
		_, err := h.Flutterwave.InitiateTransfer(details.BankCode, details.AccountNumber,
			amountMinor, currency, reference, "Naija Stream creator payout")
		return true, err
	case "paystack", "":
		// Paystack transfers here are Nigerian bank (nuban) only.
		if h.Paystack == nil || !h.Paystack.Configured() || currency != "NGN" {
			return false, nil
		}
		recipient, err := h.Paystack.CreateTransferRecipient(
			details.AccountName, details.AccountNumber, details.BankCode, currency)
		if err != nil {
			return true, err
		}
		_, err = h.Paystack.InitiateTransfer(amountMinor, recipient, reference, "Naija Stream creator payout")
		return true, err
	default:
		return false, nil
	}
}
