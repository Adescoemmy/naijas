package payment

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/event"
	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/security"
	"naija-stream-auth/internal/subscription"
	"naija-stream-auth/internal/user"
	"naija-stream-auth/internal/wallet"
	"naija-stream-auth/internal/ws"
)

// GuestFulfiller is implemented by the guest package: when a guest
// (no-account) event-pass purchase succeeds, it creates and emails the
// magic watch link. Declared here as an interface so payment does not
// import guest (guest already imports payment's gateway clients).
type GuestFulfiller interface {
	FulfillGuestPurchase(ctx context.Context, tx *Transaction) error
}

// Handler bundles everything checkout + webhook processing needs.
type Handler struct {
	Transactions  *Repository
	Events        *event.Repository
	CoinBundles   *CoinBundleRepository
	Subscriptions *subscription.Repository
	Users         *user.Repository
	Wallets       *wallet.Repository
	Paystack      *PaystackClient
	Flutterwave   *FlutterwaveClient
	AppBaseURL    string

	// Guest fulfils guest checkouts on webhook success; nil disables
	// magic-link issuing (guest transactions still succeed in the ledger).
	Guest GuestFulfiller
	Hub   *ws.Hub // optional realtime pushes; nil-safe
	// FrontendBaseURL is where the gateway browser callback redirects
	// (FRONTEND_BASE_URL); empty defaults to http://localhost:3000.
	FrontendBaseURL string

	// How long an unpaid transaction stays valid before it's considered abandoned.
	CheckoutTTL time.Duration
}

// ---------- Checkout ----------

type checkoutRequest struct {
	Purpose       string `json:"purpose"`        // "event_pass" (default), "subscription" or "coin_bundle"
	TierID        string `json:"tier_id"`        // required when purpose == "event_pass"
	EventID       string `json:"event_id"`       // optional; when sent the tier must belong to it
	PlanCode      string `json:"plan_code"`      // required when purpose == "subscription"
	BundleCode    string `json:"bundle_code"`    // required when purpose == "coin_bundle"
	TargetID      string `json:"target_id"`      // alias: tier_id / plan_code / bundle_code by purpose
	Gateway       string `json:"gateway"`        // "paystack" or "flutterwave"
	Currency      string `json:"currency"`       // NGN, USD or GBP
	PaymentMethod string `json:"payment_method"` // card (default), bank_transfer, ussd, mobile_wallet
	// AmountMinor is optional: when the client sends the amount it
	// expects to pay, it must equal the server-side price for the
	// chosen tier/plan/bundle in the chosen currency, or checkout
	// is rejected (AMOUNT_MISMATCH) instead of charging a
	// different amount than the screen showed.
	AmountMinor *int `json:"amount_minor"`
	Amount      *int `json:"amount"` // alias of amount_minor
	// BillingEmail is where the payer wants receipts (subscription
	// checkout's Billing email field); validated, persisted on the
	// transaction and used as the gateway email when present.
	BillingEmail string `json:"billing_email"`
}

// validBillingEmail is a deliberately small shape check (one @, a dot
// in the domain, no spaces) — deliverability is the gateway's job.
func validBillingEmail(email string) bool {
	if len(email) > 254 || strings.ContainsAny(email, " \t\r\n") {
		return false
	}
	at := strings.LastIndex(email, "@")
	return at > 0 && strings.Contains(email[at+1:], ".") && !strings.HasSuffix(email, ".")
}

// normalizeCurrency upper-cases and validates a checkout currency.
// Anything outside NGN/USD/GBP is rejected, never priced as NGN.
func normalizeCurrency(raw string) (string, bool) {
	currency := strings.ToUpper(strings.TrimSpace(raw))
	switch currency {
	case "NGN", "USD", "GBP":
		return currency, true
	}
	return currency, false
}

// clientAmountOK checks an optional client-sent amount against the
// server price. Returns false (and writes nothing) on mismatch.
func clientAmountOK(sent *int, alias *int, expected int) bool {
	for _, v := range []*int{sent, alias} {
		if v != nil && *v != expected {
			return false
		}
	}
	return true
}

func writeAmountMismatch(w http.ResponseWriter, currency string, expected int) {
	httputil.JSON(w, http.StatusBadRequest, map[string]interface{}{
		"error":        "amount does not match the price in the selected currency",
		"code":         "AMOUNT_MISMATCH",
		"currency":     currency,
		"amount_minor": expected,
	})
}

