package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/security"
	"naija-stream-auth/internal/user"
)

// Account self-service endpoints behind RequireAuth: change password,
// 2FA toggle, preferences, sessions, data export, download removal.
// Sessions mount under /auth/* (see routes.go) so the HttpOnly refresh
// cookie — scoped to /api/v1/auth — is sent and the current device can
// be identified without exposing the raw refresh token to JS.

func callerID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
	}
	return userID, ok
}

// currentFamily resolves the caller's refresh-cookie session family,
// uuid.Nil when the cookie is absent/unknown (e.g. access-token-only
// API clients) — sessions then simply have no "current" marker.
func (h *Handler) currentFamily(r *http.Request) uuid.UUID {
	raw := refreshTokenFromCookie(r)
	if raw == "" {
		return uuid.Nil
	}
	existing, err := h.RefreshTokens.FindByHash(r.Context(), security.HashToken(raw))
	if err != nil {
		return uuid.Nil
	}
	return existing.FamilyID
}

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// ChangePassword verifies the current password, applies the same
// policy as register/reset, and signs out every other device. The
// current session stays signed in.
func (h *Handler) ChangePassword(w http.ResponseWriter, r *http.Request) {
	var req changePasswordRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	userID, ok := callerID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	u, err := h.Users.FindByID(ctx, userID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "user not found")
		return
	}
	if u.PasswordHash == "" {
		httputil.ErrorCode(w, http.StatusBadRequest, "OAUTH_ONLY_ACCOUNT",
			"this account signs in with Google and has no password yet — use Forgot password to set one by email code")
		return
	}
	match, err := security.VerifyPassword(req.CurrentPassword, u.PasswordHash)
	if err != nil || !match {
		httputil.Error(w, http.StatusUnauthorized, "current password is incorrect")
		return
	}
	if err := security.ValidatePassword(req.NewPassword, h.PasswordMinLength, u.Email, u.Handle); err != nil {
		httputil.ErrorCode(w, http.StatusBadRequest, "WEAK_PASSWORD", err.Error())
		return
	}
	hash, err := security.HashPassword(req.NewPassword)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if err := h.Users.UpdatePasswordHash(ctx, userID, hash); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	// Other devices must re-login with the new password. When the
	// current family is unknown every session is revoked, including
	// this one — the safe direction after a password change.
	_ = h.RefreshTokens.RevokeOtherSessions(ctx, userID, h.currentFamily(r))
	h.auditLog(ctx, userID, "auth.password_changed", nil)
	httputil.Message(w, http.StatusOK, "password updated — other devices have been signed out")
}

type setTwoFactorRequest struct {
	Enabled bool `json:"enabled"`
	// Password confirms the toggle: turning 2FA off (or on, to lock
	// the owner out) must not be possible with a stolen access token
	// alone. OAuth-only accounts confirm with an emailed code instead
	// via otp_code after requesting one through login.
	Password string `json:"password"`
}

// SetTwoFactor toggles the email-code second login step.
func (h *Handler) SetTwoFactor(w http.ResponseWriter, r *http.Request) {
	var req setTwoFactorRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	userID, ok := callerID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	u, err := h.Users.FindByID(ctx, userID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "user not found")
		return
	}
	if u.PasswordHash != "" {
		match, err := security.VerifyPassword(req.Password, u.PasswordHash)
		if err != nil || !match {
			httputil.Error(w, http.StatusUnauthorized, "enter your password to change two-factor authentication")
			return
		}
	}
	if err := h.Users.SetTwoFactor(ctx, userID, req.Enabled); err != nil {
		if errors.Is(err, user.ErrMigration005) {
			httputil.ErrorCode(w, http.StatusNotImplemented, "MIGRATION_REQUIRED",
				"two-factor authentication needs migrations/005_gaps.sql to be run on the database first")
			return
		}
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	h.auditLog(ctx, userID, "auth.twofa_changed", map[string]interface{}{"enabled": req.Enabled})
	httputil.JSON(w, http.StatusOK, map[string]bool{"enabled": req.Enabled})
}

// preferenceKeys is the allowlist for PATCH /me/preferences — the
// toggles the profile screen actually shows. Unknown keys are a 400
// so a typo cannot silently store junk.
var preferenceKeys = map[string]bool{
	"download_over_wifi_only": true,
	"autoplay_next":           true,
	"email_notifications":     true,
	"push_notifications":      true,
	"event_reminders":         true,
	// Privacy Controls (profile settings): activity / badges / DMs.
	"show_activity":         true,
	"show_gift_badges":      true,
	"allow_direct_messages": true,
	// Notification Preferences (profile settings).
	"new_release_notifications": true,
	"wallet_receipts":           true,
	"weekly_digest":             true,
	// Playback & Downloads (profile settings).
	"always_show_captions": true,
}

// stringPreferenceKeys are non-boolean preferences stored in the same
// users.preferences JSONB: phone / account type from Profile & Bio,
// and the last subscription billing email.
var stringPreferenceKeys = map[string]bool{
	"phone_number":  true,
	"account_type":  true,
	"billing_email": true,
}

// profileVisibilityValues is the one non-boolean preference: the
// designed Profile Visibility select (public / followers / private).
var profileVisibilityValues = map[string]bool{
	"public": true, "followers": true, "private": true,
}

