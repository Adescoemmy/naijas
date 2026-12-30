package admin

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/creator"
	"naija-stream-auth/internal/event"
	"naija-stream-auth/internal/gift"
	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/liveroom"
	"naija-stream-auth/internal/mailer"
	"naija-stream-auth/internal/media"
	"naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/otp"
	"naija-stream-auth/internal/payment"
	"naija-stream-auth/internal/report"
	"naija-stream-auth/internal/security"
	"naija-stream-auth/internal/subscription"
	"naija-stream-auth/internal/token"
	"naija-stream-auth/internal/upload"
	"naija-stream-auth/internal/user"
	"naija-stream-auth/internal/ws"
)

// Only these roles may ever reach admin endpoints — matches the schema's
// own users.role CHECK constraint for non-viewer/creator roles.
var adminRoles = []string{"moderator", "finance_admin", "super_admin"}

func isAdminRole(role string) bool {
	for _, r := range adminRoles {
		if role == r {
			return true
		}
	}
	return false
}

type Handler struct {
	Users        *user.Repository
	Creators     *creator.Repository
	Rooms        *liveroom.Repository
	Transactions *payment.Repository
	// Gateway clients for refunds. Optional until main.go wires them —
	// a nil/unconfigured client makes RefundTransaction fail clearly
	// (502) instead of flipping the ledger without moving money.
	Paystack      *payment.PaystackClient
	Flutterwave   *payment.FlutterwaveClient
	Reports       *report.Repository
	Settings      *SettingsRepository
	Audit         *AuditRepository
	OTPs          *otp.Repository
	RefreshTokens *token.RefreshRepository
	JWT           *token.JWTManager
	Mailer        mailer.Mailer
	OTPTTL        time.Duration
	// Hub broadcasts stream.ended when an admin terminates a stream.
	// Optional — Broadcast is nil-safe.
	Hub *ws.Hub
	// Refresh-cookie settings, mirroring internal/auth (wired in main.go
	// from the same config) so admin login sets the same cookie.
	CookieSameSite string
	CookieSecure   bool
	// OTPMaxAttempts caps MFA code guesses (0 = 5, matching
	// OTP_MAX_ATTEMPTS). AdminRateLimit / AuthRateLimit are wired by
	// main.go; nil means no limiting (tests).
	OTPMaxAttempts int
	AdminRateLimit func(http.Handler) http.Handler
	AuthRateLimit  func(http.Handler) http.Handler
	// Extra list sources for the admin console tabs. Optional until
	// main.go wires them; nil answers an empty array, not a crash.
	Events        *event.Repository
	Media         *media.Repository
	Subscriptions *subscription.Repository
	// Gifts + Uploads back the admin gift catalog (list/upsert) and
	// gift-icon uploads. Optional until main.go wires them.
	Gifts   *gift.Repository
	Uploads *upload.Service
}

type adminLoginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	OTPCode  string `json:"otp_code"` // empty on step 1, present on step 2
}