func writeCurrencyUnsupported(w http.ResponseWriter) {
	httputil.ErrorCode(w, http.StatusBadRequest, "CURRENCY_NOT_SUPPORTED",
		"currency must be NGN, USD or GBP")
}

// checkoutResponse is the one shape every checkout returns (event pass,
// subscription, coin recharge; guest checkout mirrors it). For Paystack,
// AccessCode opens the popup (PaystackPop.resumeTransaction(access_code))
// and AuthorizationURL/CheckoutURL is the hosted-page fallback.
// Flutterwave has no popup access code, so AccessCode is "" there and
// the frontend redirects to CheckoutURL. Reference and TxRef are the
// same value: Reference is Paystack's name for it, TxRef the older name
// existing clients already read.
type checkoutResponse struct {
	CheckoutURL      string     `json:"checkout_url"`
	AuthorizationURL string     `json:"authorization_url"`
	AccessCode       string     `json:"access_code"`
	Reference        string     `json:"reference"`
	TxRef            string     `json:"tx_ref"`
	Gateway          string     `json:"gateway"`
	PaymentMethod    string     `json:"payment_method"`
	ExpiresAt        *time.Time `json:"expires_at"`
	// What is actually being charged, echoed so the screen can
	// verify tier/currency/amount before opening the popup.
	Purpose      string     `json:"purpose"`
	Currency     string     `json:"currency"`
	AmountMinor  int        `json:"amount_minor"`
	TargetID     string     `json:"target_id"`
	TierID       string     `json:"tier_id,omitempty"`
	EventID      *uuid.UUID `json:"event_id,omitempty"`
	PlanCode     string     `json:"plan_code,omitempty"`
	BundleCode   string     `json:"bundle_code,omitempty"`
	BillingEmail string     `json:"billing_email,omitempty"`
}

// startGatewayCheckout asks the transaction's gateway to begin payment
// and shapes the response. callback_url is always sent: the popup does
// not need it, but the hosted page (bank transfer / USSD redirect flow)
// returns through it. Fulfilment never happens here or on that redirect —
// the signed webhook is the source of truth, with POST/GET
// /payments/verify as the popup's confirm-and-fulfil path.
func (h *Handler) startGatewayCheckout(email string, tx *Transaction) (checkoutResponse, error) {
	resp := checkoutResponse{
		Reference:     tx.TxRef,
		TxRef:         tx.TxRef,
		Gateway:       tx.Gateway,
		PaymentMethod: tx.PaymentMethod,
		ExpiresAt:     tx.ExpiresAt,
		Purpose:       tx.Purpose,
		Currency:      tx.Currency,
		AmountMinor:   tx.AmountMinor,
		TargetID:      tx.TargetID,
	}
	switch tx.Purpose {
	case PurposeEventPass:
		resp.TierID = tx.TargetID
	case PurposeSubscription:
		resp.PlanCode = tx.TargetID
	case PurposeCoinBundle:
		resp.BundleCode = tx.TargetID
	}
	switch tx.Gateway {
	case GatewayPaystack:
		result, err := h.Paystack.InitializeTransactionWithMethod(email, tx.TxRef, tx.Currency, tx.AmountMinor, CallbackURL(h.AppBaseURL, "/api/v1/payments/paystack/callback"), tx.PaymentMethod)
		if err != nil {
			LogInitializeFailure(tx.Gateway, tx.TxRef, email, tx.Currency, tx.AmountMinor, err)
			return checkoutResponse{}, err
		}
		resp.CheckoutURL = result.AuthorizationURL
		resp.AuthorizationURL = result.AuthorizationURL
		resp.AccessCode = result.AccessCode
		if result.Reference != "" {
			resp.Reference = result.Reference
		}
	case GatewayFlutterwave:
		checkoutURL, err := h.Flutterwave.InitializePaymentWithMethod(email, tx.TxRef, tx.Currency, tx.AmountMinor, CallbackURL(h.AppBaseURL, "/api/v1/payments/flutterwave/callback"), tx.PaymentMethod)
		if err != nil {
			LogInitializeFailure(tx.Gateway, tx.TxRef, email, tx.Currency, tx.AmountMinor, err)
			return checkoutResponse{}, err
		}
		resp.CheckoutURL = checkoutURL
		resp.AuthorizationURL = checkoutURL
	}
	return resp, nil
}