// UpdatePreferences merges boolean preference toggles into
// users.preferences and returns the stored object.
func (h *Handler) UpdatePreferences(w http.ResponseWriter, r *http.Request) {
	var patch map[string]interface{}
	if err := httputil.Decode(r, &patch); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	for key, value := range patch {
		if stringPreferenceKeys[key] {
			text, isString := value.(string)
			if !isString || len(text) > 254 {
				httputil.Error(w, http.StatusBadRequest, fmt.Sprintf("preference %q must be a short string", key))
				return
			}
			if key == "account_type" && text != "" && text != "individual" && text != "organization" {
				httputil.Error(w, http.StatusBadRequest, `preference "account_type" must be "individual" or "organization"`)
				return
			}
			if key == "billing_email" && text != "" && !strings.Contains(text, "@") {
				httputil.Error(w, http.StatusBadRequest, `preference "billing_email" must be an email address`)
				return
			}
			continue
		}
		if key == "profile_visibility" {
			visibility, isString := value.(string)
			if !isString || !profileVisibilityValues[visibility] {
				httputil.Error(w, http.StatusBadRequest,
					`preference "profile_visibility" must be "public", "followers" or "private"`)
				return
			}
			continue
		}
		if !preferenceKeys[key] {
			httputil.Error(w, http.StatusBadRequest, fmt.Sprintf("unknown preference %q", key))
			return
		}
		if _, isBool := value.(bool); !isBool {
			httputil.Error(w, http.StatusBadRequest, fmt.Sprintf("preference %q must be true or false", key))
			return
		}
	}
	userID, ok := callerID(w, r)
	if !ok {
		return
	}
	stored, err := h.Users.UpdatePreferences(r.Context(), userID, patch)
	if err != nil {
		if errors.Is(err, user.ErrMigration005) {
			httputil.ErrorCode(w, http.StatusNotImplemented, "MIGRATION_REQUIRED",
				"preferences need migrations/005_gaps.sql to be run on the database first")
			return
		}
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{"preferences": stored})
}

// ListSessions returns the caller's signed-in devices.
func (h *Handler) ListSessions(w http.ResponseWriter, r *http.Request) {
	userID, ok := callerID(w, r)
	if !ok {
		return
	}
	sessions, err := h.RefreshTokens.ListSessions(r.Context(), userID, h.currentFamily(r))
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{"sessions": sessions})
}

// RevokeSession signs one device out (by session/family id). The
// current device cannot revoke itself here — that is what Logout is
// for — so a misclick cannot strand the user mid-settings.
func (h *Handler) RevokeSession(w http.ResponseWriter, r *http.Request) {
	userID, ok := callerID(w, r)
	if !ok {
		return
	}
	familyID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid session id")
		return
	}
	if familyID == h.currentFamily(r) {
		httputil.Error(w, http.StatusBadRequest, "this is your current session — use Log out to end it")
		return
	}
	revoked, err := h.RefreshTokens.RevokeSessionFamily(r.Context(), userID, familyID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if !revoked {
		httputil.Error(w, http.StatusNotFound, "session not found")
		return
	}
	sessions, err := h.RefreshTokens.ListSessions(r.Context(), userID, h.currentFamily(r))
	if err != nil {
		httputil.Message(w, http.StatusOK, "session revoked")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{"sessions": sessions})
}

// ExportData downloads everything the account holds as one JSON file.
func (h *Handler) ExportData(w http.ResponseWriter, r *http.Request) {
	userID, ok := callerID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	u, err := h.Users.FindByID(ctx, userID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "user not found")
		return
	}
	export, err := h.Users.ExportData(ctx, u)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	body, err := json.MarshalIndent(export, "", "  ")
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	h.auditLog(ctx, userID, "auth.data_exported", nil)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="naija-stream-export.json"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// DeleteDownload removes the caller's offline-download licenses for
// one asset. The device copy is removed by the frontend (IndexedDB);
// this is the server half so the license stops listing/renewing.
func (h *Handler) DeleteDownload(w http.ResponseWriter, r *http.Request) {
	userID, ok := callerID(w, r)
	if !ok {
		return
	}
	assetID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid download id")
		return
	}
	deleted, err := h.Users.DeleteDownload(r.Context(), userID, assetID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]bool{"deleted": deleted})
}

// ListBlockedUsers backs GET /me/blocked-users (bare array): the
// caller's Blocked Accounts list on profile settings, for any
// signed-in user — /creator/blocked-users stays the studio spelling.
func (h *Handler) ListBlockedUsers(w http.ResponseWriter, r *http.Request) {
	userID, ok := callerID(w, r)
	if !ok {
		return
	}
	blocked, err := h.Users.ListBlockedUsers(r.Context(), userID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if blocked == nil {
		blocked = []user.BlockedUser{}
	}
	httputil.JSON(w, http.StatusOK, blocked)
}

type blockUserRequest struct {
	UserID string `json:"user_id"`
}

// BlockUser backs POST /me/blocked-users {user_id}.
func (h *Handler) BlockUser(w http.ResponseWriter, r *http.Request) {
	var req blockUserRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	blockedID, err := uuid.Parse(req.UserID)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid user_id")
		return
	}
	userID, ok := callerID(w, r)
	if !ok {
		return
	}
	if blockedID == userID {
		httputil.Error(w, http.StatusBadRequest, "you cannot block yourself")
		return
	}
	if err := h.Users.BlockUser(r.Context(), userID, blockedID); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.Message(w, http.StatusOK, "user blocked")
}

// UnblockUser backs DELETE /me/blocked-users/{id}.
func (h *Handler) UnblockUser(w http.ResponseWriter, r *http.Request) {
	blockedID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid user id")
		return
	}
	userID, ok := callerID(w, r)
	if !ok {
		return
	}
	if err := h.Users.UnblockUser(r.Context(), userID, blockedID); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.Message(w, http.StatusOK, "user unblocked")
}