// Login is the spec's mandatory-2FA admin login, as a two-step flow using
// the same endpoint: step 1 (email+password, no otp_code) verifies
// credentials and role, sends an MFA code, and responds {"mfa_required":true}.
// Step 2 (email+password+otp_code) re-verifies credentials AND the code,
// then issues tokens exactly like the regular login flow.
func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
	var req adminLoginRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}

	ctx := r.Context()
	const genericErr = "invalid email or password"

	u, err := h.Users.FindByEmail(ctx, req.Email)
	if err != nil || !isAdminRole(u.Role) {
		// Same timing as a wrong password: no account/role enumeration.
		security.VerifyDummyPassword(req.Password)
		httputil.Error(w, http.StatusUnauthorized, genericErr)
		return
	}
	match, err := security.VerifyPassword(req.Password, u.PasswordHash)
	if err != nil || !match {
		_ = h.Audit.LogRequest(ctx, u.ID, "admin.login_failed", "user", &u.ID,
			map[string]interface{}{"reason": "bad_password"})
		httputil.Error(w, http.StatusUnauthorized, genericErr)
		return
	}
	if u.IsSuspended() {
		httputil.Error(w, http.StatusForbidden, "this account has been suspended")
		return
	}

	if req.OTPCode == "" {
		// 60s resend cooldown, same as email verification: inside it
		// the previous code is still valid, so don't churn a new one
		// (or spam the admin inbox) on every login attempt.
		if latest, err := h.OTPs.FindLatestActive(ctx, u.ID, otp.PurposeAdminMFA); err == nil &&
			!latest.IsExpired() && time.Since(latest.CreatedAt) < 60*time.Second {
			httputil.JSON(w, http.StatusOK, map[string]bool{"mfa_required": true})
			return
		}
		rawCode, codeHash, err := otp.Generate()
		if err != nil {
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
		if _, err := h.OTPs.Create(ctx, u.ID, otp.PurposeAdminMFA, codeHash, h.OTPTTL); err != nil {
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
		_ = h.Mailer.SendOTPEmail(u.Email, rawCode, otp.PurposeAdminMFA)
		httputil.JSON(w, http.StatusOK, map[string]bool{"mfa_required": true})
		return
	}

	// Atomic expiry/attempt-lockout/single-use, same as auth OTPs.
	ok, err := h.OTPs.VerifyAndConsume(ctx, u.ID, otp.PurposeAdminMFA, req.OTPCode, h.OTPMaxAttempts)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if !ok {
		_ = h.Audit.LogRequest(ctx, u.ID, "admin.login_failed", "user", &u.ID,
			map[string]interface{}{"reason": "bad_mfa_code"})
		httputil.Error(w, http.StatusUnauthorized, "invalid or expired MFA code")
		return
	}

	// mfa=true: this token proved password + OTP. /admin/* requires the
	// claim, so a regular /auth/login token for this account is not enough.
	accessToken, err := h.JWT.GenerateAccessTokenWithMFA(u.ID, u.Role, true)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	rawRefresh, err := security.RandomToken(32)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	familyID := uuid.New()
	if err := h.RefreshTokens.CreateWithMFA(ctx, u.ID, familyID, security.HashToken(rawRefresh), nil, 24*time.Hour, true); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	_ = h.Audit.LogRequest(ctx, u.ID, "admin.login", "user", &u.ID, nil)

	// Same HttpOnly refresh cookie as regular auth login (24h here,
	// matching the admin refresh token's TTL), plus the body token.
	h.setAdminRefreshCookie(w, rawRefresh)
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"access_token":  accessToken,
		"refresh_token": rawRefresh,
		"user":          h.Users.PublicViewFor(ctx, u),
	})
}

type overviewResponse struct {
	TotalUsers            int `json:"total_users"`
	PendingCreatorReviews int `json:"pending_creator_reviews"`
	OpenModerationReports int `json:"open_moderation_reports"`
	// EngagementSeries is daily new-user signups for the last 30 days
	// (Africa/Lagos dates, oldest first, zeros included) — real counts
	// for the dashboard's Engagement overview chart, labelled as new
	// users in the frontend. Never sample/interpolated data.
	EngagementSeries []user.DailyCount `json:"engagement_series"`
}

func (h *Handler) Overview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	totalUsers, err := h.Users.CountAll(ctx)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	pending, err := h.Creators.ListPendingReview(ctx, 1000)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	reports, err := h.Reports.ListOpen(ctx, 1000)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	series, err := h.Users.DailySignups(ctx, 30)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, overviewResponse{
		TotalUsers:            totalUsers,
		PendingCreatorReviews: len(pending),
		OpenModerationReports: len(reports),
		EngagementSeries:      series,
	})
}

func (h *Handler) ListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := h.Users.ListPage(r.Context(), 100, 0)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	enriched := h.Users.PublicViewsFor(r.Context(), users)
	views := make([]adminUserView, 0, len(users))
	for i := range users {
		view, ok := enriched[users[i].ID]
		if !ok {
			view = users[i].ToPublicView()
		}
		views = append(views, adminUserView{
			PublicView:    view,
			Suspended:     users[i].IsSuspended(),
			SuspendedAt:   users[i].SuspendedAt,
			EmailVerified: users[i].IsEmailVerified(),
			CreatedAt:     users[i].CreatedAt,
		})
	}
	httputil.JSON(w, http.StatusOK, views)
}

