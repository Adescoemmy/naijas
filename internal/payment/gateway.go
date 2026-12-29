package payment

import (
	"errors"
	"net/http"
	"strings"

	"naija-stream-auth/internal/httputil"
)

// ErrGatewayDisabled is returned when a gateway is switched off via
// PAYSTACK_ENABLED / FLUTTERWAVE_ENABLED (or has no usable secret key).
var ErrGatewayDisabled = errors.New("payment: gateway is disabled")

// IsUsableSecretKey reports whether a gateway secret key is real enough to
// use: non-empty and not one of the placeholder values shipped in
// .env.example. A placeholder key must never count as "configured".
func IsUsableSecretKey(key string) bool {
	key = strings.TrimSpace(key)
	if key == "" {
		return false
	}
	lower := strings.ToLower(key)
	for _, marker := range []string{"replace_me", "replace-me", "replace_with", "placeholder", "your_", "your-", "xxxx", "example"} {
		if strings.Contains(lower, marker) {
			return false
		}
	}
	return true
}

// Enabled reports whether this client may take payments. The Enabled flag
// is set from PAYSTACK_ENABLED in config (see cmd/server/main.go); a usable
// key is also required, so PAYSTACK_ENABLED=true with a placeholder key
// still stays safely off.
func (c *PaystackClient) Enabled() bool {
	return c != nil && c.enabled && IsUsableSecretKey(c.secretKey)
}

// Enabled is the Flutterwave equivalent of PaystackClient.Enabled.
func (c *FlutterwaveClient) Enabled() bool {
	return c != nil && c.enabled && IsUsableSecretKey(c.secretKey)
}

// GatewayEnabled answers for a gateway name ("paystack" / "flutterwave").
func (h *Handler) GatewayEnabled(gateway string) bool {
	switch gateway {
	case GatewayPaystack:
		return h.Paystack.Enabled()
	case GatewayFlutterwave:
		return h.Flutterwave.Enabled()
	default:
		return false
	}
}

// requireGateway writes a clear GATEWAY_DISABLED error and returns false
// when the selected gateway is switched off, so checkout never creates a
// transaction it cannot fulfil. Status 400: the client picked a gateway
// this deployment does not offer.
func (h *Handler) requireGateway(w http.ResponseWriter, gateway string) bool {
	if h.GatewayEnabled(gateway) {
		return true
	}
	httputil.ErrorCode(w, http.StatusBadRequest, "GATEWAY_DISABLED",
		gateway+" payments are disabled on this deployment — please choose another payment provider")
	return false
}

// requireWebhookGateway is the webhook equivalent: a disabled gateway has
// no live webhook endpoint, so answer 501 GATEWAY_DISABLED before any
// signature check or fulfilment.
func (h *Handler) requireWebhookGateway(w http.ResponseWriter, gateway string) bool {
	if h.GatewayEnabled(gateway) {
		return true
	}
	httputil.ErrorCode(w, http.StatusNotImplemented, "GATEWAY_DISABLED",
		gateway+" payments are disabled on this deployment")
	return false
}

// Gateways reports which payment gateways this deployment offers, so the
// frontend can hide disabled options (e.g. Flutterwave in a Paystack-only
// setup) instead of letting users pick one and hit GATEWAY_DISABLED.
// Public: it reveals no keys, only on/off.
func (h *Handler) Gateways(w http.ResponseWriter, r *http.Request) {
	httputil.JSON(w, http.StatusOK, map[string]bool{
		"paystack_enabled":    h.Paystack.Enabled(),
		"flutterwave_enabled": h.Flutterwave.Enabled(),
	})
}
