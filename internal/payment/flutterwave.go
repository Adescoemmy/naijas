package payment

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

const flutterwaveBaseURL = "https://api.flutterwave.com/v3"

type FlutterwaveClient struct {
	secretKey  string
	secretHash string
	httpClient *http.Client
	// baseURL is flutterwaveBaseURL in production; tests point it at a stub.
	baseURL string
	// enabled is the FLUTTERWAVE_ENABLED switch; constructors default it
	// on when the key is usable, main.go overrides from config.
	enabled bool
}

func NewFlutterwaveClient(secretKey, secretHash string) *FlutterwaveClient {
	return &FlutterwaveClient{
		secretKey:  secretKey,
		secretHash: secretHash,
		enabled:    IsUsableSecretKey(secretKey),
		httpClient: &http.Client{Timeout: 15 * time.Second},
		baseURL:    flutterwaveBaseURL,
	}
}

type flwCustomer struct {
	Email string `json:"email"`
}

type flwInitRequest struct {
	TxRef          string      `json:"tx_ref"`
	Amount         string      `json:"amount"` // Flutterwave wants a major-unit decimal string, e.g. "5000.00"
	Currency       string      `json:"currency"`
	RedirectURL    string      `json:"redirect_url"`
	PaymentOptions string      `json:"payment_options,omitempty"` // always empty: gateway offers every method itself
	Customer       flwCustomer `json:"customer"`
}

type flwInitResponse struct {
	Status  string `json:"status"`
	Message string `json:"message"`
	Data    struct {
		Link string `json:"link"`
	} `json:"data"`
}

// InitializePayment asks Flutterwave for a hosted checkout link.
// amountMinor is converted to a major-unit decimal string as Flutterwave expects.
func (c *FlutterwaveClient) apiBase() string {
	if c.baseURL != "" {
		return c.baseURL
	}
	return flutterwaveBaseURL
}

// Configured reports whether a secret key was supplied at all.
func (c *FlutterwaveClient) Configured() bool { return c.Enabled() }

// SetEnabled applies the FLUTTERWAVE_ENABLED config flag.
func (c *FlutterwaveClient) SetEnabled(enabled bool) {
	if c != nil {
		c.enabled = enabled
	}
}

func (c *FlutterwaveClient) InitializePayment(email, txRef, currency string, amountMinor int, redirectURL string) (checkoutURL string, err error) {
	return c.InitializePaymentWithMethod(email, txRef, currency, amountMinor, redirectURL, MethodCard)
}

// InitializePaymentWithMethod kept for call-site compatibility; the
// method no longer restricts payment options.
func (c *FlutterwaveClient) InitializePaymentWithMethod(email, txRef, currency string, amountMinor int, redirectURL, method string) (checkoutURL string, err error) {
	if !c.Configured() {
		return "", ErrGatewayNotConfigured
	}
	majorAmount := minorToMajorString(amountMinor)

	reqBody := flwInitRequest{
		TxRef:          txRef,
		Amount:         majorAmount,
		Currency:       currency,
		RedirectURL:    redirectURL,
		PaymentOptions: FlutterwavePaymentOptions(method),
		Customer:       flwCustomer{Email: email},
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequest(http.MethodPost, c.apiBase()+"/payments", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.secretKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	var parsed flwInitResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", &ProviderError{Gateway: GatewayFlutterwave, Operation: "initialize", HTTPStatus: resp.StatusCode, Message: "unparseable response"}
	}
	if parsed.Status != "success" {
		return "", &ProviderError{Gateway: GatewayFlutterwave, Operation: "initialize", HTTPStatus: resp.StatusCode, Message: parsed.Message}
	}
	return parsed.Data.Link, nil
}

// VerifyWebhookHash checks the "verif-hash" header against the secret hash
// configured in the Flutterwave dashboard. Unlike Paystack, this is a plain
// string compare (constant-time to avoid timing attacks), not an HMAC of the body.
func (c *FlutterwaveClient) VerifyWebhookHash(headerValue string) bool {
	return subtle.ConstantTimeCompare([]byte(headerValue), []byte(c.secretHash)) == 1
}

type flwVerifyResponse struct {
	Status string `json:"status"`
	Data   struct {
		Status   string  `json:"status"` // "successful", "failed"
		TxRef    string  `json:"tx_ref"`
		Amount   float64 `json:"amount"`
		AppFee   float64 `json:"app_fee"`
		Currency string  `json:"currency"`
	} `json:"data"`
}

// VerifyTransaction independently re-queries Flutterwave by their internal
// transaction ID (passed in the webhook payload as "id") to confirm the
// charge actually succeeded, the same way VerifyTransaction works for Paystack.
func (c *FlutterwaveClient) VerifyTransaction(flwTransactionID string) (status, txRef, currency string, amountMinor, feeMinor int, err error) {
	req, err := http.NewRequest(http.MethodGet, c.apiBase()+"/transactions/"+flwTransactionID+"/verify", nil)
	if err != nil {
		return "", "", "", 0, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.secretKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", "", "", 0, 0, err
	}
	defer resp.Body.Close()

	var parsed flwVerifyResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return "", "", "", 0, 0, err
	}
	if parsed.Status != "success" {
		return "", "", "", 0, 0, fmt.Errorf("flutterwave: verify call failed for id %s", flwTransactionID)
	}
	return parsed.Data.Status, parsed.Data.TxRef, parsed.Data.Currency, majorToMinor(parsed.Data.Amount), majorToMinor(parsed.Data.AppFee), nil
}

// minorToMajorString converts e.g. 500000 kobo -> "5000.00" naira.
func minorToMajorString(amountMinor int) string {
	whole := amountMinor / 100
	frac := amountMinor % 100
	return strconv.Itoa(whole) + "." + fmt.Sprintf("%02d", frac)
}

// majorToMinor converts e.g. 5000.00 naira -> 500000 kobo.
// Rounds to the nearest minor unit to avoid float drift.
func majorToMinor(amount float64) int {
	return int(amount*100 + 0.5)
}