// Checkout creates a pending transaction for an event ticket tier and
// returns a hosted checkout URL from the chosen gateway. Requires auth.
func (h *Handler) Checkout(w http.ResponseWriter, r *http.Request) {
	var req checkoutRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.Gateway = strings.ToLower(strings.TrimSpace(req.Gateway))
	if req.Gateway == "" {
		req.Gateway = GatewayPaystack
	}
	if req.Gateway != GatewayPaystack && req.Gateway != GatewayFlutterwave {
		httputil.Error(w, http.StatusBadRequest, "gateway must be 'paystack' or 'flutterwave'")
		return
	}
	if !h.requireGateway(w, req.Gateway) {
		return
	}
	currency, ok := normalizeCurrency(req.Currency)
	if !ok {
		writeCurrencyUnsupported(w)
		return
	}
	req.Currency = currency
	method, err := NormalizePaymentMethod(req.PaymentMethod)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, err.Error())
		return
	}
	req.PaymentMethod = method
	req.BillingEmail = strings.TrimSpace(req.BillingEmail)
	if req.BillingEmail != "" && !validBillingEmail(req.BillingEmail) {
		httputil.Error(w, http.StatusBadRequest, "billing_email must be a valid email address")
		return
	}
	if req.Purpose == "" {
		req.Purpose = PurposeEventPass
	}
	switch req.Purpose {
	case PurposeEventPass, PurposeSubscription, PurposeCoinBundle:
	default:
		httputil.Error(w, http.StatusBadRequest,
			"purpose must be event_pass, subscription or coin_bundle")
		return
	}
	// target_id is the generic alias for the purpose-specific id.
	if req.TierID == "" && req.Purpose == PurposeEventPass {
		req.TierID = req.TargetID
	}
	if req.PlanCode == "" && req.Purpose == PurposeSubscription {
		req.PlanCode = req.TargetID
	}
	if req.BundleCode == "" && req.Purpose == PurposeCoinBundle {
		req.BundleCode = req.TargetID
	}

	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	ctx := r.Context()

	if req.Purpose == PurposeSubscription {
		h.checkoutSubscription(w, r, userID, req)
		return
	}
	if req.Purpose == PurposeCoinBundle {
		h.checkoutCoinBundle(w, r, userID, checkoutCoinBundleRequest{
			BundleCode: req.BundleCode, Gateway: req.Gateway,
			Currency: req.Currency, PaymentMethod: req.PaymentMethod,
			AmountMinor: req.AmountMinor, Amount: req.Amount,
		})
		return
	}

	tierID, err := uuid.Parse(req.TierID)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid tier_id")
		return
	}

	tier, err := h.Events.FindTierByID(ctx, tierID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "ticket tier not found")
		return
	}
	// The tier_id is respected exactly: when the client also names
	// the event, the tier must belong to that event (no silently
	// substituting another tier/event).
	if req.EventID != "" {
		eventID, err := uuid.Parse(req.EventID)
		if err != nil {
			// Slug spelling is accepted for the event reference.
			ev, slugErr := h.Events.FindByIDOrSlug(ctx, req.EventID)
			if slugErr != nil {
				httputil.Error(w, http.StatusBadRequest, "invalid event_id")
				return
			}
			eventID = ev.ID
		}
		if tier.EventID != eventID {
			httputil.ErrorCode(w, http.StatusBadRequest, "TIER_EVENT_MISMATCH",
				"ticket tier does not belong to this event")
			return
		}
	}

	alreadyHasPass, err := h.Events.HasPass(ctx, userID, tier.EventID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if alreadyHasPass {
		httputil.Error(w, http.StatusConflict, "you already have a pass for this event")
		return
	}

	u, err := h.Users.FindByID(ctx, userID)
	if err != nil {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	// IMPORTANT: price comes from the server-side tier record, never from the client.
	amountMinor := tier.PriceFor(req.Currency)
	if amountMinor <= 0 {
		httputil.ErrorCode(w, http.StatusBadRequest, "CURRENCY_NOT_SUPPORTED",
			"this tier is not available in the selected currency")
		return
	}
	if !clientAmountOK(req.AmountMinor, req.Amount, amountMinor) {
		writeAmountMismatch(w, req.Currency, amountMinor)
		return
	}
	if err := ValidateCheckoutInput(u.Email, req.Currency, amountMinor); err != nil {
		httputil.Error(w, http.StatusBadRequest, err.Error())
		return
	}

	txRef, err := security.RandomToken(16)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	// target_id stores the tier ID — the webhook re-fetches the tier to find
	// the event and grant the right pass once payment is confirmed.
	tx, err := h.Transactions.Create(ctx, txRef, userID, req.Gateway, req.PaymentMethod, PurposeEventPass, tier.ID.String(), req.Currency, amountMinor, CheckoutExpiry(req.PaymentMethod, time.Now(), h.CheckoutTTL))
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	resp, err := h.startGatewayCheckout(u.Email, tx)
	if err != nil {
		httputil.Error(w, http.StatusBadGateway, "could not start payment with the selected provider, please try again")
		return
	}
	resp.EventID = &tier.EventID

	httputil.JSON(w, http.StatusOK, resp)
}

// checkoutSubscription handles the purpose == "subscription" branch of
// POST /checkout/sessions — same pattern as the event-pass branch, just a
// different product. target_id on the transaction stores the plan_code.
func (h *Handler) checkoutSubscription(w http.ResponseWriter, r *http.Request, userID uuid.UUID, req checkoutRequest) {
	ctx := r.Context()

	plan, err := h.Subscriptions.FindActivePlanByCode(ctx, req.PlanCode)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "subscription plan not found")
		return
	}

	u, err := h.Users.FindByID(ctx, userID)
	if err != nil {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	amountMinor := plan.PriceFor(req.Currency)
	if amountMinor <= 0 {
		httputil.ErrorCode(w, http.StatusBadRequest, "CURRENCY_NOT_SUPPORTED",
			"this plan is not available in the selected currency")
		return
	}
	if !clientAmountOK(req.AmountMinor, req.Amount, amountMinor) {
		writeAmountMismatch(w, req.Currency, amountMinor)
		return
	}
	billingEmail := req.BillingEmail
	if billingEmail == "" {
		billingEmail = u.Email
	}
	if err := ValidateCheckoutInput(billingEmail, req.Currency, amountMinor); err != nil {
		httputil.Error(w, http.StatusBadRequest, err.Error())
		return
	}

	txRef, err := security.RandomToken(16)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	tx, err := h.Transactions.Create(ctx, txRef, userID, req.Gateway, req.PaymentMethod, PurposeSubscription, plan.Code, req.Currency, amountMinor, CheckoutExpiry(req.PaymentMethod, time.Now(), h.CheckoutTTL))
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if err := h.Transactions.SetBillingEmail(ctx, tx.TxRef, billingEmail); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "could not save your billing email, please try again")
		return
	}
	tx.BillingEmail = billingEmail

	resp, err := h.startGatewayCheckout(billingEmail, tx)
	resp.BillingEmail = billingEmail
	if err != nil {
		httputil.Error(w, http.StatusBadGateway, "could not start payment with the selected provider, please try again")
		return
	}

	httputil.JSON(w, http.StatusOK, resp)
}

