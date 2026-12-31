package guest

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/event"
	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/payment"
	"naija-stream-auth/internal/security"
)

var emailRegex = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)

// MagicLinkMailer is the one email guest mode sends. mailer.SMTPMailer
// satisfies it; nil is allowed (links are still created, just not emailed
// — useful before SMTP is configured).
type MagicLinkMailer interface {
	SendMagicWatchLink(to, watchURL, eventTitle string) error
}

// Handler bundles guest checkout + magic-link watching. It reuses the
// event repository for tier/event reads and the payment gateway clients
// for hosted checkout, so guest and signed-in purchases behave the same.
type Handler struct {
	Guests      *Repository
	Events      *event.Repository
	Paystack    *payment.PaystackClient
	Flutterwave *payment.FlutterwaveClient
	Mailer      MagicLinkMailer

	// JWTSecret signs magic tokens (HMAC). Reusing the app secret keeps
	// wiring simple; rotating it invalidates outstanding watch links.
	JWTSecret string

	AppBaseURL      string // API base, for gateway callback URLs
	FrontendBaseURL string // frontend base, for the emailed watch link

	CheckoutTTL time.Duration // how long an unpaid guest transaction stays valid
	MagicTTL    time.Duration // watch-link lifetime; 0 means 7 days
}

func (h *Handler) checkoutTTL() time.Duration {
	if h.CheckoutTTL > 0 {
		return h.CheckoutTTL
	}
	return 30 * time.Minute
}

func (h *Handler) magicTTL() time.Duration {
	if h.MagicTTL > 0 {
		return h.MagicTTL
	}
	return 7 * 24 * time.Hour
}

// ---------- Guest checkout ----------

type checkoutRequest struct {
	Email         string `json:"email"`
	EventID       string `json:"event_id"` // event UUID or slug
	TierID        string `json:"tier_id"`
	Currency      string `json:"currency"`       // NGN, USD or GBP
	Gateway       string `json:"gateway"`        // paystack or flutterwave
	PaymentMethod string `json:"payment_method"` // card (default), bank_transfer or ussd
	// AmountMinor, when sent, must equal the tier price in the
	// chosen currency or checkout is rejected (AMOUNT_MISMATCH).
	AmountMinor *int `json:"amount_minor"`
	Amount      *int `json:"amount"`
}

// checkoutResponse mirrors payment's checkout shape so the frontend
// opens the Paystack popup the same way for guests: access_code for
// PaystackPop.resumeTransaction, authorization_url/checkout_url as the
// hosted fallback, reference == tx_ref. access_code is "" for
// Flutterwave (redirect to checkout_url instead).
type checkoutResponse struct {
	CheckoutURL      string     `json:"checkout_url"`
	AuthorizationURL string     `json:"authorization_url"`
	AccessCode       string     `json:"access_code"`
	Reference        string     `json:"reference"`
	TxRef            string     `json:"tx_ref"`
	Gateway          string     `json:"gateway"`
	PaymentMethod    string     `json:"payment_method"`
	ExpiresAt        *time.Time `json:"expires_at"`
	GuestEmail       string     `json:"guest_email"`
	EventID          uuid.UUID  `json:"event_id"`
	Purpose          string     `json:"purpose"`
	TierID           string     `json:"tier_id"`
	Currency         string     `json:"currency"`
	AmountMinor      int        `json:"amount_minor"`
}

