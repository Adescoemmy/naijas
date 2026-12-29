package payment

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// ErrGatewayNotConfigured is returned before any network call when the
// gateway secret key is empty, so the caller can say so plainly instead
// of surfacing a confusing 401 from the gateway.
var ErrGatewayNotConfigured = errors.New("payment: gateway secret key is not configured")

// Refund asks Paystack to return money for a charge. amountMinor <= 0
// means a full refund (Paystack refunds the whole charge when amount is
// omitted); a positive value is a partial refund in minor units.
func (c *PaystackClient) Refund(reference string, amountMinor int) error {
	if !c.Configured() {
		return fmt.Errorf("paystack refund: %w", ErrGatewayNotConfigured)
	}
	if strings.TrimSpace(reference) == "" {
		return errors.New("paystack refund: reference is required")
	}
	body := map[string]interface{}{"transaction": reference}
	if amountMinor > 0 {
		body["amount"] = amountMinor
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, paystackBaseURL+"/refund", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.secretKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("paystack refund: %w", err)
	}
	defer resp.Body.Close()

	var parsed struct {
		Status  bool   `json:"status"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return fmt.Errorf("paystack refund: could not parse response: %w", err)
	}
	if !parsed.Status {
		return fmt.Errorf("paystack refund failed: %s", parsed.Message)
	}
	return nil
}

// Refund asks Flutterwave to return money for a charge. Flutterwave's
// refund endpoint wants their numeric transaction id, but our ledger only
// stores our own tx_ref — so a non-numeric argument is treated as a tx_ref
// and resolved to their id first via verify_by_reference.
// amountMinor <= 0 means a full refund.
func (c *FlutterwaveClient) Refund(txIDOrReference string, amountMinor int) error {
	if !c.Configured() {
		return fmt.Errorf("flutterwave refund: %w", ErrGatewayNotConfigured)
	}
	if strings.TrimSpace(txIDOrReference) == "" {
		return errors.New("flutterwave refund: transaction id or reference is required")
	}
	flwID := txIDOrReference
	if _, err := strconv.ParseInt(txIDOrReference, 10, 64); err != nil {
		resolved, err := c.lookupTransactionID(txIDOrReference)
		if err != nil {
			return err
		}
		flwID = resolved
	}

	body := map[string]interface{}{}
	if amountMinor > 0 {
		// Flutterwave amounts are major units, unlike our minor-unit ledger.
		body["amount"] = float64(amountMinor) / 100
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, flutterwaveBaseURL+"/transactions/"+flwID+"/refund", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.secretKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("flutterwave refund: %w", err)
	}
	defer resp.Body.Close()

	var parsed struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return fmt.Errorf("flutterwave refund: could not parse response: %w", err)
	}
	if parsed.Status != "success" {
		return fmt.Errorf("flutterwave refund failed: %s", parsed.Message)
	}
	return nil
}

// lookupTransactionID resolves our tx_ref to Flutterwave's numeric id.
func (c *FlutterwaveClient) lookupTransactionID(txRef string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, flutterwaveBaseURL+"/transactions/verify_by_reference/"+txRef, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.secretKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("flutterwave refund lookup: %w", err)
	}
	defer resp.Body.Close()

	var parsed struct {
		Status  string `json:"status"`
		Message string `json:"message"`
		Data    struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", fmt.Errorf("flutterwave refund lookup: could not parse response: %w", err)
	}
	if parsed.Status != "success" || parsed.Data.ID == 0 {
		return "", fmt.Errorf("flutterwave refund lookup failed for reference %s: %s", txRef, parsed.Message)
	}
	return strconv.FormatInt(parsed.Data.ID, 10), nil
}