// ---------- Checkout session status ----------

type sessionStatusResponse struct {
	TxRef            string     `json:"tx_ref"`
	Reference        string     `json:"reference"`
	Status           string     `json:"status"`
	Gateway          string     `json:"gateway"`
	GatewayStatus    string     `json:"gateway_status,omitempty"` // gateway's own word, verify endpoint only
	Purpose          string     `json:"purpose"`
	TargetID         string     `json:"target_id"`
	Currency         string     `json:"currency"`
	Amount           int        `json:"amount_minor"`
	PaymentMethod    string     `json:"payment_method"`
	ExpiresAt        *time.Time `json:"expires_at"`
	ExpiresInSeconds int        `json:"expires_in_seconds"`
	BillingEmail     string     `json:"billing_email,omitempty"`
}

func sessionStatus(tx *Transaction, gatewayStatus string, now time.Time) sessionStatusResponse {
	return sessionStatusResponse{
		TxRef:            tx.TxRef,
		Reference:        tx.TxRef,
		Status:           tx.Status,
		Gateway:          tx.Gateway,
		GatewayStatus:    gatewayStatus,
		Purpose:          tx.Purpose,
		TargetID:         tx.TargetID,
		Currency:         tx.Currency,
		Amount:           tx.AmountMinor,
		PaymentMethod:    tx.PaymentMethod,
		ExpiresAt:        tx.ExpiresAt,
		ExpiresInSeconds: ExpiresInSeconds(tx.ExpiresAt, now),
		BillingEmail:     tx.BillingEmail,
	}
}