// Checkout starts an event-pass purchase with no account: email + tier in,
// popup access_code / hosted checkout URL out. The magic watch link is NOT created
// here — only the payment webhook creates it, once money actually lands
// (see FulfillGuestPurchase).
func (h *Handler) Checkout(w http.ResponseWriter, r *http.Request) {
	var req checkoutRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	req.Email = strings.TrimSpace(req.Email)
	if !emailRegex.MatchString(req.Email) {
		httputil.Error(w, http.StatusBadRequest, "please provide a valid email address")
		return
	}
	req.Gateway = strings.ToLower(strings.TrimSpace(req.Gateway))
	if req.Gateway == "" {
		req.Gateway = payment.GatewayPaystack
	}
	if req.Gateway != payment.GatewayPaystack && req.Gateway != payment.GatewayFlutterwave {
		httputil.Error(w, http.StatusBadRequest, "gateway must be 'paystack' or 'flutterwave'")
		return
	}
	// Disabled gateway (e.g. FLUTTERWAVE_ENABLED=false): fail clearly
	// before any transaction row is created.
	if (req.Gateway == payment.GatewayPaystack && !h.Paystack.Enabled()) ||
		(req.Gateway == payment.GatewayFlutterwave && !h.Flutterwave.Enabled()) {
		httputil.ErrorCode(w, http.StatusBadRequest, "GATEWAY_DISABLED",
			req.Gateway+" payments are disabled on this deployment — please choose another payment provider")
		return
	}
	req.Currency = strings.ToUpper(strings.TrimSpace(req.Currency))
	if req.Currency != "NGN" && req.Currency != "USD" && req.Currency != "GBP" {
		httputil.ErrorCode(w, http.StatusBadRequest, "CURRENCY_NOT_SUPPORTED",
			"currency must be NGN, USD or GBP")
		return
	}
	if req.PaymentMethod == "" {
		req.PaymentMethod = "card"
	}
	if req.PaymentMethod != "card" && req.PaymentMethod != "bank_transfer" && req.PaymentMethod != "ussd" {
		httputil.Error(w, http.StatusBadRequest, "payment_method must be card, bank_transfer or ussd")
		return
	}

	eventID, err := uuid.Parse(req.EventID)
	if err != nil {
		// Slug spelling is accepted for the event reference.
		ev, slugErr := h.Events.FindByIDOrSlug(r.Context(), req.EventID)
		if slugErr != nil {
			httputil.Error(w, http.StatusBadRequest, "invalid event_id")
			return
		}
		eventID = ev.ID
	}
	tierID, err := uuid.Parse(req.TierID)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid tier_id")
		return
	}

	ctx := r.Context()

	tier, err := h.Events.FindTierByID(ctx, tierID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "ticket tier not found")
		return
	}
	// The tier must belong to the event the buyer thinks they are buying.
	if tier.EventID != eventID {
		httputil.ErrorCode(w, http.StatusBadRequest, "TIER_EVENT_MISMATCH",
			"ticket tier does not belong to this event")
		return
	}

	alreadyPaid, err := h.Guests.HasGuestPass(ctx, req.Email, eventID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if alreadyPaid {
		httputil.ErrorCode(w, http.StatusConflict, "ALREADY_PURCHASED", "this email already has a pass for this event — check your inbox for the watch link")
		return
	}

	// Price comes from the server-side tier record, never from the client.
	amountMinor := tier.PriceFor(req.Currency)
	if amountMinor <= 0 {
		httputil.ErrorCode(w, http.StatusBadRequest, "CURRENCY_NOT_SUPPORTED",
			"this tier is not available in the selected currency")
		return
	}
	for _, sent := range []*int{req.AmountMinor, req.Amount} {
		if sent != nil && *sent != amountMinor {
			httputil.JSON(w, http.StatusBadRequest, map[string]interface{}{
				"error":        "amount does not match the tier price in the selected currency",
				"code":         "AMOUNT_MISMATCH",
				"currency":     req.Currency,
				"amount_minor": amountMinor,
				"tier_id":      tier.ID,
				"event_id":     eventID,
			})
			return
		}
	}
	if err := payment.ValidateCheckoutInput(req.Email, req.Currency, amountMinor); err != nil {
		httputil.Error(w, http.StatusBadRequest, err.Error())
		return
	}

	txRef, err := security.RandomToken(16)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	expiresAt := time.Now().Add(h.checkoutTTL())
	if _, err := h.Guests.CreateGuestTransaction(ctx, txRef, req.Email, req.Gateway, req.PaymentMethod, tier.ID.String(), req.Currency, amountMinor, expiresAt); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	// callback_url retained for the hosted bank/USSD redirect flow;
	// popup payments confirm via the webhook / POST /payments/verify.
	resp := checkoutResponse{
		Reference:     txRef,
		TxRef:         txRef,
		Gateway:       req.Gateway,
		PaymentMethod: req.PaymentMethod,
		ExpiresAt:     &expiresAt,
		GuestEmail:    req.Email,
		EventID:       eventID,
		Purpose:       payment.PurposeEventPass,
		TierID:        tier.ID.String(),
		Currency:      req.Currency,
		AmountMinor:   amountMinor,
	}
	switch req.Gateway {
	case payment.GatewayPaystack:
		if h.Paystack == nil {
			httputil.ErrorCode(w, http.StatusNotImplemented, "GATEWAY_NOT_CONFIGURED", "paystack is not configured yet")
			return
		}
		// WithMethod: the guest's chosen method (bank_transfer/ussd)
		// must restrict checkout too — plain InitializeTransaction
		// silently forced card.
		var result *payment.InitializeResult
		result, err = h.Paystack.InitializeTransactionWithMethod(req.Email, txRef, req.Currency, amountMinor, payment.CallbackURL(h.AppBaseURL, "/api/v1/payments/paystack/callback"), req.PaymentMethod)
		if err == nil {
			resp.CheckoutURL = result.AuthorizationURL
			resp.AuthorizationURL = result.AuthorizationURL
			resp.AccessCode = result.AccessCode
			if result.Reference != "" {
				resp.Reference = result.Reference
			}
		}
	case payment.GatewayFlutterwave:
		if h.Flutterwave == nil {
			httputil.ErrorCode(w, http.StatusNotImplemented, "GATEWAY_NOT_CONFIGURED", "flutterwave is not configured yet")
			return
		}
		resp.CheckoutURL, err = h.Flutterwave.InitializePaymentWithMethod(req.Email, txRef, req.Currency, amountMinor, payment.CallbackURL(h.AppBaseURL, "/api/v1/payments/flutterwave/callback"), req.PaymentMethod)
		resp.AuthorizationURL = resp.CheckoutURL
	}
	if err != nil {
		payment.LogInitializeFailure(req.Gateway, txRef, req.Email, req.Currency, amountMinor, err)
		httputil.Error(w, http.StatusBadGateway, "could not start payment with the selected provider, please try again")
		return
	}

	httputil.JSON(w, http.StatusOK, resp)
}

