package creator

import (
	"net/http"
	"strings"

	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/media"
	"naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/security"
	"naija-stream-auth/internal/upload"
	"naija-stream-auth/internal/user"
)

type Handler struct {
	Creators *Repository
	Users    *user.Repository
	// Media backs the studio content endpoints; optional until wired.
	Media *media.Repository
	// Uploads verifies uploaded objects (HEAD) before registration and
	// deletes storage objects when content/albums are deleted. Nil or
	// unconfigured: external-URL registration still works, uploaded
	// files answer 501 STORAGE_NOT_CONFIGURED.
	Uploads *upload.Service
	// Gateway clients for payout transfers. Optional until main.go wires
	// them — nil/unconfigured simply means payouts stay pending for
	// manual review, exactly as before.
	Paystack    PaystackTransferer
	Flutterwave FlutterwaveTransferer
}

type applyRequest struct {
	StageName string  `json:"stage_name"`
	Category  string  `json:"category"`
	Bio       *string `json:"bio"`
	// Base city / social link persist separately (migration 010);
	// city/social are the studio form's spellings.
	BaseCity  string `json:"base_city"`
	City      string `json:"city"`
	SocialURL string `json:"social_url"`
	Social    string `json:"social"`
	// Payout destination collected at application time so the first
	// payout does not need it re-entered. Never echoed back.
	PayoutBankCode      string `json:"payout_bank_code"`
	PayoutBankName      string `json:"payout_bank_name"`
	PayoutAccountNumber string `json:"payout_account_number"`
	PayoutAccountName   string `json:"payout_account_name"`
	PayoutGateway       string `json:"payout_gateway"`
}

// Apply lets any logged-in viewer apply to become a creator. Sets
// role='creator' immediately (so they can hit /creator/* routes at all)
// but kyc_status stays 'pending' until an admin approves it — the
// RequireCreator gate checks both, so applying alone doesn't unlock anything.
func (h *Handler) Apply(w http.ResponseWriter, r *http.Request) {
	var req applyRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.StageName == "" || req.Category == "" {
		httputil.Error(w, http.StatusBadRequest, "stage_name and category are required")
		return
	}

	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	ctx := r.Context()
	city := strings.TrimSpace(req.BaseCity)
	if city == "" {
		city = strings.TrimSpace(req.City)
	}
	social := strings.TrimSpace(req.SocialURL)
	if social == "" {
		social = strings.TrimSpace(req.Social)
	}
	if err := h.Creators.Apply(ctx, userID, ApplicationInput{
		StageName: req.StageName, Category: req.Category, Bio: req.Bio,
		BaseCity: city, SocialURL: social,
		PayoutBankCode:      strings.TrimSpace(req.PayoutBankCode),
		PayoutBankName:      strings.TrimSpace(req.PayoutBankName),
		PayoutAccountNumber: strings.TrimSpace(req.PayoutAccountNumber),
		PayoutAccountName:   strings.TrimSpace(req.PayoutAccountName),
		PayoutGateway:       strings.TrimSpace(req.PayoutGateway),
	}); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if err := h.Users.UpdateRole(ctx, userID, user.RoleCreator); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	status, err := h.Creators.GetApplicationStatus(ctx, userID)
	if err != nil {
		httputil.Message(w, http.StatusCreated, "application received — pending review")
		return
	}
	httputil.JSON(w, http.StatusCreated, map[string]interface{}{
		"message":     "application received — pending review",
		"application": status,
	})
}

// ApplicationStatus lets any logged-in user see their own Creator Studio
// application feedback (pending/approved/rejected/none) before the
// RequireCreator gate would let them into the studio itself.
func (h *Handler) ApplicationStatus(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	status, err := h.Creators.GetApplicationStatus(r.Context(), userID)
	if err != nil {
		httputil.ServerError(w, r, err)
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{"application": status})
}

// Dashboard returns a minimal summary for the logged-in creator.
func (h *Handler) Dashboard(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	stats, err := h.Creators.DashboardStats(r.Context(), creatorID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, stats)
}

// Analytics returns a real day-by-day time-series (gift coins/revenue
// estimate, new followers, event passes sold, media plays) for
// ?range=7d|30d|90d, defaulting to 30d. See analytics.go for sources.
func (h *Handler) Analytics(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	rangeParam := r.URL.Query().Get("range")
	days, err := ParseAnalyticsRange(rangeParam)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, err.Error())
		return
	}
	analytics, err := h.Creators.AnalyticsSeries(r.Context(), creatorID, days)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if rangeParam == "" {
		rangeParam = "30d"
	}
	analytics.Range = rangeParam
	httputil.JSON(w, http.StatusOK, analytics)
}

type payoutRequest struct {
	Currency    string `json:"currency"`
	AmountMinor int    `json:"amount_minor"`
	// Optional one-off payout destination. When omitted, the bank details
	// saved on the creator profile are used. Never logged or echoed back.
	Gateway       string `json:"gateway"`
	BankCode      string `json:"bank_code"`
	AccountNumber string `json:"account_number"`
	AccountName   string `json:"account_name"`
}

type payoutResponse struct {
	ID     string `json:"id"`
	Status string `json:"status"` // processing (transfer sent) or pending (manual review)
	Mode   string `json:"mode"`   // gateway_transfer or manual_review
	Note   string `json:"note,omitempty"`
}

