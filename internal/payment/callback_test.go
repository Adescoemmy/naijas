package payment

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/go-chi/chi/v5"
)

func TestCallbackTxRef(t *testing.T) {
	cases := map[string]string{
		"reference=abc":      "abc",
		"trxref=abc":         "abc",
		"tx_ref=abc":         "abc",
		"txref=abc":          "abc",
		"reference=&txref=b": "b",
		"status=successful":  "",
	}
	for raw, want := range cases {
		q, _ := url.ParseQuery(raw)
		if got := callbackTxRef(q); got != want {
			t.Errorf("%s: got %q want %q", raw, got, want)
		}
	}
}

func TestCallbackRedirect(t *testing.T) {
	h := &Handler{FrontendBaseURL: "https://app.example.com/"}
	r := chi.NewRouter()
	r.Get("/payments/{gateway}/callback", h.Callback)

	req := httptest.NewRequest(http.MethodGet, "/payments/paystack/callback?reference=tx-1&trxref=tx-1", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("got %d, want 302", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "https://app.example.com/payment-status/tx-1" {
		t.Fatalf("Location = %q", loc)
	}

	req = httptest.NewRequest(http.MethodGet, "/payments/flutterwave/callback?tx_ref=tx-2", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if loc := rec.Header().Get("Location"); loc != "https://app.example.com/payment-status/tx-2" {
		t.Fatalf("Location = %q", loc)
	}

	req = httptest.NewRequest(http.MethodGet, "/payments/stripe/callback?reference=x", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown gateway: got %d, want 404", rec.Code)
	}
}