// GetSessionStatus lets the frontend poll a checkout session (tx_ref) to
// find out whether the gateway has confirmed payment yet — useful while the
// user is sitting on a "processing..." screen after returning from checkout.
func (h *Handler) GetSessionStatus(w http.ResponseWriter, r *http.Request) {
	txRef := chi.URLParam(r, "tx_ref")

	tx, err := h.Transactions.FindByTxRef(r.Context(), txRef)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "checkout session not found")
		return
	}

	// Only the user who owns this transaction (or a guest checkout with no
	// user_id) should be able to poll it — a stranger shouldn't be able to
	// learn someone else's payment status just by guessing a tx_ref... but
	// tx_ref is a 32-byte random token already, so this is defense in depth.
	callerID, _ := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if tx.UserID != nil && *tx.UserID != callerID {
		httputil.Error(w, http.StatusNotFound, "checkout session not found")
		return
	}

	// A bank-transfer session past its 15-minute window is dead — flip it
	// to expired here on read so polling clients see the truth without a
	// background sweeper having to exist first.
	now := time.Now()
	if IsExpiredBankTransfer(tx, now) {
		if err := h.Transactions.MarkExpired(r.Context(), tx.TxRef); err == nil {
			tx.Status = StatusExpired
		}
	}

	tx.BillingEmail = h.Transactions.BillingEmail(r.Context(), tx.TxRef)
	httputil.JSON(w, http.StatusOK, sessionStatus(tx, "", now))
}

// ---------- Verify by reference (popup confirm) ----------

type verifyRequest struct {
	Reference string `json:"reference"`
	TxRef     string `json:"tx_ref"`
}

// verifyReference pulls the reference from the query string
// (?reference= / ?tx_ref= / ?trxref=) or, for POST, a JSON body
// {"reference": "..."}. Query wins when both are present.
func verifyReference(r *http.Request) string {
	if ref := callbackTxRef(r.URL.Query()); ref != "" {
		return ref
	}
	if r.Method == http.MethodPost && r.Body != nil {
		var body verifyRequest
		if err := httputil.DecodeLenient(r, &body); err == nil {
			if ref := strings.TrimSpace(body.Reference); ref != "" {
				return ref
			}
			return strings.TrimSpace(body.TxRef)
		}
	}
	return ""
}

// VerifyPayment handles GET|POST /payments/verify?reference=<tx_ref>:
// the popup's onSuccess (and the payment-status page) call this to
// confirm payment without waiting for the webhook. It re-queries
// Paystack for the reference and, on success, fulfils through the exact
// same claim-guarded path as the webhook — calling it twice, or racing
// the webhook, fulfils once. The webhook stays the source of truth for
// payments nobody comes back to confirm (closed tab, bank/USSD redirect).
//
// Auth: OptionalAuth. A signed-in buyer's transaction requires that
// buyer's token (401 without, 404 for someone else's); a guest
// transaction (no user_id) verifies with the reference alone, which is
// the unguessable token the guest checkout just handed out.
// A non-success Paystack status never marks the transaction failed here:
// "ongoing"/"abandoned" can still turn into a paid charge on the same
// reference, so it stays pending (gateway_status says why) until the
// webhook or a later verify settles it.
func (h *Handler) VerifyPayment(w http.ResponseWriter, r *http.Request) {
	reference := verifyReference(r)
	if reference == "" {
		httputil.Error(w, http.StatusBadRequest, "reference is required")
		return
	}

	ctx := r.Context()
	tx, err := h.Transactions.FindByTxRef(ctx, reference)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "checkout session not found")
		return
	}
	if tx.UserID != nil {
		callerID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
		if !ok {
			httputil.ErrorCode(w, http.StatusUnauthorized, "UNAUTHORIZED", "sign in to continue")
			return
		}
		if *tx.UserID != callerID {
			httputil.Error(w, http.StatusNotFound, "checkout session not found")
			return
		}
	}

	now := time.Now()
	// Already settled: answer from the ledger, no gateway call. This is
	// what makes repeat verify calls (and verify-after-webhook) cheap
	// and idempotent.
	if tx.Status == StatusSucceeded || tx.Status == StatusFailed || tx.Status == StatusRefunded {
		httputil.JSON(w, http.StatusOK, sessionStatus(tx, "", now))
		return
	}
	if tx.Gateway != GatewayPaystack {
		// No verify-by-reference re-query for Flutterwave here; its
		// webhook settles the ledger and this returns that status.
		if IsExpiredBankTransfer(tx, now) {
			if err := h.Transactions.MarkExpired(ctx, tx.TxRef); err == nil {
				tx.Status = StatusExpired
			}
		}
		httputil.JSON(w, http.StatusOK, sessionStatus(tx, "", now))
		return
	}
	if !h.Paystack.Enabled() {
		httputil.ErrorCode(w, http.StatusNotImplemented, "GATEWAY_DISABLED",
			"paystack payments are disabled on this deployment")
		return
	}

	result, err := h.Paystack.VerifyTransaction(reference)
	if err != nil {
		httputil.Error(w, http.StatusBadGateway, "could not verify transaction with paystack")
		return
	}

	// Audit payload in the same spirit as the webhook's raw body.
	rawPayload, _ := json.Marshal(map[string]any{
		"source": "verify_endpoint", "reference": reference,
		"status": result.Status, "amount": result.AmountMinor,
		"fees": result.FeeMinor, "currency": result.Currency,
	})
	h.fulfilOrMarkFailed(r, reference, result.Status == "success", false,
		result.AmountMinor, result.FeeMinor, result.Currency, rawPayload)

	// Re-read: fulfilment (or a racing webhook) may have moved it.
	if fresh, err := h.Transactions.FindByTxRef(ctx, reference); err == nil {
		tx = fresh
	}
	if IsExpiredBankTransfer(tx, now) {
		if err := h.Transactions.MarkExpired(ctx, tx.TxRef); err == nil {
			tx.Status = StatusExpired
		}
	}
	httputil.JSON(w, http.StatusOK, sessionStatus(tx, result.Status, now))
}

