package auth

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/google/uuid"

	"naija-stream-auth/internal/audit"
	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/mailer"
	"naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/otp"
	"naija-stream-auth/internal/security"
	"naija-stream-auth/internal/token"
	"naija-stream-auth/internal/upload"
	"naija-stream-auth/internal/user"
)

var handleRegex = regexp.MustCompile(`^[a-zA-Z0-9_]{3,20}$`)
var emailRegex = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)

// Handler bundles everything the auth endpoints need. Build one of these in
// main.go and register its methods as routes (see routes.go).
type Handler struct {
	Users         *user.Repository
	OTPs          *otp.Repository
	RefreshTokens *token.RefreshRepository
	JWT           *token.JWTManager
	Mailer        mailer.Mailer

	OTPTTL          time.Duration
	OTPMaxAttempts  int
	RefreshTokenTTL time.Duration

	// Google OAuth (see oauth.go). Empty GoogleClientID disables the
	// endpoint with 501 OAUTH_NOT_CONFIGURED.
	OAuth              *OAuthRepository
	GoogleClientID     string
	GoogleClientSecret string
	GoogleRedirectURL  string
	GoogleHTTPClient   *http.Client // optional; nil uses a 10s-timeout default

	// Refresh-token cookie + frontend links. CookieSameSite is the raw
	// config string ("Lax" | "Strict" | "None"); see cookie.go.
	CookieSameSite  string
	CookieSecure    bool
	FrontendBaseURL string

	// Audit writes login/reset events to audit_logs (best-effort, nil
	// disables). PasswordMinLength is PASSWORD_MIN_LENGTH (0 = 10);
	// it applies to register/reset only, never to login.
	Audit             *audit.Repository
	PasswordMinLength int
	// AuthRateLimit, when set, wraps the credential endpoints
	// (register/verify/resend/login/forgot/reset/oauth) — see routes.go.
	AuthRateLimit func(http.Handler) http.Handler
	// Uploads verifies avatar/banner image attaches on PATCH /me:
	// the client uploads via POST /uploads/presign+confirm, then
	// sends the object_key (avatar_object_key / banner_object_key,
	// or as avatar_url/banner_url). Nil/unconfigured: image changes
	// answer 501 STORAGE_NOT_CONFIGURED, other fields still save.
	Uploads *upload.Service
}

// auditLog records an auth event without ever failing the request:
// an audit-table problem must not lock anyone out of logging in.
func (h *Handler) auditLog(ctx context.Context, userID uuid.UUID, action string, metadata map[string]interface{}) {
	if h.Audit == nil {
		return
	}
	if err := h.Audit.LogRequest(ctx, userID, action, "user", &userID, metadata); err != nil {
		log.Printf("audit: %s for user %s failed: %v", action, userID, err)
	}
}

// ---------- Request/response shapes ----------

