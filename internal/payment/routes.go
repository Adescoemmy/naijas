package payment

import (
	"github.com/go-chi/chi/v5"

	appmw "naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/token"
)

// RegisterRoutes mounts routes matching the spec's "Checkout & Billing" and
// "Wallet & Live Rooms" groups exactly:
//
//	POST /checkout/sessions          — event pass (+ subscription) checkout
//	GET  /checkout/sessions/:tx_ref   — poll a session's status (ledger only)
//	GET|POST /payments/verify?reference= — re-query Paystack, fulfil idempotently
//	GET  /payments/gateways           — which gateways are enabled
//	POST /webhooks/paystack           — top-level, not under /payments
//	POST /webhooks/flutterwave        — top-level, not under /payments
//	GET  /stream-wallet/bundles        — list coin bundles
//	POST /stream-wallet/recharge        — coin bundle checkout
//
// Subscriptions (GET /subscriptions/plans, POST /subscriptions/cancel) are
// in the spec but not built yet — flagged here rather than silently skipped.
func RegisterRoutes(r chi.Router, h *Handler, jwtManager *token.JWTManager) {
	r.Route("/checkout/sessions", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Use(appmw.RequireAuth(jwtManager))
			r.Post("/", h.Checkout)
		})
		r.With(appmw.RequireAuth(jwtManager)).Get("/{tx_ref}", h.GetSessionStatus)
	})

	r.Get("/payments/gateways", h.Gateways)
	// OptionalAuth, not RequireAuth: guest checkouts have no account and
	// verify by reference alone; VerifyPayment itself enforces ownership
	// when the transaction belongs to a signed-in buyer.
	r.With(appmw.OptionalAuth(jwtManager)).Get("/payments/verify", h.VerifyPayment)
	r.With(appmw.OptionalAuth(jwtManager)).Post("/payments/verify", h.VerifyPayment)
	r.Get("/payments/{gateway}/callback", h.Callback)
	r.Post("/webhooks/paystack", h.PaystackWebhook)
	r.Post("/webhooks/flutterwave", h.FlutterwaveWebhook)

	r.Route("/stream-wallet", func(r chi.Router) {
		r.Get("/bundles", h.ListCoinBundles)
		r.With(appmw.RequireAuth(jwtManager)).Post("/recharge", h.CheckoutCoinBundle)
	})
}