// ---------- Coin bundles ----------

// ListCoinBundles returns every purchasable coin bundle. Public.
func (h *Handler) ListCoinBundles(w http.ResponseWriter, r *http.Request) {
	bundles, err := h.CoinBundles.ListActive(r.Context())
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, bundles)
}

type checkoutCoinBundleRequest struct {
	BundleCode    string `json:"bundle_code"`
	TargetID      string `json:"target_id"` // alias of bundle_code
	Gateway       string `json:"gateway"`
	Currency      string `json:"currency"`
	PaymentMethod string `json:"payment_method"` // card (default), bank_transfer, ussd, mobile_wallet
	AmountMinor   *int   `json:"amount_minor"`
	Amount        *int   `json:"amount"`
}

// CheckoutCoinBundle creates a pending transaction for a coin top-up —
// same pattern as Checkout for event tickets, just a different product.
func (h *Handler) CheckoutCoinBundle(w http.ResponseWriter, r *http.Request) {
	var req checkoutCoinBundleRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	// Auth is checked inside, after gateway/currency validation,
	// matching the original recharge ordering.
	userID, _ := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	h.checkoutCoinBundle(w, r, userID, req)
}

func (h *Handler) checkoutCoinBundle(w http.ResponseWriter, r *http.Request, userID uuid.UUID, req checkoutCoinBundleRequest) {
	req.Gateway = strings.ToLower(strings.TrimSpace(req.Gateway))
	if req.Gateway == "" {
		req.Gateway = GatewayPaystack
	}
	if req.Gateway != GatewayPaystack && req.Gateway != GatewayFlutterwave {
		httputil.Error(w, http.StatusBadRequest, "gateway must be 'paystack' or 'flutterwave'")
		return
	}
	if !h.requireGateway(w, req.Gateway) {
		return
	}
	currency, ok := normalizeCurrency(req.Currency)
	if !ok {
		writeCurrencyUnsupported(w)
		return
	}
	req.Currency = currency
	if req.BundleCode == "" {
		req.BundleCode = req.TargetID
	}
	method, err := NormalizePaymentMethod(req.PaymentMethod)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, err.Error())
		return
	}
	req.PaymentMethod = method
	if userID == uuid.Nil {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	ctx := r.Context()

	bundle, err := h.CoinBundles.FindActiveByCode(ctx, req.BundleCode)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "coin bundle not found")
		return
	}

	u, err := h.Users.FindByID(ctx, userID)
	if err != nil {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	amountMinor := bundle.PriceFor(req.Currency)
	if amountMinor <= 0 {
		httputil.ErrorCode(w, http.StatusBadRequest, "CURRENCY_NOT_SUPPORTED",
			"this bundle is not available in the selected currency")
		return
	}
	if !clientAmountOK(req.AmountMinor, req.Amount, amountMinor) {
		writeAmountMismatch(w, req.Currency, amountMinor)
		return
	}
	if err := ValidateCheckoutInput(u.Email, req.Currency, amountMinor); err != nil {
		httputil.Error(w, http.StatusBadRequest, err.Error())
		return
	}

	txRef, err := security.RandomToken(16)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	// target_id stores the bundle code — the webhook re-fetches it to find
	// out how many coins to credit once payment is confirmed.
	tx, err := h.Transactions.Create(ctx, txRef, userID, req.Gateway, req.PaymentMethod, PurposeCoinBundle, bundle.Code, req.Currency, amountMinor, CheckoutExpiry(req.PaymentMethod, time.Now(), h.CheckoutTTL))
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	resp, err := h.startGatewayCheckout(u.Email, tx)
	if err != nil {
		httputil.Error(w, http.StatusBadGateway, "could not start payment with the selected provider, please try again")
		return
	}

	httputil.JSON(w, http.StatusOK, resp)
}

