package payment

import (
	"errors"
	"fmt"
	"log"
	"net/mail"
	"strings"
)

// ProviderError is a gateway API failure with the HTTP status and the
// gateway's own message, so server logs show the real reason (invalid
// key, currency not enabled, invalid email, ...) instead of a bare 502.
// It never contains the secret key.
type ProviderError struct {
	Gateway    string
	Operation  string
	HTTPStatus int
	Message    string
}

func (e *ProviderError) Error() string {
	if e.HTTPStatus > 0 {
		return fmt.Sprintf("%s %s failed: http_status=%d message=%q", e.Gateway, e.Operation, e.HTTPStatus, e.Message)
	}
	return fmt.Sprintf("%s %s failed: %s", e.Gateway, e.Operation, e.Message)
}

// ErrInvalidCheckoutInput marks caller/input problems that must be a
// clear 400, not a provider 502.
var ErrInvalidCheckoutInput = errors.New("payment: invalid checkout input")

// ValidateCheckoutInput checks the fields every gateway needs before any
// network call: a deliverable-looking email, a supported currency and a
// positive minor-unit amount.
func ValidateCheckoutInput(email, currency string, amountMinor int) error {
	email = strings.TrimSpace(email)
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email {
		return fmt.Errorf("%w: a valid email address is required for payment", ErrInvalidCheckoutInput)
	}
	// Gateways reject addresses whose domain has no dot / is a local
	// test domain (e.g. viewer@test.naijastream.local); catch the
	// no-dot case here with a clear message.
	domain := email[strings.LastIndex(email, "@")+1:]
	if !strings.Contains(domain, ".") {
		return fmt.Errorf("%w: email domain %q is not valid for payment", ErrInvalidCheckoutInput, domain)
	}
	switch currency {
	case "NGN", "USD", "GBP":
	default:
		return fmt.Errorf("%w: currency must be NGN, USD or GBP", ErrInvalidCheckoutInput)
	}
	if amountMinor <= 0 {
		return fmt.Errorf("%w: amount must be greater than zero", ErrInvalidCheckoutInput)
	}
	return nil
}

// LogInitializeFailure records a checkout-start failure server-side:
// gateway, our reference, amount/currency and the provider error.
// Email is reduced to its domain; secrets are never logged.
func LogInitializeFailure(gateway, reference, email, currency string, amountMinor int, err error) {
	domain := ""
	if i := strings.LastIndex(email, "@"); i >= 0 {
		domain = email[i+1:]
	}
	log.Printf("payment initialize FAILED gateway=%s reference=%s amount_minor=%d currency=%s email_domain=%s err=%v",
		gateway, reference, amountMinor, currency, domain, err)
}

// KeyMode reports test/live/unknown/unconfigured for a gateway secret
// key without revealing any of its value, so startup logs prove the
// backend and the frontend public key are in the same mode.
func (c *PaystackClient) KeyMode() string {
	if c == nil || !IsUsableSecretKey(c.secretKey) {
		return "unconfigured"
	}
	switch {
	case strings.HasPrefix(c.secretKey, "sk_test_"):
		return "test"
	case strings.HasPrefix(c.secretKey, "sk_live_"):
		return "live"
	default:
		return "unknown"
	}
}

// KeyMode is the Flutterwave equivalent (FLWSECK_TEST- / FLWSECK_LIVE-).
func (c *FlutterwaveClient) KeyMode() string {
	if c == nil || !IsUsableSecretKey(c.secretKey) {
		return "unconfigured"
	}
	switch {
	case strings.HasPrefix(c.secretKey, "FLWSECK_TEST"):
		return "test"
	case strings.HasPrefix(c.secretKey, "FLWSECK_LIVE"):
		return "live"
	default:
		return "unknown"
	}
}

// CallbackURL joins the public API base with a callback path, tolerating
// a trailing slash or an empty base (local default). Paystack accepts a
// localhost callback_url for the hosted-page return; fulfilment still
// comes from webhook/verify, never from the redirect itself.
func CallbackURL(appBaseURL, path string) string {
	base := strings.TrimRight(strings.TrimSpace(appBaseURL), "/")
	if base == "" {
		base = "http://localhost:8080"
	}
	return base + path
}

func truncate(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) > max {
		return s[:max] + "..."
	}
	return s
}
