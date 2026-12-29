package payment

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"naija-stream-auth/internal/token"
)

// stubPaystack stands in for api.paystack.co: initialize returns the
// popup fields, verify reports a successful charge. It records the
// initialize body so tests can prove callback_url survives and
// no channels restriction is sent.
func stubPaystack(t *testing.T, initBody *map[string]any) *PaystackClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/transaction/initialize":
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, initBody)
			_, _ = w.Write([]byte(`{"status":true,"message":"Authorization URL created","data":{
				"authorization_url":"https://checkout.paystack.com/abc123",
				"access_code":"abc123access",
				"reference":"tx-ref-1"}}`))
		case strings.HasPrefix(r.URL.Path, "/transaction/verify/"):
			_, _ = w.Write([]byte(`{"status":true,"data":{"status":"success",
				"reference":"tx-ref-1","amount":500000,"fees":7500,"currency":"NGN"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := NewPaystackClient("sk_test_realkey123")
	client.baseURL = srv.URL
	return client
}

func TestInitializeTransactionReturnsPopupFields(t *testing.T) {
	var initBody map[string]any
	client := stubPaystack(t, &initBody)

	result, err := client.InitializeTransactionWithMethod(
		"buyer@example.com", "tx-ref-1", "NGN", 500000,
		"https://api.example.com/api/v1/payments/paystack/callback", MethodUSSD)
	if err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if result.AccessCode != "abc123access" ||
		result.AuthorizationURL != "https://checkout.paystack.com/abc123" ||
		result.Reference != "tx-ref-1" {
		t.Fatalf("unexpected result: %+v", result)
	}
	// callback_url is retained for the hosted redirect fallback, and
	// no channels restriction is sent: the Paystack popup presents
	// card, bank transfer and USSD itself.
	if initBody["callback_url"] != "https://api.example.com/api/v1/payments/paystack/callback" {
		t.Errorf("callback_url = %v", initBody["callback_url"])
	}
	if _, present := initBody["channels"]; present {
		t.Errorf("channels = %v, want absent (unrestricted)", initBody["channels"])
	}
	if initBody["reference"] != "tx-ref-1" || initBody["amount"] != float64(500000) {
		t.Errorf("reference/amount = %v/%v", initBody["reference"], initBody["amount"])
	}
}

func TestVerifyTransactionParsesResult(t *testing.T) {
	var initBody map[string]any
	client := stubPaystack(t, &initBody)

	result, err := client.VerifyTransaction("tx-ref-1")
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if result.Status != "success" || result.AmountMinor != 500000 ||
		result.FeeMinor != 7500 || result.Currency != "NGN" || result.Reference != "tx-ref-1" {
		t.Fatalf("unexpected result: %+v", result)
	}
}

// Every checkout response carries the same keys; Paystack fills
// access_code, Flutterwave leaves it "" for the redirect flow.
func TestStartGatewayCheckoutResponseShape(t *testing.T) {
	var initBody map[string]any
	h := &Handler{Paystack: stubPaystack(t, &initBody), AppBaseURL: "https://api.example.com"}

	tx := &Transaction{TxRef: "tx-ref-1", Gateway: GatewayPaystack,
		PaymentMethod: MethodCard, Currency: "NGN", AmountMinor: 500000}
	resp, err := h.startGatewayCheckout("buyer@example.com", tx)
	if err != nil {
		t.Fatalf("startGatewayCheckout: %v", err)
	}
	raw, _ := json.Marshal(resp)
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	for key, want := range map[string]string{
		"checkout_url":      "https://checkout.paystack.com/abc123",
		"authorization_url": "https://checkout.paystack.com/abc123",
		"access_code":       "abc123access",
		"reference":         "tx-ref-1",
		"tx_ref":            "tx-ref-1",
		"gateway":           "paystack",
		"payment_method":    "card",
	} {
		if decoded[key] != want {
			t.Errorf("%s = %v, want %q (body %s)", key, decoded[key], want, raw)
		}
	}
	if _, ok := decoded["expires_at"]; !ok {
		t.Errorf("expires_at key missing (body %s)", raw)
	}
}

func TestVerifyReferenceParsing(t *testing.T) {
	cases := []struct {
		method, target, body, want string
	}{
		{http.MethodGet, "/payments/verify?reference=abc", "", "abc"},
		{http.MethodGet, "/payments/verify?tx_ref=abc", "", "abc"},
		{http.MethodGet, "/payments/verify?trxref=abc", "", "abc"},
		{http.MethodPost, "/payments/verify", `{"reference":"abc"}`, "abc"},
		{http.MethodPost, "/payments/verify", `{"tx_ref":"abc"}`, "abc"},
		{http.MethodPost, "/payments/verify?reference=query", `{"reference":"body"}`, "query"},
		{http.MethodGet, "/payments/verify", "", ""},
		{http.MethodPost, "/payments/verify", `{}`, ""},
	}
	for _, tc := range cases {
		var body io.Reader
		if tc.body != "" {
			body = strings.NewReader(tc.body)
		}
		req := httptest.NewRequest(tc.method, tc.target, body)
		if got := verifyReference(req); got != tc.want {
			t.Errorf("%s %s body=%q: got %q want %q", tc.method, tc.target, tc.body, got, tc.want)
		}
	}
}

// The verify routes must coexist with /payments/{gateway}/callback and
// be reachable without auth (guest checkout); a missing reference is a
// 400, not a 401/404.
func TestVerifyRoutesRegistered(t *testing.T) {
	h := &Handler{Paystack: NewPaystackClient("sk_test_realkey123"),
		Flutterwave: NewFlutterwaveClient("", "")}
	r := chi.NewRouter()
	RegisterRoutes(r, h, token.NewJWTManager("test-secret", time.Hour))

	for _, tc := range []struct{ method, target, body string }{
		{http.MethodGet, "/payments/verify", ""},
		{http.MethodPost, "/payments/verify", `{}`},
	} {
		var body io.Reader
		if tc.body != "" {
			body = strings.NewReader(tc.body)
		}
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.target, body))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s %s: got %d want 400; body %s", tc.method, tc.target, rec.Code, rec.Body.String())
		}
	}

	// Neighbouring routes still resolve.
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/payments/gateways", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("gateways: got %d want 200", rec.Code)
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/payments/paystack/callback?reference=tx-1", nil))
	if rec.Code != http.StatusFound {
		t.Errorf("callback: got %d want 302", rec.Code)
	}
}
