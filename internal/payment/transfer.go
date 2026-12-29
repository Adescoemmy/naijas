package payment

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Payout transfers: paying creators out to their bank account. Bank details
// pass through these calls to the gateway only — never log them, and error
// messages here deliberately never echo account numbers back.

// CreateTransferRecipient registers a creator's bank account with Paystack
// and returns the recipient_code a transfer is then sent to. Paystack
// requires this two-step dance; there is no direct-to-account transfer.
func (c *PaystackClient) CreateTransferRecipient(accountName, accountNumber, bankCode, currency string) (recipientCode string, err error) {
	if !c.Configured() {
		return "", fmt.Errorf("paystack transfer recipient: %w", ErrGatewayNotConfigured)
	}
	if accountName == "" || accountNumber == "" || bankCode == "" {
		return "", errors.New("paystack transfer recipient: account name, account number and bank code are required")
	}
	if currency == "" {
		currency = "NGN"
	}
	raw, err := json.Marshal(map[string]string{
		"type":           "nuban", // Nigerian bank account
		"name":           accountName,
		"account_number": accountNumber,
		"bank_code":      bankCode,
		"currency":       currency,
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequest(http.MethodPost, paystackBaseURL+"/transferrecipient", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.secretKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("paystack transfer recipient: %w", err)
	}
	defer resp.Body.Close()

	var parsed struct {
		Status  bool   `json:"status"`
		Message string `json:"message"`
		Data    struct {
			RecipientCode string `json:"recipient_code"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", fmt.Errorf("paystack transfer recipient: could not parse response: %w", err)
	}
	if !parsed.Status || parsed.Data.RecipientCode == "" {
		return "", fmt.Errorf("paystack transfer recipient failed: %s", parsed.Message)
	}
	return parsed.Data.RecipientCode, nil
}

// InitiateTransfer sends money from our Paystack balance to a recipient
// created above. reference should be our payout row id so a retry can be
// reconciled instead of paying twice. Returns Paystack's transfer_code.
func (c *PaystackClient) InitiateTransfer(amountMinor int, recipientCode, reference, reason string) (transferCode string, err error) {
	if !c.Configured() {
		return "", fmt.Errorf("paystack transfer: %w", ErrGatewayNotConfigured)
	}
	if amountMinor <= 0 || recipientCode == "" {
		return "", errors.New("paystack transfer: positive amount and recipient are required")
	}
	raw, err := json.Marshal(map[string]interface{}{
		"source":    "balance",
		"amount":    amountMinor, // minor units, like charges
		"recipient": recipientCode,
		"reference": reference,
		"reason":    reason,
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequest(http.MethodPost, paystackBaseURL+"/transfer", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.secretKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("paystack transfer: %w", err)
	}
	defer resp.Body.Close()

	var parsed struct {
		Status  bool   `json:"status"`
		Message string `json:"message"`
		Data    struct {
			TransferCode string `json:"transfer_code"`
			Status       string `json:"status"` // success, pending, otp, ...
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", fmt.Errorf("paystack transfer: could not parse response: %w", err)
	}
	if !parsed.Status {
		return "", fmt.Errorf("paystack transfer failed: %s", parsed.Message)
	}
	// "otp" means the account has transfer OTP confirmation on — the money
	// has NOT moved yet, so surface it instead of pretending it has.
	if strings.EqualFold(parsed.Data.Status, "otp") {
		return parsed.Data.TransferCode, errors.New("paystack transfer is waiting for OTP confirmation in the Paystack dashboard")
	}
	return parsed.Data.TransferCode, nil
}

// InitiateTransfer sends a Flutterwave payout straight to a bank account
// (no recipient step). amountMinor is converted to the major-unit amount
// Flutterwave expects. Returns Flutterwave's transfer id as a string.
func (c *FlutterwaveClient) InitiateTransfer(accountBank, accountNumber string, amountMinor int, currency, reference, narration string) (transferID string, err error) {
	if !c.Configured() {
		return "", fmt.Errorf("flutterwave transfer: %w", ErrGatewayNotConfigured)
	}
	if accountBank == "" || accountNumber == "" || amountMinor <= 0 {
		return "", errors.New("flutterwave transfer: bank code, account number and a positive amount are required")
	}
	if currency == "" {
		currency = "NGN"
	}
	raw, err := json.Marshal(map[string]interface{}{
		"account_bank":   accountBank,
		"account_number": accountNumber,
		"amount":         float64(amountMinor) / 100, // major units
		"currency":       currency,
		"reference":      reference,
		"narration":      narration,
		"debit_currency": currency,
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequest(http.MethodPost, flutterwaveBaseURL+"/transfers", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.secretKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("flutterwave transfer: %w", err)
	}
	defer resp.Body.Close()

	var parsed struct {
		Status  string `json:"status"`
		Message string `json:"message"`
		Data    struct {
			ID     int64  `json:"id"`
			Status string `json:"status"` // NEW, PENDING, SUCCESSFUL, FAILED
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", fmt.Errorf("flutterwave transfer: could not parse response: %w", err)
	}
	if parsed.Status != "success" {
		return "", fmt.Errorf("flutterwave transfer failed: %s", parsed.Message)
	}
	return fmt.Sprintf("%d", parsed.Data.ID), nil
}
