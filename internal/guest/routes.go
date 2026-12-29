package guest

import "github.com/go-chi/chi/v5"

// RegisterRoutes mounts guest mode. Neither route uses auth middleware:
// checkout is for people without an account, and the magic token itself
// is the credential for watching.
func RegisterRoutes(r chi.Router, h *Handler) {
	r.Route("/guest", func(r chi.Router) {
		r.Post("/checkout", h.Checkout)
		r.Get("/checkout/{tx_ref}/status", h.CheckoutStatus)
		r.Get("/watch", h.Watch)
	})
}