type registerRequest struct {
	FullName string `json:"full_name"`
	Handle   string `json:"handle"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

type verifyEmailRequest struct {
	Email string `json:"email"`
	Code  string `json:"otp_code"`
	// RememberMe carries the "Keep me signed in" choice made on the
	// sign-up/sign-in screen; absent means persistent (see cookie.go).
	RememberMe *bool `json:"remember_me"`
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	// OTPCode is the email second-factor code, sent on the retry after
	// a {mfa_required: true} response (accounts with 2FA enabled).
	OTPCode string `json:"otp_code"`
	// RememberMe is the "Keep me signed in" checkbox: false issues a
	// browser-session refresh cookie, true/absent a persistent one.
	RememberMe *bool `json:"remember_me"`
}

// loginSecondFactor decides the 2FA step once the password has
// checked out: no step, send a code and ask for it, or verify the
// submitted code.
type secondFactorStep int

const (
	secondFactorNone secondFactorStep = iota
	secondFactorSendCode
	secondFactorVerifyCode
)

func loginSecondFactor(enabled bool, submittedCode string) secondFactorStep {
	if !enabled {
		return secondFactorNone
	}
	if submittedCode == "" {
		return secondFactorSendCode
	}
	return secondFactorVerifyCode
}

type forgotPasswordRequest struct {
	Email string `json:"email"`
}

type resetPasswordRequest struct {
	Email       string `json:"email"`
	Code        string `json:"otp_code"`
	NewPassword string `json:"new_password"`
}

type refreshRequest struct {
	RefreshToken string `json:"refresh_token"`
	// RememberMe lets the frontend restate its stored persistence
	// choice; the companion cookie still wins when present.
	RememberMe *bool `json:"remember_me"`
}

type authTokens struct {
	AccessToken  string          `json:"access_token"`
	RefreshToken string          `json:"refresh_token"`
	User         user.PublicView `json:"user"`
	// rememberMe decides persistent vs browser-session refresh cookie
	// in respondWithTokens; never serialised.
	rememberMe bool
}

// ---------- 1. Register ----------

func (h *Handler) Register(w http.ResponseWriter, r *http.Request) {
	var req registerRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if !emailRegex.MatchString(req.Email) {
		httputil.Error(w, http.StatusBadRequest, "please provide a valid email address")
		return
	}
	if !handleRegex.MatchString(req.Handle) {
		httputil.Error(w, http.StatusBadRequest, "handle must be 3-20 characters: letters, numbers or underscores only")
		return
	}
	if err := security.ValidatePassword(req.Password, h.PasswordMinLength, req.Email, req.Handle); err != nil {
		httputil.ErrorCode(w, http.StatusBadRequest, "WEAK_PASSWORD", err.Error())
		return
	}
	if req.FullName == "" {
		httputil.Error(w, http.StatusBadRequest, "full_name is required")
		return
	}

	ctx := r.Context()

	emailTaken, handleTaken, err := h.Users.ExistsByEmailOrHandle(ctx, req.Email, req.Handle)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if emailTaken {
		// The 409 already reveals the email is registered, so pointing an
		// unverified owner at re-verification leaks nothing new. Send them
		// a fresh code (rate-limited) instead of a dead end.
		if existing, err := h.Users.FindByEmail(ctx, req.Email); err == nil && !existing.IsEmailVerified() && !existing.IsSuspended() {
			h.respondEmailNotVerified(w, ctx, existing, http.StatusConflict)
			return
		}
		httputil.Error(w, http.StatusConflict, "that email is already registered")
		return
	}
	if handleTaken {
		httputil.Error(w, http.StatusConflict, "that handle is already taken")
		return
	}

	passwordHash, err := security.HashPassword(req.Password)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	newUser, err := h.Users.Create(ctx, req.Email, passwordHash, req.FullName, req.Handle)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	h.auditLog(ctx, newUser.ID, "auth.register", nil)
	if err := h.issueAndSendOTP(ctx, newUser.ID, newUser.Email, otp.PurposeEmailVerify); err != nil {
		// The account was created; don't fail the whole request over the email —
		// log it server-side and let the user request a resend if needed.
		httputil.JSON(w, http.StatusCreated, map[string]string{
			"message": "account created, but we couldn't send the verification email — please request a new code",
		})
		return
	}

	httputil.Message(w, http.StatusCreated, "account created — check your email for a verification code")
}

// ---------- 2. Verify email ----------

func (h *Handler) VerifyEmail(w http.ResponseWriter, r *http.Request) {
	var req verifyEmailRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}

	ctx := r.Context()

	u, err := h.Users.FindByEmail(ctx, req.Email)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid email or code")
		return
	}

	ok, err := h.checkAndConsumeOTP(ctx, u.ID, otp.PurposeEmailVerify, req.Code)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if !ok {
		httputil.Error(w, http.StatusBadRequest, "invalid or expired code")
		return
	}

	if err := h.Users.SetEmailVerified(ctx, u.ID); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	// Verified — log them straight in so they don't need a second step.
	tokens, err := h.issueSession(ctx, u, nil, rememberMeChoice(req.RememberMe))
	if err != nil {
		httputil.Message(w, http.StatusOK, "email verified — please log in")
		return
	}
	h.respondWithTokens(w, r, http.StatusOK, tokens)
}

// ---------- 3. Login ----------

func (h *Handler) Login(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}

	ctx := r.Context()
	const genericErr = "invalid email or password"

	u, err := h.Users.FindByEmail(ctx, req.Email)
	if err != nil {
		// Burn one Argon2 verify so unknown-email and wrong-password
		// take the same time (no account enumeration by timing). No
		// audit row: audit_logs.actor_id must reference a real user.
		security.VerifyDummyPassword(req.Password)
		httputil.Error(w, http.StatusUnauthorized, genericErr)
		return
	}

	if u.IsSuspended() {
		h.auditLog(ctx, u.ID, "auth.login_failed", map[string]interface{}{"reason": "suspended"})
		httputil.Error(w, http.StatusForbidden, "this account has been suspended")
		return
	}

	match, err := security.VerifyPassword(req.Password, u.PasswordHash)
	if err != nil || !match {
		h.auditLog(ctx, u.ID, "auth.login_failed", map[string]interface{}{"reason": "bad_password"})
		httputil.Error(w, http.StatusUnauthorized, genericErr)
		return
	}

	if !u.IsEmailVerified() {
		// Password was correct, so this is the account owner: send a fresh
		// verification code (rate-limited) and point the frontend at the
		// verify screen instead of leaving them stuck.
		h.respondEmailNotVerified(w, ctx, u, http.StatusForbidden)
		return
	}

	// Email-code second factor (users.twofa_enabled, migrations/005).
	// Same shape as admin login: first call emails a code and answers
	// {mfa_required: true} with no tokens; the retry carries otp_code.
	switch loginSecondFactor(h.Users.TwoFactorEnabled(ctx, u.ID), req.OTPCode) {
	case secondFactorSendCode:
		sent, err := h.maybeSendOTP(ctx, u, otp.PurposeLogin2FA)
		message := "we've sent a sign-in code to your email"
		switch {
		case err != nil:
			message = "we couldn't send a sign-in code — please try again in a minute"
		case !sent:
			message = "a sign-in code was sent recently — please check your email"
		}
		httputil.JSON(w, http.StatusOK, map[string]interface{}{
			"mfa_required": true,
			"message":      message,
		})
		return
	case secondFactorVerifyCode:
		ok, err := h.checkAndConsumeOTP(ctx, u.ID, otp.PurposeLogin2FA, req.OTPCode)
		if err != nil || !ok {
			h.auditLog(ctx, u.ID, "auth.login_failed", map[string]interface{}{"reason": "bad_2fa_code"})
			httputil.ErrorCode(w, http.StatusUnauthorized, "TWO_FACTOR_INVALID", "that sign-in code is incorrect or has expired")
			return
		}
	}

	h.auditLog(ctx, u.ID, "auth.login", nil)
	deviceInfo := r.UserAgent()
	tokens, err := h.issueSession(ctx, u, &deviceInfo, rememberMeChoice(req.RememberMe))
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	h.respondWithTokens(w, r, http.StatusOK, tokens)
}

// ---------- Refresh ----------

// Refresh rotates a refresh token: the presented token is revoked and a new
// one is issued in the same family. If a token that's already revoked is
// presented again, the whole family is revoked — that pattern means theft.
func (h *Handler) Refresh(w http.ResponseWriter, r *http.Request) {
	var req refreshRequest
	// Body is optional now: browser clients send the HttpOnly cookie and
	// no body at all, so a decode failure is only fatal if there is no
	// cookie token to fall back on either.
	if err := httputil.Decode(r, &req); err != nil && refreshTokenFromCookie(r) == "" {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.RefreshToken == "" {
		req.RefreshToken = refreshTokenFromCookie(r)
	}
	if req.RefreshToken == "" {
		httputil.Error(w, http.StatusUnauthorized, "invalid refresh token")
		return
	}

	ctx := r.Context()
	tokenHash := security.HashToken(req.RefreshToken)

	existing, err := h.RefreshTokens.FindByHash(ctx, tokenHash)
	if err != nil {
		h.clearRefreshCookieFor(w, r)
		httputil.Error(w, http.StatusUnauthorized, "invalid refresh token")
		return
	}

	switch classifyRefresh(existing, time.Now()) {
	case refreshReuse:
		// Reuse of a revoked token — treat as compromised and kill the whole family.
		_ = h.RefreshTokens.RevokeFamily(ctx, existing.FamilyID)
		h.auditLog(ctx, existing.UserID, "auth.refresh_reuse_detected", nil)
		h.clearRefreshCookieFor(w, r)
		httputil.Error(w, http.StatusUnauthorized, "session invalidated, please log in again")
		return
	case refreshExpired:
		h.clearRefreshCookieFor(w, r)
		httputil.Error(w, http.StatusUnauthorized, "refresh token expired, please log in again")
		return
	}

	u, err := h.Users.FindByID(ctx, existing.UserID)
	if err != nil {
		httputil.Error(w, http.StatusUnauthorized, "invalid refresh token")
		return
	}
	if u.IsSuspended() {
		// Suspension must end live sessions too, not just block login.
		_ = h.RefreshTokens.RevokeFamily(ctx, existing.FamilyID)
		h.clearRefreshCookieFor(w, r)
		httputil.Error(w, http.StatusForbidden, "this account has been suspended")
		return
	}

	// Rotate: atomically claim the old token, then issue a new one in
	// the same family. Losing the claim means the token was presented
	// twice at once — indistinguishable from replay, so the family dies.
	claimed, err := h.RefreshTokens.RevokeIfActive(ctx, existing.ID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if !claimed {
		_ = h.RefreshTokens.RevokeFamily(ctx, existing.FamilyID)
		h.auditLog(ctx, existing.UserID, "auth.refresh_reuse_detected", map[string]interface{}{"reason": "concurrent_use"})
		h.clearRefreshCookieFor(w, r)
		httputil.Error(w, http.StatusUnauthorized, "session invalidated, please log in again")
		return
	}

	// An admin session (mfa refresh token) keeps its mfa claim across
	// rotation; a regular session never gains one here.
	accessToken, err := h.JWT.GenerateAccessTokenWithMFA(u.ID, u.Role, existing.MFA)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	rawRefresh, err := security.RandomToken(32)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if err := h.RefreshTokens.CreateWithMFA(ctx, u.ID, existing.FamilyID, security.HashToken(rawRefresh), existing.DeviceInfo, h.RefreshTokenTTL, existing.MFA); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	h.respondWithTokens(w, r, http.StatusOK, &authTokens{
		AccessToken:  accessToken,
		RefreshToken: rawRefresh,
		User:         h.Users.PublicViewFor(ctx, u),
		// Rotation keeps the original "Keep me signed in" choice.
		rememberMe: rememberMeForRefresh(r, req.RememberMe),
	})
}

// refreshVerdict is what a presented refresh token means. Split out
// as a pure function so the reuse/expiry rules are unit-testable
// without a database.
type refreshVerdict int

const (
	refreshOK    refreshVerdict = iota
	refreshReuse                // already revoked: replay, kill the family
	refreshExpired
)

func classifyRefresh(t *token.RefreshToken, now time.Time) refreshVerdict {
	if t.IsRevoked() {
		return refreshReuse
	}
	if now.After(t.ExpiresAt) {
		return refreshExpired
	}
	return refreshOK
}

// ---------- 4. Forgot password ----------

func (h *Handler) ForgotPassword(w http.ResponseWriter, r *http.Request) {
	var req forgotPasswordRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}

	ctx := r.Context()
	const genericMsg = "if that email exists, we've sent a password reset code"

	u, err := h.Users.FindByEmail(ctx, req.Email)
	if err == nil {
		// Only send the email if the account actually exists — the response
		// to the client is identical either way, so this never leaks it.
		// Cooldown applies too: repeated requests inside a minute keep
		// the still-valid code instead of spamming the inbox.
		_, _ = h.maybeSendOTP(ctx, u, otp.PurposePasswordReset)
	}

	httputil.Message(w, http.StatusOK, genericMsg)
}

// ---------- 5. Reset password ----------

func (h *Handler) ResetPassword(w http.ResponseWriter, r *http.Request) {
	var req resetPasswordRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := security.ValidatePassword(req.NewPassword, h.PasswordMinLength, req.Email, ""); err != nil {
		httputil.ErrorCode(w, http.StatusBadRequest, "WEAK_PASSWORD", err.Error())
		return
	}

	ctx := r.Context()

	u, err := h.Users.FindByEmail(ctx, req.Email)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid email or code")
		return
	}

	ok, err := h.checkAndConsumeOTP(ctx, u.ID, otp.PurposePasswordReset, req.Code)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if !ok {
		httputil.Error(w, http.StatusBadRequest, "invalid or expired code")
		return
	}

	newHash, err := security.HashPassword(req.NewPassword)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if err := h.Users.UpdatePasswordHash(ctx, u.ID, newHash); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	// Password changed — kill every existing session.
	_ = h.RefreshTokens.RevokeAllForUser(ctx, u.ID)
	h.auditLog(ctx, u.ID, "auth.password_reset", nil)

	httputil.Message(w, http.StatusOK, "password updated — please log in again")
}

// ---------- Logout ----------

type logoutRequest struct {
	RefreshToken string `json:"refresh_token"`
}

// Logout revokes only the single session (refresh token) presented — not
// the whole family, since that would log the user out of every device,
// which isn't what "logout" means here (that's what reset-password is for).
func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) {
	var req logoutRequest
	// Same cookie fallback as Refresh: body may be empty for browsers.
	if err := httputil.Decode(r, &req); err != nil && refreshTokenFromCookie(r) == "" {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.RefreshToken == "" {
		req.RefreshToken = refreshTokenFromCookie(r)
	}

	ctx := r.Context()
	if req.RefreshToken != "" {
		tokenHash := security.HashToken(req.RefreshToken)
		existing, err := h.RefreshTokens.FindByHash(ctx, tokenHash)
		if err == nil {
			_ = h.RefreshTokens.Revoke(ctx, existing.ID)
		}
	}
	// Always respond success — an already-invalid token is still "logged out".
	h.clearRefreshCookieFor(w, r)
	httputil.Message(w, http.StatusOK, "logged out")
}

// ---------- Profile ----------

// GetMe returns the caller's own profile.
func (h *Handler) GetMe(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	u, err := h.Users.FindByID(r.Context(), userID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "user not found")
		return
	}

	httputil.JSON(w, http.StatusOK, h.Users.PublicViewFor(r.Context(), u))
}

type updateMeRequest struct {
	FullName *string `json:"full_name"`
	// AvatarURL/BannerURL accept the caller's own uploaded image
	// (object key or its display URL); AvatarObjectKey/
	// BannerObjectKey are the explicit spellings. External or dead
	// URLs are rejected — see upload.Service.ImageField.
	AvatarURL         *string `json:"avatar_url"`
	AvatarObjectKey   *string `json:"avatar_object_key"`
	PreferredCurrency *string `json:"preferred_currency"`
	PlaybackQuality   *string `json:"playback_quality"`
	// Handle is users.handle (unique); Bio/BannerURL/Location persist
	// on users since migrations/005 (bio/banner also sync to
	// creator_profiles for creators).
	Handle          *string `json:"handle"`
	Bio             *string `json:"bio"`
	BannerURL       *string `json:"banner_url"`
	BannerObjectKey *string `json:"banner_object_key"`
	Location        *string `json:"location"`
}

// UpdateMe applies a partial update to the caller's own profile.
func (h *Handler) UpdateMe(w http.ResponseWriter, r *http.Request) {
	var req updateMeRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}

	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	if req.PreferredCurrency != nil {
		c := *req.PreferredCurrency
		if c != "NGN" && c != "USD" && c != "GBP" {
			httputil.Error(w, http.StatusBadRequest, "preferred_currency must be NGN, USD or GBP")
			return
		}
	}

	if req.Handle != nil && !handleRegex.MatchString(*req.Handle) {
		httputil.Error(w, http.StatusBadRequest, "handle must be 3-20 characters: letters, numbers or underscores only")
		return
	}

	// Image attaches: resolve avatar/banner to verified own-upload
	// object keys (stored canonically) before saving. Echoing the
	// current display URL back is a no-op, so a name-only save from
	// a form that round-trips the whole profile still works.
	avatarRef := req.AvatarURL
	if req.AvatarObjectKey != nil {
		avatarRef = req.AvatarObjectKey
	}
	bannerRef := req.BannerURL
	if req.BannerObjectKey != nil {
		bannerRef = req.BannerObjectKey
	}
	if avatarRef != nil || bannerRef != nil {
		if h.Uploads == nil {
			httputil.ErrorCode(w, http.StatusNotImplemented, "STORAGE_NOT_CONFIGURED",
				"uploads are not configured yet — storage credentials are missing")
			return
		}
		current, err := h.Users.FindByID(r.Context(), userID)
		if err != nil {
			httputil.Error(w, http.StatusNotFound, "user not found")
			return
		}
		currentView := h.Users.PublicViewFor(r.Context(), current)
		avatar, err := h.Uploads.ImageField(r.Context(), userID, avatarRef, currentView.AvatarURL)
		if err != nil {
			upload.WriteError(w, err)
			return
		}
		req.AvatarURL = avatar
		banner, err := h.Uploads.ImageField(r.Context(), userID, bannerRef, currentView.BannerURL)
		if err != nil {
			upload.WriteError(w, err)
			return
		}
		req.BannerURL = banner
	}

	updated, err := h.Users.UpdateProfile(r.Context(), userID, req.FullName, req.AvatarURL, req.PreferredCurrency, req.PlaybackQuality, req.Handle, req.Bio, req.BannerURL, req.Location)
	if errors.Is(err, user.ErrHandleTaken) {
		httputil.Error(w, http.StatusConflict, "that handle is already taken")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	httputil.JSON(w, http.StatusOK, h.Users.PublicViewFor(r.Context(), updated))
}

// ---------- shared helpers ----------

// verificationResendCooldown is the minimum gap between verification
// emails for one account, so repeated login/register/resend attempts
// cannot spam the inbox (or burn the mail provider quota).
const verificationResendCooldown = 60 * time.Second

// shouldSendVerificationOTP decides whether a fresh code may go out:
// yes when there is no active code, the active code expired, or the
// last one was created at least the cooldown ago. A code created
// inside the cooldown is still valid, so the user just uses that one
// (the raw code is never stored, so it cannot be re-sent as-is).
func shouldSendVerificationOTP(latest *otp.Code, now time.Time) bool {
	if latest == nil || latest.IsConsumed() {
		return true
	}
	if now.After(latest.ExpiresAt) {
		return true
	}
	return now.Sub(latest.CreatedAt) >= verificationResendCooldown
}

// maybeSendVerificationOTP sends a fresh verification code unless one
// was sent inside the cooldown. sent=false with err=nil means the
// recent code is still the one to use.
func (h *Handler) maybeSendVerificationOTP(ctx context.Context, u *user.User) (sent bool, err error) {
	return h.maybeSendOTP(ctx, u, otp.PurposeEmailVerify)
}

// maybeSendOTP is maybeSendVerificationOTP for any purpose — the same
// inbox-spam cooldown guards password-reset codes.
func (h *Handler) maybeSendOTP(ctx context.Context, u *user.User, purpose string) (sent bool, err error) {
	latest, err := h.OTPs.FindLatestActive(ctx, u.ID, purpose)
	if err != nil && !errors.Is(err, otp.ErrNotFound) {
		// A lookup failure should not block the code: fall through and
		// try to send, the send path logs its own outcome.
		log.Printf("auth: otp lookup failed purpose=%s err=%v", purpose, err)
		latest = nil
	}
	if !shouldSendVerificationOTP(latest, time.Now()) {
		return false, nil
	}
	if err := h.issueAndSendOTP(ctx, u.ID, u.Email, purpose); err != nil {
		return false, err
	}
	return true, nil
}

// respondEmailNotVerified is the shared exit for "right account, email
// not verified yet" (login 403, register-existing 409): it sends a
// fresh code when the cooldown allows and returns the machine code
// EMAIL_NOT_VERIFIED plus the verify screen URL for the frontend.
func (h *Handler) respondEmailNotVerified(w http.ResponseWriter, ctx context.Context, u *user.User, status int) {
	sent, err := h.maybeSendVerificationOTP(ctx, u)
	message := "please verify your email before logging in — we've sent a new code to your email"
	switch {
	case err != nil:
		message = "please verify your email before logging in — we couldn't send a new code, please use resend on the verification screen"
	case !sent:
		message = "please verify your email before logging in — a code was sent recently, please check your email"
	}
	actionURL := "/verify-email?email=" + url.QueryEscape(u.Email)
	httputil.ErrorCodeWithAction(w, status, "EMAIL_NOT_VERIFIED", message, actionURL)
}

func (h *Handler) issueAndSendOTP(ctx context.Context, userID uuid.UUID, email, purpose string) error {
	rawCode, codeHash, err := otp.Generate()
	if err != nil {
		log.Printf("otp issue FAILED purpose=%s err=%v", purpose, err)
		return err
	}
	if _, err := h.OTPs.Create(ctx, userID, purpose, codeHash, h.OTPTTL); err != nil {
		log.Printf("otp issue FAILED purpose=%s err=%v", purpose, err)
		return err
	}
	// Send success/failure is logged by the mailer itself; callers keep
	// returning generic responses so account existence never leaks.
	return h.Mailer.SendOTPEmail(email, rawCode, purpose)
}

// checkAndConsumeOTP validates a submitted code against the live OTP
// for this user+purpose. Expiry, attempt lockout and single-use are
// enforced atomically in the repository (see otp.VerifyAndConsume) —
// the old read-check-write here let parallel guesses race past the
// attempt cap.
func (h *Handler) checkAndConsumeOTP(ctx context.Context, userID uuid.UUID, purpose, submittedCode string) (bool, error) {
	return h.OTPs.VerifyAndConsume(ctx, userID, purpose, submittedCode, h.OTPMaxAttempts)
}

// issueSession creates a brand-new login session: new family_id, access
// token, and refresh token. remember carries the "Keep me signed in"
// choice through to the refresh cookie (see cookie.go).
func (h *Handler) issueSession(ctx context.Context, u *user.User, deviceInfo *string, remember bool) (*authTokens, error) {
	accessToken, err := h.JWT.GenerateAccessToken(u.ID, u.Role)
	if err != nil {
		return nil, err
	}

	rawRefresh, err := security.RandomToken(32)
	if err != nil {
		return nil, err
	}

	familyID := uuid.New()
	if err := h.RefreshTokens.Create(ctx, u.ID, familyID, security.HashToken(rawRefresh), deviceInfo, h.RefreshTokenTTL); err != nil {
		return nil, err
	}

	return &authTokens{
		AccessToken:  accessToken,
		RefreshToken: rawRefresh,
		User:         h.Users.PublicViewFor(ctx, u),
		rememberMe:   remember,
	}, nil
}

// respondWithTokens is the one exit door for every session-issuing
// endpoint (login, verify-email, Google OAuth, refresh): it sets the
// HttpOnly refresh cookie AND keeps refresh_token in the JSON body, so
// browser and non-browser clients both keep working.
func (h *Handler) respondWithTokens(w http.ResponseWriter, r *http.Request, status int, tokens *authTokens) {
	h.setRefreshCookieFor(w, r, tokens.RefreshToken, tokens.rememberMe)
	httputil.JSON(w, status, tokens)
}

type resendVerificationRequest struct {
	Email string `json:"email"`
}

// ResendVerification re-sends the email-verification OTP. The response is
// deliberately generic — identical whether the email is unknown, already
// verified, or a fresh code was just sent — so it cannot be used to probe
// which addresses have accounts (same pattern as ForgotPassword).
func (h *Handler) ResendVerification(w http.ResponseWriter, r *http.Request) {
	var req resendVerificationRequest
	// A malformed body gets the same generic answer, not a distinguishing 400.
	_ = httputil.Decode(r, &req)

	const genericMsg = "if that email needs verification, we've sent a new code"
	if req.Email != "" {
		ctx := r.Context()
		if u, err := h.Users.FindByEmail(ctx, req.Email); err == nil && !u.IsEmailVerified() && !u.IsSuspended() {
			_, _ = h.maybeSendVerificationOTP(ctx, u)
		}
	}
	httputil.Message(w, http.StatusOK, genericMsg)
}
