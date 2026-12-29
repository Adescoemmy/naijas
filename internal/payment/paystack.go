package payment

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"time"
)

const paystackBaseURL = "https://api.paystack.co"

type PaystackClient struct {
	secretKey  string
	httpClient *http.Client
	// baseURL is paystackBaseURL in production; tests point it at a stub.
	baseURL string
	// enabled is the PAYSTACK_ENABLED switch; constructors default it on
	// when the key is usable, main.go overrides from config.
	enabled bool
}

func NewPaystackClient(secretKey string) *PaystackClient {
	return &PaystackClient{
		secretKey:  secretKey,
		enabled:    IsUsableSecretKey(secretKey),
		httpClient: &http.Client{Timeout: 15 * time.Second},
		baseURL:    paystackBaseURL,
	}
}

type paystackInitRequest struct {
	Email       string   `json:"email"`
	AmountMinor int      `json:"amount"` // Paystack wants the amount in kobo (minor units) already
	Reference   string   `json:"reference"`
	Currency    string   `json:"currency"`
	CallbackURL string   `json:"callback_url"`
	Channels    []string `json:"channels,omitempty"` // always nil: Paystack popup offers card/bank/USSD itself
}

type paystackInitResponse struct {
	Status  bool   `json:"status"`
	Message string `json:"message"`
	Data    struct {
		AuthorizationURL string `json:"authorization_url"`
		AccessCode       string `json:"access_code"`
		Reference        string `json:"reference"`
	} `json:"data"`
}

// InitializeResult is everything the frontend needs to open checkout:
// AccessCode drives the Paystack popup (PaystackPop.resumeTransaction),
// AuthorizationURL is the hosted-page fallback (bank/USSD redirect flow),
// and Reference is our tx_ref echoed back by Paystack.
type InitializeResult struct {
	AuthorizationURL string `json:"authorization_url"`
	AccessCode       string `json:"access_code"`
	Reference        string `json:"reference"`
}

func (c *PaystackClient) apiBase() string {
	if c.baseURL != "" {
		return c.baseURL
	}
	return paystackBaseURL
}

// Configured reports whether a secret key was supplied at all, so callers
// can say "not configured" instead of sending a doomed request.
func (c *PaystackClient) Configured() bool { return c.Enabled() }

// SetEnabled applies the PAYSTACK_ENABLED config flag.
func (c *PaystackClient) SetEnabled(enabled bool) {
	if c != nil {
		c.enabled = enabled
	}
}

// InitializeTransaction asks Paystack to start a checkout (card). The
// callbackURL is still sent so the hosted page can redirect back after
// bank/USSD payment; the popup flow does not need it, the webhook and
// the verify endpoint remain how fulfilment is confirmed.
func (c *PaystackClient) InitializeTransaction(email, reference, currency string, amountMinor int, callbackURL string) (*InitializeResult, error) {
	return c.InitializeTransactionWithMethod(email, reference, currency, amountMinor, callbackURL, MethodCard)
}

// InitializeTransactionWithMethod kept for call-site compatibility; the
// method no longer restricts channels — Paystack presents every method.
func (c *PaystackClient) InitializeTransactionWithMethod(email, reference, currency string, amountMinor int, callbackURL, method string) (*InitializeResult, error) {
	if !c.Configured() {
		return nil, ErrGatewayNotConfigured
	}
	reqBody := paystackInitRequest{
		Email:       email,
		AmountMinor: amountMinor,
		Reference:   reference,
		Currency:    currency,
		CallbackURL: callbackURL,
		Channels:    PaystackChannels(method),
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequest(http.MethodPost, c.apiBase()+"/transaction/initialize", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.secretKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}

	var parsed paystackInitResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, &ProviderError{Gateway: GatewayPaystack, Operation: "initialize", HTTPStatus: resp.StatusCode, Message: "unparseable response: " + truncate(string(respBody), 200)}
	}
	if !parsed.Status {
		return nil, &ProviderError{Gateway: GatewayPaystack, Operation: "initialize", HTTPStatus: resp.StatusCode, Message: parsed.Message}
	}
	if parsed.Data.AuthorizationURL == "" || parsed.Data.AccessCode == "" {
		return nil, &ProviderError{Gateway: GatewayPaystack, Operation: "initialize", HTTPStatus: resp.StatusCode, Message: "response missing authorization_url/access_code"}
	}
	result := &InitializeResult{
		AuthorizationURL: parsed.Data.AuthorizationURL,
		AccessCode:       parsed.Data.AccessCode,
		Reference:        parsed.Data.Reference,
	}
	if result.Reference == "" {
		result.Reference = reference
	}
	return result, nil
}

// VerifySignature checks the x-paystack-signature header against an HMAC-SHA512
// of the raw request body using the secret key. Call this before trusting
// ANY webhook payload — never process a webhook body you haven't verified.
func (c *PaystackClient) VerifySignature(rawBody []byte, signatureHeader string) bool {
	mac := hmac.New(sha512.New, []byte(c.secretKey))
	mac.Write(rawBody)
	expected := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(expected), []byte(signatureHeader))
}

type paystackVerifyResponse struct {
	Status  bool   `json:"status"`
	Message string `json:"message"`
	Data    struct {
		Status    string `json:"status"` // "success", "failed", "abandoned"
		Reference string `json:"reference"`
		Amount    int    `json:"amount"`
		Fees      int    `json:"fees"`
		Currency  string `json:"currency"`
	} `json:"data"`
}

// VerifyResult is Paystack's own view of a transaction. Status is
// Paystack's vocabulary ("success", "failed", "abandoned", "ongoing",
// "pending", ...), not our ledger status — callers map it.
type VerifyResult struct {
	Status      string `json:"status"`
	Reference   string `json:"reference"`
	AmountMinor int    `json:"amount_minor"`
	FeeMinor    int    `json:"fee_minor"`
	Currency    string `json:"currency"`
}

// VerifyTransaction independently re-queries Paystack for a transaction's
// true status. ALWAYS call this from the webhook handler rather than
// trusting the webhook payload's own "status" field — the signature proves
// the request came from Paystack, not that the charge actually succeeded
// (e.g. a replayed or stale webhook). The popup verify endpoint calls it
// too, so both paths fulfil from the same source of truth.
func (c *PaystackClient) VerifyTransaction(reference string) (*VerifyResult, error) {
	req, err := http.NewRequest(http.MethodGet, c.apiBase()+"/transaction/verify/"+url.PathEscape(reference), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.secretKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var parsed paystackVerifyResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, &ProviderError{Gateway: GatewayPaystack, Operation: "verify", HTTPStatus: resp.StatusCode, Message: "unparseable response"}
	}
	if !parsed.Status {
		return nil, &ProviderError{Gateway: GatewayPaystack, Operation: "verify", HTTPStatus: resp.StatusCode, Message: parsed.Message}
	}
	return &VerifyResult{
		Status:      parsed.Data.Status,
		Reference:   parsed.Data.Reference,
		AmountMinor: parsed.Data.Amount,
		FeeMinor:    parsed.Data.Fees,
		Currency:    parsed.Data.Currency,
	}, nil
}
