package payment

import (
	"bytes"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateCheckoutInput(t *testing.T) {
	cases := []struct {
		email, currency string
		amount          int
		wantErr         bool
	}{
		{"buyer@example.com", "NGN", 50000, false},
		{"buyer@example.com", "USD", 199, false},
		{"", "NGN", 50000, true},
		{"not-an-email", "NGN", 50000, true},
		{"buyer@localhost", "NGN", 50000, true},
		{"buyer@example.com", "EUR", 50000, true},
		{"buyer@example.com", "NGN", 0, true},
		{"buyer@example.com", "NGN", -100, true},
	}
	for _, tc := range cases {
		err := ValidateCheckoutInput(tc.email, tc.currency, tc.amount)
		if tc.wantErr && !errors.Is(err, ErrInvalidCheckoutInput) {
			t.Errorf("%+v: err=%v, want ErrInvalidCheckoutInput", tc, err)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("%+v: err=%v, want nil", tc, err)
		}
	}
}

func TestKeyModeNeverLeaksValue(t *testing.T) {
	if got := NewPaystackClient("sk_test_abc123").KeyMode(); got != "test" {
		t.Errorf("paystack test mode=%q", got)
	}
	if got := NewPaystackClient("sk_live_abc123").KeyMode(); got != "live" {
		t.Errorf("paystack live mode=%q", got)
	}
	if got := NewPaystackClient("pk_test_abc123").KeyMode(); got != "unknown" {
		t.Errorf("paystack public-key mode=%q, want unknown", got)
	}
	if got := NewPaystackClient("sk_test_replace_me").KeyMode(); got != "unconfigured" {
		t.Errorf("paystack placeholder mode=%q", got)
	}
	if got := NewFlutterwaveClient("FLWSECK_TEST-abc", "").KeyMode(); got != "test" {
		t.Errorf("flutterwave mode=%q", got)
	}
}

func TestInitializeFailureCarriesProviderStatusAndMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"status":false,"message":"Invalid email address passed"}`))
	}))
	defer srv.Close()
	client := NewPaystackClient("sk_test_realkey123")
	client.baseURL = srv.URL
	_, err := client.InitializeTransaction("buyer@example.com", "ref-1", "NGN", 50000, "http://localhost:8080/cb")
	var perr *ProviderError
	if !errors.As(err, &perr) {
		t.Fatalf("err=%T %v, want ProviderError", err, err)
	}
	if perr.HTTPStatus != 400 || !strings.Contains(perr.Message, "Invalid email") {
		t.Fatalf("provider error=%+v", perr)
	}
	if strings.Contains(err.Error(), "sk_test") {
		t.Fatalf("error leaks secret: %v", err)
	}
}

func TestLogInitializeFailureFields(t *testing.T) {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	LogInitializeFailure(GatewayPaystack, "ref-9", "buyer@example.com", "NGN", 50000,
		&ProviderError{Gateway: GatewayPaystack, Operation: "initialize", HTTPStatus: 401, Message: "Invalid key"})
	out := buf.String()
	for _, want := range []string{"gateway=paystack", "reference=ref-9", "amount_minor=50000", "currency=NGN", "email_domain=example.com", "http_status=401", "Invalid key"} {
		if !strings.Contains(out, want) {
			t.Errorf("log %q missing %q", out, want)
		}
	}
	if strings.Contains(out, "buyer@") {
		t.Errorf("log leaks full email: %q", out)
	}
}

func TestCallbackURL(t *testing.T) {
	if got := CallbackURL("http://localhost:8080/", "/api/v1/payments/paystack/callback"); got != "http://localhost:8080/api/v1/payments/paystack/callback" {
		t.Errorf("callback=%q", got)
	}
	if got := CallbackURL("", "/cb"); got != "http://localhost:8080/cb" {
		t.Errorf("empty-base callback=%q", got)
	}
}