type updateUserRequest struct {
	Role      *string `json:"role"`
	Suspended *bool   `json:"suspended"`
}

func (h *Handler) UpdateUser(w http.ResponseWriter, r *http.Request) {
	targetID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid user id")
		return
	}
	var req updateUserRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}

	ctx := r.Context()
	if req.Role != nil {
		switch *req.Role {
		case "viewer", "creator", "moderator", "finance_admin", "super_admin":
		default:
			httputil.Error(w, http.StatusBadRequest, "invalid role")
			return
		}
		if err := h.Users.UpdateRole(ctx, targetID, *req.Role); err != nil {
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
	}
	if req.Suspended != nil {
		if err := h.Users.SetSuspended(ctx, targetID, *req.Suspended); err != nil {
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
	}

	actorID, _ := ctx.Value(middleware.ContextKeyUserID).(uuid.UUID)
	_ = h.Audit.LogRequest(ctx, actorID, "admin.update_user", "user", &targetID, map[string]interface{}{"role": req.Role, "suspended": req.Suspended})

	httputil.Message(w, http.StatusOK, "user updated")
}

type reviewCreatorRequest struct {
	Decision        string  `json:"decision"` // "approve" or "reject"
	RejectionReason *string `json:"rejection_reason"`
}

func (h *Handler) ReviewCreator(w http.ResponseWriter, r *http.Request) {
	creatorID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid creator id")
		return
	}
	var req reviewCreatorRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}

	var status string
	switch req.Decision {
	case "approve":
		status = creator.KYCApproved
	case "reject":
		status = creator.KYCRejected
	default:
		httputil.Error(w, http.StatusBadRequest, "decision must be 'approve' or 'reject'")
		return
	}

	ctx := r.Context()
	if err := h.Creators.SetKYCStatus(ctx, creatorID, status, req.RejectionReason); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	actorID, _ := ctx.Value(middleware.ContextKeyUserID).(uuid.UUID)
	_ = h.Audit.LogRequest(ctx, actorID, "admin.review_creator", "user", &creatorID, map[string]interface{}{"decision": req.Decision})

	httputil.Message(w, http.StatusOK, "creator application reviewed")
}

func (h *Handler) TerminateStream(w http.ResponseWriter, r *http.Request) {
	roomID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid room id")
		return
	}
	ctx := r.Context()
	// Fetch before terminating so we know whose studio channel to notify.
	room, _ := h.Rooms.FindByID(ctx, roomID)
	if err := h.Rooms.Terminate(ctx, roomID); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	actorID, _ := ctx.Value(middleware.ContextKeyUserID).(uuid.UUID)
	_ = h.Audit.LogRequest(ctx, actorID, "admin.terminate_stream", "live_room", &roomID, nil)
	payload := map[string]interface{}{"room_id": roomID, "status": liveroom.StatusTerminated}
	h.Hub.Broadcast(ws.RoomChannel(roomID), "stream.ended", payload)
	if room != nil {
		h.Hub.Broadcast(ws.StudioChannel(room.CreatorID), "stream.ended", payload)
	}
	httputil.Message(w, http.StatusOK, "stream terminated")
}

func (h *Handler) ListModeration(w http.ResponseWriter, r *http.Request) {
	reports, err := h.Reports.ListOpen(r.Context(), 100)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if reports == nil {
		reports = []report.Report{}
	}
	httputil.JSON(w, http.StatusOK, reports)
}

type resolveModerationRequest struct {
	Resolution string `json:"resolution"` // "warned", "removed", or "dismissed"
	// BlockUser with resolution=removed also suspends + signs out the
	// responsible account ("Delete & Block User" in the console).
	BlockUser bool `json:"block_user"`
}