// ---------- Webhook fulfilment ----------

// FulfillGuestPurchase is called by the payment webhook (through the
// payment.GuestFulfiller interface) once a guest transaction succeeds: it
// mints the magic watch link, stores its hash, and emails it. Safe to
// call again for the same transaction — an existing live link is kept and
// no second email is sent.
func (h *Handler) FulfillGuestPurchase(ctx context.Context, tx *payment.Transaction) error {
	if tx == nil || tx.GuestEmail == nil || *tx.GuestEmail == "" {
		return nil // not a guest purchase; nothing to do
	}
	email := *tx.GuestEmail

	tierID, err := uuid.Parse(tx.TargetID)
	if err != nil {
		return err
	}
	tier, err := h.Events.FindTierByID(ctx, tierID)
	if err != nil {
		return err
	}
	ev, err := h.Events.FindByID(ctx, tier.EventID)
	if err != nil {
		return err
	}

	alreadyIssued, err := h.Guests.HasLiveMagicToken(ctx, tx.ID)
	if err != nil {
		return err
	}
	if alreadyIssued {
		return nil
	}

	// Link lives at least MagicTTL, and at least until the replay window
	// closes when the event advertises one.
	expiresAt := time.Now().Add(h.magicTTL())
	if ev.ReplayExpiresAt != nil && ev.ReplayExpiresAt.After(expiresAt) {
		expiresAt = *ev.ReplayExpiresAt
	}

	rawToken, err := newMagicToken(h.JWTSecret, email, ev.ID, tx.ID, expiresAt)
	if err != nil {
		return err
	}
	if err := h.Guests.CreateMagicToken(ctx, email, ev.ID, tx.ID, HashMagicToken(rawToken), expiresAt); err != nil {
		return err
	}

	if h.Mailer != nil {
		// The frontend serves /guest/watch and calls GET /api/v1/guest/watch
		// with this token; the link itself carries no other credential.
		watchURL := strings.TrimRight(h.FrontendBaseURL, "/") + "/guest/watch?token=" + url.QueryEscape(rawToken)
		if err := h.Mailer.SendMagicWatchLink(email, watchURL, ev.Title); err != nil {
			// Token is stored, so support can re-issue; surface the error
			// so the webhook caller can log it rather than lose it silently.
			return err
		}
	}
	return nil
}

// ---------- Magic-link watch ----------

type watchResponse struct {
	Event         event.EventSummary `json:"event"`
	Entitled      bool               `json:"entitled"`
	GuestEmail    string             `json:"guest_email"`
	TransactionID uuid.UUID          `json:"transaction_id"`
	PaymentStatus string             `json:"payment_status"`
	ExpiresAt     time.Time          `json:"expires_at"`
	PlaybackURL   string             `json:"playback_url,omitempty"`
}

