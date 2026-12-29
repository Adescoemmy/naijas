package payment

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func disabledFlutterwaveHandler() *Handler {
	paystack := NewPaystackClient("sk_test_realkey123")
	flutterwave := NewFlutterwaveClient("", "")
	flutterwave.SetEnabled(false)
	return &Handler{Paystack: paystack, Flutterwave: flutterwave}
}

func TestGatewayEnabledFlags(t *testing.T) {
	h := disabledFlutterwaveHandler()
	if !h.GatewayEnabled(GatewayPaystack) {
		t.Error("paystack should be enabled")
	}
	if h.GatewayEnabled(GatewayFlutterwave) {
		t.Error("flutterwave should be disabled")
	}
	// Placeholder keys never count as configured.
	if NewPaystackClient("sk_test_replace_me").Enabled() {
		t.Error("placeholder paystack key must not enable the gateway")
	}
	if NewFlutterwaveClient("FLWSECK_TEST-replace_me", "hash").Enabled() {
		t.Error("placeholder flutterwave key must not enable the gateway")
	}
	// Explicit disable wins over a real key.
	c := NewFlutterwaveClient("FLWSECK_TEST-realkey123", "hash")
	c.SetEnabled(false)
	if c.Enabled() || c.Configured() {
		t.Error("explicitly disabled flutterwave must report disabled/unconfigured")
	}
}

func TestCheckoutRejectsDisabledGateway(t *testing.T) {
	h := disabledFlutterwaveHandler()
	cases := []struct {
		handler http.HandlerFunc
		body    string
	}{
		{h.Checkout, `{"gateway":"flutterwave","currency":"NGN","tier_id":"x"}`},
		{h.CheckoutCoinBundle, `{"gateway":"flutterwave","currency":"NGN","bundle_code":"coins_500"}`},
	}
	for _, tc := range cases {
		handler := tc.handler
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "GATEWAY_DISABLED") {
			t.Errorf("body should carry GATEWAY_DISABLED, got %s", rec.Body.String())
		}
	}
}

func TestWebhookRejectsDisabledGateway(t *testing.T) {
	h := disabledFlutterwaveHandler()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	h.FlutterwaveWebhook(rec, req)
	if rec.Code != http.StatusNotImplemented {
		t.Errorf("status = %d, want 501; body %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "GATEWAY_DISABLED") {
		t.Errorf("body should carry GATEWAY_DISABLED, got %s", rec.Body.String())
	}
}

func TestGatewaysEndpoint(t *testing.T) {
	h := disabledFlutterwaveHandler()
	rec := httptest.NewRecorder()
	h.Gateways(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	body := rec.Body.String()
	if !strings.Contains(body, `"paystack_enabled":true`) ||
		!strings.Contains(body, `"flutterwave_enabled":false`) {
		t.Errorf("unexpected gateways body: %s", body)
	}
}
