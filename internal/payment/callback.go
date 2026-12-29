package payment

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"naija-stream-auth/internal/httputil"
)

// callbackTxRef extracts our transaction reference from a gateway's
// browser-redirect query. Paystack sends ?reference= (and trxref=);
// Flutterwave sends ?tx_ref=, and some integrations use txref=.
func callbackTxRef(q url.Values) string {
	for _, key := range []string{"reference", "tx_ref", "txref", "trxref"} {
		if v := strings.TrimSpace(q.Get(key)); v != "" {
			return v
		}
	}
	return ""
}

// paymentStatusURL builds the frontend landing URL for a finished
// checkout. An empty tx_ref still lands on the status page (it can show
// a generic state) rather than a broken redirect.
func paymentStatusURL(frontendBaseURL, txRef string) string {
	base := strings.TrimRight(strings.TrimSpace(frontendBaseURL), "/")
	if base == "" {
		base = "http://localhost:3000"
	}
	if txRef == "" {
		return base + "/payment-status"
	}
	return base + "/payment-status/" + url.PathEscape(txRef)
}

// Callback handles GET /payments/{gateway}/callback: the browser redirect
// back from hosted checkout. It only redirects to the frontend status
// page — fulfilment stays with the signed webhooks, never this GET.
func (h *Handler) Callback(w http.ResponseWriter, r *http.Request) {
	gateway := chi.URLParam(r, "gateway")
	if gateway != GatewayPaystack && gateway != GatewayFlutterwave {
		httputil.Error(w, http.StatusNotFound, "unknown gateway")
		return
	}
	target := paymentStatusURL(h.FrontendBaseURL, callbackTxRef(r.URL.Query()))
	http.Redirect(w, r, target, http.StatusFound)
}
