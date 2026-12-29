package subscription

import (
	"errors"
	"net/http"

	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
)

type Handler struct {
	Subscriptions *Repository
}

func (h *Handler) ListPlans(w http.ResponseWriter, r *http.Request) {
	plans, err := h.Subscriptions.ListActivePlans(r.Context())
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if plans == nil {
		plans = []Plan{}
	}
	httputil.JSON(w, http.StatusOK, plans)
}

// Cancel sets cancel_at_period_end for the caller's active subscription.
// Purchasing a subscription happens via POST /checkout/sessions (purpose =
// "subscription") — see the payment package — not a separate endpoint here.
func (h *Handler) Cancel(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if err := h.Subscriptions.Cancel(r.Context(), userID); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.Message(w, http.StatusOK, "subscription will not renew at the end of the current period")
}

type currentSubscriptionResponse struct {
	Subscription *Subscription `json:"subscription"`
	Plan         *Plan         `json:"plan"`
}

// Current backs GET /me/subscription: {subscription, plan}, both null
// when the caller has never subscribed.
func (h *Handler) Current(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	sub, err := h.Subscriptions.CurrentForUser(r.Context(), userID)
	if errors.Is(err, ErrNotFound) {
		httputil.JSON(w, http.StatusOK, currentSubscriptionResponse{})
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	resp := currentSubscriptionResponse{Subscription: sub}
	if plan, err := h.Subscriptions.FindActivePlanByCode(r.Context(), sub.PlanCode); err == nil {
		if plan.Features == nil {
			plan.Features = []string{}
		}
		resp.Plan = plan
	}
	httputil.JSON(w, http.StatusOK, resp)
}

// Billing backs GET /me/subscription/billing: bare array of the caller's
// subscription charges from the transactions ledger.
func (h *Handler) Billing(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	entries, err := h.Subscriptions.BillingHistory(r.Context(), userID, 50)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if entries == nil {
		entries = []BillingEntry{}
	}
	httputil.JSON(w, http.StatusOK, entries)
}