// ---------- Webhooks ----------

type paystackWebhookPayload struct {
	Event string `json:"event"`
	Data  struct {
		Reference string `json:"reference"`
	} `json:"data"`
}

// PaystackWebhook handles Paystack's server-to-server payment notifications.
// Flow: verify signature -> independently re-verify with Paystack's API
// (never trust the webhook body's own status field) -> fulfil the order.
func (h *Handler) PaystackWebhook(w http.ResponseWriter, r *http.Request) {
	if !h.requireWebhookGateway(w, GatewayPaystack) {
		return
	}
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "could not read request body")
		return
	}

	signature := r.Header.Get("x-paystack-signature")
	if !h.Paystack.VerifySignature(rawBody, signature) {
		httputil.Error(w, http.StatusUnauthorized, "invalid signature")
		return
	}

	var payload paystackWebhookPayload
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid payload")
		return
	}
	if payload.Event != "charge.success" {
		// Acknowledge receipt of events we don't act on so Paystack stops retrying.
		httputil.Message(w, http.StatusOK, "ignored")
		return
	}

	result, err := h.Paystack.VerifyTransaction(payload.Data.Reference)
	if err != nil {
		httputil.Error(w, http.StatusBadGateway, "could not verify transaction with paystack")
		return
	}

	// Webhook path may mark failed: Paystack told us charge.success, so
	// its own verify disagreeing is terminal, not "still ongoing".
	h.fulfilOrMarkFailed(r, payload.Data.Reference, result.Status == "success", true,
		result.AmountMinor, result.FeeMinor, result.Currency, rawBody)
	httputil.Message(w, http.StatusOK, "processed")
}

type flwWebhookPayload struct {
	Event string `json:"event"`
	Data  struct {
		ID     interface{} `json:"id"` // Flutterwave sends this as a number
		TxRef  string      `json:"tx_ref"`
		Status string      `json:"status"`
	} `json:"data"`
}

// FlutterwaveWebhook handles Flutterwave's server-to-server payment notifications.
func (h *Handler) FlutterwaveWebhook(w http.ResponseWriter, r *http.Request) {
	if !h.requireWebhookGateway(w, GatewayFlutterwave) {
		return
	}
	verifHash := r.Header.Get("verif-hash")
	if !h.Flutterwave.VerifyWebhookHash(verifHash) {
		httputil.Error(w, http.StatusUnauthorized, "invalid signature")
		return
	}

	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "could not read request body")
		return
	}

	var payload flwWebhookPayload
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid payload")
		return
	}

	// Flutterwave's transaction ID is needed for the independent re-verify call.
	flwID := toTransactionIDString(payload.Data.ID)
	status, txRef, currency, amountMinor, feeMinor, err := h.Flutterwave.VerifyTransaction(flwID)
	if err != nil {
		httputil.Error(w, http.StatusBadGateway, "could not verify transaction with flutterwave")
		return
	}
	if txRef == "" {
		txRef = payload.Data.TxRef
	}

	h.fulfilOrMarkFailed(r, txRef, status == "successful", true, amountMinor, feeMinor, currency, rawBody)
	httputil.Message(w, http.StatusOK, "processed")
}