// RequestPayout records the payout request, then — when bank details are
// available (in the request or saved on the profile) and the gateway is
// configured — attempts a real transfer. Otherwise the row stays
// 'pending' for manual review by finance, which is also what happens if
// the gateway rejects the transfer: the bookkeeping row is always kept
// and the creator is told plainly which path their payout took.
func (h *Handler) RequestPayout(w http.ResponseWriter, r *http.Request) {
	var req payoutRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.AmountMinor <= 0 {
		httputil.Error(w, http.StatusBadRequest, "amount_minor must be positive")
		return
	}
	if req.Currency != "NGN" && req.Currency != "USD" && req.Currency != "GBP" {
		httputil.Error(w, http.StatusBadRequest, "currency must be NGN, USD or GBP")
		return
	}
	if req.Gateway != "" && req.Gateway != "paystack" && req.Gateway != "flutterwave" {
		httputil.Error(w, http.StatusBadRequest, "gateway must be 'paystack' or 'flutterwave'")
		return
	}

	creatorID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	ctx := r.Context()

	// Bookkeeping first: even if the transfer blows up, finance can see
	// the request and pay it manually.
	id, err := h.Creators.RequestPayout(ctx, creatorID, req.Currency, req.AmountMinor)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	details := &PayoutBankDetails{
		Gateway: req.Gateway, BankCode: req.BankCode,
		AccountNumber: req.AccountNumber, AccountName: req.AccountName,
	}
	if !details.complete() {
		if saved, err := h.Creators.PayoutBankDetails(ctx, creatorID); err == nil && saved != nil {
			details = saved
		}
	}

	attempted, transferErr := h.attemptPayoutTransfer(id, req.Currency, req.AmountMinor, details)
	switch {
	case attempted && transferErr == nil:
		_ = h.Creators.UpdatePayoutStatus(ctx, id, "processing")
		httputil.JSON(w, http.StatusCreated, payoutResponse{
			ID: id.String(), Status: "processing", Mode: "gateway_transfer",
			Note: "transfer submitted to the gateway",
		})
	case attempted && transferErr != nil:
		// Stay pending for manual review; don't leak gateway internals
		// (or anything about the bank details) to the client.
		httputil.JSON(w, http.StatusCreated, payoutResponse{
			ID: id.String(), Status: "pending", Mode: "manual_review",
			Note: "automatic transfer could not be completed; payout is pending manual review",
		})
	default:
		httputil.JSON(w, http.StatusCreated, payoutResponse{
			ID: id.String(), Status: "pending", Mode: "manual_review",
			Note: "payout is pending manual review",
		})
	}
}

type blockUserRequest struct {
	UserID string `json:"user_id"`
	Handle string `json:"handle"`
	Reason string `json:"reason"`
}

// BlockUser backs POST /creator/blocked-users {user_id|handle,
// reason?}: persists on creator_blocked_users (the chat gate reads
// it), answering the restricted entry.
func (h *Handler) BlockUser(w http.ResponseWriter, r *http.Request) {
	var req blockUserRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	ref := strings.TrimSpace(req.UserID)
	if ref == "" {
		ref = strings.TrimSpace(req.Handle)
	}
	if ref == "" {
		httputil.Error(w, http.StatusBadRequest, "user_id or handle is required")
		return
	}
	creatorID, _ := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	blockedID, handle, err := h.Creators.ResolveUserRef(r.Context(), ref)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "user not found")
		return
	}
	if blockedID == creatorID {
		httputil.Error(w, http.StatusBadRequest, "you cannot block yourself")
		return
	}
	reason := strings.TrimSpace(req.Reason)
	if len(reason) > 280 {
		reason = reason[:280]
	}
	if err := h.Creators.BlockUserWithReason(r.Context(), creatorID, blockedID, reason); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"blocked": true, "user_id": blockedID, "handle": handle, "reason": reason,
		"restricted_users": []map[string]interface{}{{
			"user_id": blockedID, "handle": handle, "reason": reason,
		}},
	})
}

type moderationKeywordsRequest struct {
	Keywords []string `json:"keywords"`
}

// SetModerationKeywords fully replaces the creator's blocked-keyword
// list (PUT semantics, matching the spec) and answers the persisted
// list, so the studio renders exactly what the chat gate enforces.
func (h *Handler) SetModerationKeywords(w http.ResponseWriter, r *http.Request) {
	var req moderationKeywordsRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}

	creatorID, _ := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if err := h.Creators.ReplaceModerationKeywords(r.Context(), creatorID, req.Keywords); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	keywords, err := h.Creators.ListModerationKeywords(r.Context(), creatorID)
	if err != nil {
		keywords = NormalizeKeywords(req.Keywords)
	}
	httputil.JSON(w, http.StatusOK, map[string][]string{"keywords": keywords})
}

type rotateStreamKeyResponse struct {
	StreamKey string `json:"stream_key"`
	Message   string `json:"message"`
}

// RotateStreamKey mints a fresh stream key for the creator, stores only
// its hash, and returns the raw key exactly once. Rotating immediately
// invalidates the old key — that's the point when a key has leaked.
func (h *Handler) RotateStreamKey(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	rawKey, err := security.RandomToken(32)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if err := h.Creators.SetStreamKeyHash(r.Context(), creatorID, security.HashToken(rawKey)); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	httputil.JSON(w, http.StatusOK, rotateStreamKeyResponse{
		StreamKey: rawKey,
		Message:   "copy this key now — it won't be shown again, and your old key no longer works",
	})
}