func (h *Handler) ResolveModeration(w http.ResponseWriter, r *http.Request) {
	reportID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid report id")
		return
	}
	var req resolveModerationRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Resolution != "warned" && req.Resolution != "removed" && req.Resolution != "dismissed" {
		httputil.Error(w, http.StatusBadRequest, "resolution must be warned, removed or dismissed")
		return
	}

	ctx := r.Context()
	actorID, _ := ctx.Value(middleware.ContextKeyUserID).(uuid.UUID)
	result, err := h.Reports.ResolveWithAction(ctx, reportID, actorID, req.Resolution, req.BlockUser)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	_ = h.Audit.LogRequest(ctx, actorID, "admin.resolve_moderation", "moderation_report", &reportID, map[string]interface{}{
		"resolution": req.Resolution, "block_user": req.BlockUser, "action_taken": result.ActionTaken,
	})
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"message":         "report resolved",
		"resolution":      result.Resolution,
		"target_type":     result.TargetType,
		"action_taken":    result.ActionTaken,
		"blocked_user_id": result.BlockedUser,
	})
}

// ExportTransactions returns transactions as JSON by default, or as a
// downloadable CSV file with ?format=csv (same query, different encoding).
func (h *Handler) ExportTransactions(w http.ResponseWriter, r *http.Request) {
	format := strings.ToLower(r.URL.Query().Get("format"))
	if format != "" && format != "json" && format != "csv" {
		httputil.Error(w, http.StatusBadRequest, "format must be json or csv")
		return
	}
	txs, err := h.Transactions.ListPage(r.Context(), 500, 0)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="transactions.csv"`)
		if err := writeTransactionsCSV(w, txs); err != nil {
			// Headers are already sent; nothing useful left to tell the client.
			return
		}
		return
	}
	if txs == nil {
		txs = []payment.Transaction{}
	}
	httputil.JSON(w, http.StatusOK, txs)
}

// writeTransactionsCSV is split out so the column shape is testable
// without a database or an HTTP server.
func writeTransactionsCSV(w io.Writer, txs []payment.Transaction) error {
	cw := csv.NewWriter(w)
	header := []string{"id", "tx_ref", "user_id", "guest_email", "gateway", "payment_method",
		"purpose", "target_id", "currency", "amount_minor", "fee_minor", "status",
		"expires_at", "created_at", "updated_at"}
	if err := cw.Write(header); err != nil {
		return err
	}
	for _, tx := range txs {
		userID, guestEmail, expiresAt := "", "", ""
		if tx.UserID != nil {
			userID = tx.UserID.String()
		}
		if tx.GuestEmail != nil {
			guestEmail = *tx.GuestEmail
		}
		if tx.ExpiresAt != nil {
			expiresAt = tx.ExpiresAt.UTC().Format(time.RFC3339)
		}
		row := []string{
			tx.ID.String(), tx.TxRef, userID, guestEmail, tx.Gateway, tx.PaymentMethod,
			tx.Purpose, tx.TargetID, tx.Currency,
			strconv.Itoa(tx.AmountMinor), strconv.Itoa(tx.FeeMinor), tx.Status,
			expiresAt, tx.CreatedAt.UTC().Format(time.RFC3339), tx.UpdatedAt.UTC().Format(time.RFC3339),
		}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

type refundRequest struct {
	// Optional; omitted/0 refunds the full amount.
	AmountMinor int `json:"amount_minor"`
}

// RefundTransaction refunds through the gateway FIRST and only then flips
// the ledger row — the old version flipped the row without moving money.
// A gateway failure is a 502 and leaves the transaction untouched, so the
// admin can safely retry.
func (h *Handler) RefundTransaction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, err := h.Transactions.FindByIDOrTxRef(ctx, chi.URLParam(r, "id"))
	if errors.Is(err, payment.ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "transaction not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if tx.Status != payment.StatusSucceeded {
		httputil.Error(w, http.StatusConflict, "only a succeeded transaction can be refunded")
		return
	}

	// Body is optional (empty = full refund), so decode leniently.
	var req refundRequest
	if raw, err := io.ReadAll(r.Body); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			httputil.Error(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	if req.AmountMinor < 0 || req.AmountMinor > tx.AmountMinor {
		httputil.Error(w, http.StatusBadRequest, "amount_minor must be between 0 and the transaction amount")
		return
	}

	switch tx.Gateway {
	case payment.GatewayPaystack:
		if !h.Paystack.Configured() {
			httputil.Error(w, http.StatusBadGateway, "paystack is not configured, refund not attempted")
			return
		}
		err = h.Paystack.Refund(tx.TxRef, req.AmountMinor)
	case payment.GatewayFlutterwave:
		if !h.Flutterwave.Configured() {
			httputil.Error(w, http.StatusBadGateway, "flutterwave is not configured, refund not attempted")
			return
		}
		err = h.Flutterwave.Refund(tx.TxRef, req.AmountMinor)
	default:
		httputil.Error(w, http.StatusBadGateway, "unknown gateway for this transaction, refund not attempted")
		return
	}
	if err != nil {
		// No ledger flip: from our side the money has not moved.
		httputil.Error(w, http.StatusBadGateway, "gateway refund failed, transaction left unchanged: "+err.Error())
		return
	}

	if err := h.Transactions.RefundTransaction(ctx, tx.TxRef); err != nil {
		// The gateway DID refund; say so loudly rather than hiding it,
		// because the ledger now disagrees with the gateway.
		httputil.Error(w, http.StatusInternalServerError, "gateway refund succeeded but updating the transaction failed — reconcile manually for tx_ref "+tx.TxRef)
		return
	}
	actorID, _ := ctx.Value(middleware.ContextKeyUserID).(uuid.UUID)
	_ = h.Audit.LogRequest(ctx, actorID, "admin.refund_transaction", "transaction", &tx.ID, map[string]interface{}{
		"tx_ref": tx.TxRef, "gateway": tx.Gateway, "amount_minor": req.AmountMinor,
	})
	httputil.Message(w, http.StatusOK, "refund submitted to "+tx.Gateway+" and transaction marked refunded")
}

func (h *Handler) GetSettings(w http.ResponseWriter, r *http.Request) {
	settings, err := h.Settings.GetAll(r.Context())
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	// Report live gateway switches (PAYSTACK_ENABLED / FLUTTERWAVE_ENABLED)
	// so the frontend/admin UI never offers a disabled gateway. These are
	// read-only here — change them in .env and restart.
	settings["paystack_enabled"] = json.RawMessage(strconv.FormatBool(h.Paystack.Enabled()))
	settings["flutterwave_enabled"] = json.RawMessage(strconv.FormatBool(h.Flutterwave.Enabled()))
	httputil.JSON(w, http.StatusOK, settings)
}

type updateSettingsRequest map[string]json.RawMessage

func (h *Handler) UpdateSettings(w http.ResponseWriter, r *http.Request) {
	var req updateSettingsRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}

	ctx := r.Context()
	actorID, _ := ctx.Value(middleware.ContextKeyUserID).(uuid.UUID)
	for key, value := range req {
		if err := h.Settings.Set(ctx, key, value, actorID); err != nil {
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
	}
	_ = h.Audit.LogRequest(ctx, actorID, "admin.update_settings", "platform_settings", nil, nil)
	httputil.Message(w, http.StatusOK, "settings updated")
}

// adminUserView is the admin console's user row: the public view plus the
// moderation fields (suspended above all) the console needs.
type adminUserView struct {
	user.PublicView
	Suspended     bool       `json:"suspended"`
	SuspendedAt   *time.Time `json:"suspended_at,omitempty"`
	EmailVerified bool       `json:"email_verified"`
	CreatedAt     time.Time  `json:"created_at"`
}

// setAdminRefreshCookie mirrors internal/auth's refresh cookie exactly
// (name, /api/v1/auth path so /auth/refresh receives it, HttpOnly,
// SameSite/Secure from config) with the admin session's 24h lifetime.
func (h *Handler) setAdminRefreshCookie(w http.ResponseWriter, rawRefresh string) {
	sameSite := http.SameSiteLaxMode
	switch strings.ToLower(strings.TrimSpace(h.CookieSameSite)) {
	case "strict":
		sameSite = http.SameSiteStrictMode
	case "none":
		sameSite = http.SameSiteNoneMode
	}
	secure := h.CookieSecure || sameSite == http.SameSiteNoneMode
	http.SetCookie(w, &http.Cookie{
		Name:     "refresh_token",
		Value:    rawRefresh,
		Path:     "/api/v1/auth",
		HttpOnly: true,
		Secure:   secure,
		SameSite: sameSite,
		MaxAge:   int((24 * time.Hour) / time.Second),
		Expires:  time.Now().Add(24 * time.Hour),
	})
}