// fulfilOrMarkFailed is shared by both webhook handlers and the verify
// endpoint once the gateway's own API has confirmed (or denied) the
// charge. It is idempotent under repeats and races: MarkSucceeded /
// MarkFailed claim the reference with a status-guarded UPDATE, and only
// the claim winner runs the fulfilment below, so a webhook and a popup
// verify landing together credit coins / grant the pass exactly once.
// markFailedOnFailure is true only for webhooks — a verify that finds
// the charge not-yet-successful leaves it pending for a later settle.
func (h *Handler) fulfilOrMarkFailed(r *http.Request, txRef string, succeeded, markFailedOnFailure bool, amountMinor, feeMinor int, currency string, rawPayload []byte) {
	ctx := r.Context()

	tx, err := h.Transactions.FindByTxRef(ctx, txRef)
	if err != nil {
		return // unknown reference — nothing we can safely do
	}
	// Settled already; webhooks and verify calls can and do repeat.
	// 'expired' is the one exception: a late bank-transfer success may
	// still claim it (see Repository.MarkSucceeded).
	if tx.Status != StatusPending && !(tx.Status == StatusExpired && succeeded) {
		return
	}

	if !succeeded {
		if markFailedOnFailure {
			if claimed, err := h.Transactions.MarkFailed(ctx, txRef, rawPayload); err == nil && claimed {
				h.pushPaymentStatus(tx, "failed")
			}
		}
		return
	}

	// The gateway confirming "success" is not enough on its own: the
	// amount (and currency, when the gateway reports it) must be the
	// amount this reference was created for. A mismatch fulfils
	// nothing and leaves the transaction pending for a human to look
	// at, rather than granting a pass/coins for the wrong payment.
	if amountMinor != tx.AmountMinor || (currency != "" && currency != tx.Currency) {
		return
	}

	claimed, err := h.Transactions.MarkSucceeded(ctx, txRef, feeMinor, rawPayload)
	if err != nil || !claimed {
		return // lost the race to the webhook/verify twin; it fulfils
	}

	switch tx.Purpose {
	case PurposeEventPass:
		if tx.UserID == nil {
			// Guest purchase: no account to grant a pass to — the magic
			// watch link emailed by the guest package is the entitlement.
			if h.Guest != nil {
				_ = h.Guest.FulfillGuestPurchase(ctx, tx)
			}
			break
		}
		tierID, err := uuid.Parse(tx.TargetID)
		if err != nil {
			break
		}
		tier, err := h.Events.FindTierByID(ctx, tierID)
		if err != nil {
			break
		}
		_ = h.Events.GrantPass(ctx, *tx.UserID, tier.EventID, tier.ID, tx.ID)

	case PurposeCoinBundle:
		if tx.UserID == nil {
			break
		}
		bundle, err := h.CoinBundles.FindActiveByCode(ctx, tx.TargetID)
		if err != nil {
			break
		}
		_ = h.Wallets.Credit(ctx, *tx.UserID, bundle.TotalCoins(), wallet.TxTypeRecharge, tx.ID)

	case PurposeSubscription:
		if tx.UserID == nil {
			break
		}
		plan, err := h.Subscriptions.FindActivePlanByCode(ctx, tx.TargetID)
		if err != nil {
			break
		}
		var periodEnd time.Time
		if plan.BillingPeriod == "annual" {
			periodEnd = time.Now().AddDate(1, 0, 0)
		} else {
			periodEnd = time.Now().AddDate(0, 1, 0)
		}
		_ = h.Subscriptions.Create(ctx, *tx.UserID, plan.Code, tx.Gateway, periodEnd)

	default:
	}
	h.pushPaymentStatus(tx, "succeeded")
	if tx.Purpose == PurposeCoinBundle && tx.UserID != nil && h.Hub != nil {
		h.Hub.Broadcast(ws.UserChannel(*tx.UserID), "wallet.updated", map[string]any{"reason": "recharge", "tx_ref": txRef})
		h.Hub.Broadcast(ws.UserChannel(*tx.UserID), "toast.push", map[string]any{"kind": "coin_credit", "title": "Coins added", "body": "Your stream wallet has been credited."})
	}
}

// pushPaymentStatus notifies the buyer's user channel, if signed in.
func (h *Handler) pushPaymentStatus(tx *Transaction, status string) {
	if h.Hub == nil || tx.UserID == nil {
		return
	}
	h.Hub.Broadcast(ws.UserChannel(*tx.UserID), "payment.status_changed",
		map[string]any{"tx_ref": tx.TxRef, "status": status, "purpose": tx.Purpose})
}

// toTransactionIDString handles Flutterwave sending the transaction id as a
// JSON number (decoded by encoding/json as float64) rather than a string.
func toTransactionIDString(v interface{}) string {
	switch val := v.(type) {
	case string:
		return val
	case float64:
		return strconv.FormatInt(int64(val), 10)
	default:
		return ""
	}
}