// Watch verifies a magic link and returns the event plus entitlement
// proof. PlaybackURL is included only when the purchase succeeded and a
// live/replay stream URL exists; before the event starts the buyer still
// gets a valid entitled response with no URL yet.
func (h *Handler) Watch(w http.ResponseWriter, r *http.Request) {
	rawToken := r.URL.Query().Get("token")
	if rawToken == "" {
		httputil.ErrorCode(w, http.StatusBadRequest, "MAGIC_TOKEN_REQUIRED", "a watch link token is required")
		return
	}

	payload, err := verifyMagicToken(h.JWTSecret, rawToken, time.Now())
	if err != nil {
		httputil.ErrorCode(w, http.StatusUnauthorized, "MAGIC_TOKEN_INVALID", "this watch link is invalid or has expired")
		return
	}

	ctx := r.Context()

	// Signature alone is not enough: the hash must exist in the table, so
	// links can be revoked by deleting the row.
	record, err := h.Guests.FindMagicTokenByHash(ctx, HashMagicToken(rawToken))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			httputil.ErrorCode(w, http.StatusUnauthorized, "MAGIC_TOKEN_INVALID", "this watch link is invalid or has expired")
			return
		}
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	// Stored row and signed payload must agree — defence in depth against
	// a token minted for one purchase being replayed against another.
	if record.EventID == nil || record.TransactionID == nil ||
		*record.EventID != payload.EventID || *record.TransactionID != payload.TransactionID ||
		!strings.EqualFold(record.Email, payload.Email) ||
		time.Now().After(record.ExpiresAt) {
		httputil.ErrorCode(w, http.StatusUnauthorized, "MAGIC_TOKEN_INVALID", "this watch link is invalid or has expired")
		return
	}

	status, guestEmail, err := h.Guests.TransactionStatus(ctx, payload.TransactionID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if status != payment.StatusSucceeded || guestEmail == nil || !strings.EqualFold(*guestEmail, payload.Email) {
		httputil.ErrorCode(w, http.StatusForbidden, "PAYMENT_NOT_COMPLETED", "payment for this ticket has not completed")
		return
	}

	ev, err := h.Events.FindByID(ctx, payload.EventID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "event not found")
		return
	}

	_ = h.Guests.MarkMagicTokenUsed(ctx, record.ID)

	resp := watchResponse{
		Event:         ev.ToSummary(),
		Entitled:      true,
		GuestEmail:    payload.Email,
		TransactionID: payload.TransactionID,
		PaymentStatus: status,
		ExpiresAt:     record.ExpiresAt,
	}
	if playbackURL, found, err := h.Guests.PlaybackURL(ctx, ev.ID); err == nil && found {
		resp.PlaybackURL = playbackURL
	}

	httputil.JSON(w, http.StatusOK, resp)
}

// ---------- Guest checkout status polling ----------

type checkoutStatusResponse struct {
	TxRef         string     `json:"tx_ref"`
	Reference     string     `json:"reference"`
	Status        string     `json:"status"`
	GuestEmail    string     `json:"guest_email"`
	Currency      string     `json:"currency"`
	AmountMinor   int        `json:"amount_minor"`
	Gateway       string     `json:"gateway"`
	PaymentMethod string     `json:"payment_method"`
	Purpose       string     `json:"purpose"`
	EventID       string     `json:"event_id,omitempty"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	// WatchLinkEmailed is true once payment succeeded: the magic watch
	// link itself is only ever sent by email (its hash is what we
	// store), never returned here.
	WatchLinkEmailed bool `json:"watch_link_emailed"`
}

// guestStatusAllowed is the polling credential check: the buyer must
// present the same email they checked out with, alongside the
// high-entropy tx_ref. Mismatches answer exactly like an unknown
// reference so the endpoint cannot probe other people's purchases.
func guestStatusAllowed(txEmail, presentedEmail string) bool {
	return presentedEmail != "" && strings.EqualFold(strings.TrimSpace(txEmail), strings.TrimSpace(presentedEmail))
}

// CheckoutStatus lets a guest poll their purchase without an account:
// GET /guest/checkout/{tx_ref}/status?email=<checkout email>. This is
// the guest twin of the auth-only GET /checkout/sessions/{tx_ref}.
func (h *Handler) CheckoutStatus(w http.ResponseWriter, r *http.Request) {
	txRef := chi.URLParam(r, "tx_ref")
	email := r.URL.Query().Get("email")
	if txRef == "" || !emailRegex.MatchString(strings.TrimSpace(email)) {
		httputil.Error(w, http.StatusBadRequest, "tx_ref and the checkout email are required")
		return
	}
	ctx := r.Context()
	tx, err := h.Guests.FindGuestTransactionByRef(ctx, txRef)
	if err != nil || !guestStatusAllowed(tx.GuestEmail, email) {
		httputil.Error(w, http.StatusNotFound, "checkout not found")
		return
	}
	resp := checkoutStatusResponse{
		TxRef:            tx.TxRef,
		Reference:        tx.TxRef,
		Status:           tx.Status,
		GuestEmail:       tx.GuestEmail,
		Currency:         tx.Currency,
		AmountMinor:      tx.AmountMinor,
		Gateway:          tx.Gateway,
		PaymentMethod:    tx.PaymentMethod,
		Purpose:          "event_pass",
		ExpiresAt:        tx.ExpiresAt,
		WatchLinkEmailed: tx.Status == payment.StatusSucceeded,
	}
	// target_id holds the tier id; surface the event so the status
	// page can name/link the purchase.
	if tierID, err := uuid.Parse(tx.TierID); err == nil {
		if tier, err := h.Events.FindTierByID(ctx, tierID); err == nil {
			resp.EventID = tier.EventID.String()
		}
	}
	httputil.JSON(w, http.StatusOK, resp)
}
