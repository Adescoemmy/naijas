package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/security"
	"naija-stream-auth/internal/storage"
	"naija-stream-auth/internal/user"
)

// Google endpoints. Vars (not consts) so tests can point them at a local
// httptest server instead of the real Google.
var (
	googleTokenInfoURL = "https://oauth2.googleapis.com/tokeninfo"
	googleTokenURL     = "https://oauth2.googleapis.com/token"
	googleUserInfoURL  = "https://openidconnect.googleapis.com/v1/userinfo"
)

const googleProvider = "google"

// googleProfile is the identity we pull out of Google, whichever flow the
// client used. Sub is Google's stable user id — never key accounts by
// email alone, since emails can change hands.
type googleProfile struct {
	Sub           string
	Email         string
	EmailVerified bool
	Name          string
	Picture       string
}

// flexBool accepts both JSON booleans and the "true"/"false" strings
// Google's tokeninfo endpoint returns for email_verified.
type flexBool bool

func (b *flexBool) UnmarshalJSON(data []byte) error {
	raw := strings.Trim(string(data), `"`)
	parsed, err := strconv.ParseBool(raw)
	if err != nil {
		return err
	}
	*b = flexBool(parsed)
	return nil
}

// googleTokenInfo mirrors GET oauth2.googleapis.com/tokeninfo?id_token=...
type googleTokenInfo struct {
	Issuer        string   `json:"iss"`
	Audience      string   `json:"aud"`
	Sub           string   `json:"sub"`
	Email         string   `json:"email"`
	EmailVerified flexBool `json:"email_verified"`
	Name          string   `json:"name"`
	Picture       string   `json:"picture"`
	ExpiresAt     string   `json:"exp"` // unix seconds, as a string
	Error         string   `json:"error_description"`
}

// googleUserInfo mirrors GET openidconnect.googleapis.com/v1/userinfo.
type googleUserInfo struct {
	Sub           string   `json:"sub"`
	Email         string   `json:"email"`
	EmailVerified flexBool `json:"email_verified"`
	Name          string   `json:"name"`
	Picture       string   `json:"picture"`
}

type googleOAuthRequest struct {
	IDToken string `json:"id_token"`
	Code    string `json:"code"`
	// RememberMe is the "Keep me signed in" checkbox (see cookie.go).
	RememberMe *bool `json:"remember_me"`
}

// ---------- Pure linking decision (unit-tested) ----------

type oauthLinkAction int

const (
	// This Google identity is already linked — sign that user in.
	oauthUseLinkedUser oauthLinkAction = iota
	// No link yet, but a local account owns the (Google-verified) email —
	// attach the Google identity to it instead of creating a duplicate.
	oauthLinkToEmailUser
	// Neither exists — create a fresh account.
	oauthCreateUser
)

// decideOAuthLink is the whole account-resolution policy in one place, kept
// free of DB/HTTP so it can be tested exhaustively.
func decideOAuthLink(linkedUserFound, emailUserFound bool) oauthLinkAction {
	switch {
	case linkedUserFound:
		return oauthUseLinkedUser
	case emailUserFound:
		return oauthLinkToEmailUser
	default:
		return oauthCreateUser
	}
}

// validateGoogleProfile checks the claims that make a Google identity safe
// to sign in with. audience is only present on the id_token flow ("" on
// the code/userinfo flow, where the token exchange itself proves the
// client). Returns a client-safe reason, or "" when the profile is fine.
func validateGoogleProfile(p googleProfile, audience, clientID string) string {
	if p.Sub == "" || p.Email == "" {
		return "google did not return an account id and email"
	}
	if !p.EmailVerified {
		return "your google email is not verified"
	}
	// An id_token minted for a different app must never sign anyone in here.
	if audience != "" && clientID != "" && audience != clientID {
		return "google token was issued for a different application"
	}
	return ""
}

// deriveHandle turns an email local-part into a handle matching
// handleRegex (3-20 chars, letters/numbers/underscores). Uniqueness is the
// caller's job — this only produces the base candidate.
func deriveHandle(email string) string {
	local := email
	if at := strings.Index(email, "@"); at >= 0 {
		local = email[:at]
	}
	var b strings.Builder
	for _, ch := range strings.ToLower(local) {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= '0' && ch <= '9', ch == '_':
			b.WriteRune(ch)
		default:
			b.WriteRune('_') // dots, pluses etc. become underscores
		}
	}
	handle := strings.Trim(b.String(), "_")
	if len(handle) > 20 {
		handle = strings.TrimRight(handle[:20], "_")
	}
	if len(handle) < 3 {
		handle = "user_" + handle
		handle = strings.TrimRight(handle, "_")
	}
	if len(handle) < 3 { // local-part was e.g. "a" -> "user_a" is fine; this is belt-and-braces
		handle = "viewer"
	}
	return handle
}

// handleWithSuffix fits base+suffix (e.g. "_2") inside the 20-char limit.
func handleWithSuffix(base string, n int) string {
	suffix := "_" + strconv.Itoa(n)
	if len(base)+len(suffix) > 20 {
		base = strings.TrimRight(base[:20-len(suffix)], "_")
	}
	return base + suffix
}

// ---------- Handler ----------

// GoogleOAuth signs a user in with Google. The client sends either an
// id_token (from Google One Tap / GIS) or an authorization code (from the
// redirect flow). On success it issues exactly the same session as Login:
// access token + refresh token in the body, refresh cookie set.
func (h *Handler) GoogleOAuth(w http.ResponseWriter, r *http.Request) {
	// Feature stays off until real Google credentials are configured —
	// a clear 501 beats a confusing failure deep inside Google's API.
	if h.GoogleClientID == "" || h.OAuth == nil {
		httputil.ErrorCode(w, http.StatusNotImplemented, "OAUTH_NOT_CONFIGURED", "google sign-in is not configured yet")
		return
	}

	var req googleOAuthRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if (req.IDToken == "") == (req.Code == "") {
		httputil.Error(w, http.StatusBadRequest, "provide exactly one of id_token or code")
		return
	}

	ctx := r.Context()
	var profile googleProfile
	var err error
	if req.IDToken != "" {
		profile, err = h.verifyGoogleIDToken(ctx, req.IDToken)
	} else {
		if h.GoogleClientSecret == "" || h.GoogleRedirectURL == "" {
			httputil.ErrorCode(w, http.StatusNotImplemented, "OAUTH_NOT_CONFIGURED", "google sign-in is not configured yet")
			return
		}
		profile, err = h.exchangeGoogleCode(ctx, req.Code)
	}
	if err != nil {
		log.Printf("auth: google sign-in verification failed: %v", err)
		httputil.ErrorCode(w, http.StatusUnauthorized, "OAUTH_INVALID", "could not verify your google sign-in, please try again")
		return
	}
	if reason := validateGoogleProfile(profile, "", h.GoogleClientID); reason != "" {
		httputil.ErrorCode(w, http.StatusUnauthorized, "OAUTH_INVALID", reason)
		return
	}

	u, err := h.resolveGoogleUser(ctx, profile)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if u.IsSuspended() {
		httputil.Error(w, http.StatusForbidden, "this account has been suspended")
		return
	}
	// 2FA accounts must complete the email-code step, which only the
	// password login carries — Google sign-in would bypass it.
	if h.Users.TwoFactorEnabled(ctx, u.ID) {
		httputil.ErrorCode(w, http.StatusForbidden, "TWO_FACTOR_REQUIRED",
			"two-factor authentication is on for this account — sign in with your email, password and the emailed code")
		return
	}

	deviceInfo := r.UserAgent()
	tokens, err := h.issueSession(ctx, u, &deviceInfo, rememberMeChoice(req.RememberMe))
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	h.respondWithTokens(w, r, http.StatusOK, tokens)
}

// resolveGoogleUser applies decideOAuthLink against the database:
// linked identity first, then link-by-verified-email, then create.
func (h *Handler) resolveGoogleUser(ctx context.Context, profile googleProfile) (*user.User, error) {
	linkedID, linkedFound, err := h.OAuth.FindUserID(ctx, googleProvider, profile.Sub)
	if err != nil {
		return nil, err
	}

	var emailUser *user.User
	if !linkedFound {
		emailUser, err = h.Users.FindByEmail(ctx, profile.Email)
		if err != nil && !errors.Is(err, user.ErrNotFound) {
			return nil, err
		}
	}

	switch decideOAuthLink(linkedFound, emailUser != nil) {
	case oauthUseLinkedUser:
		return h.Users.FindByID(ctx, linkedID)

	case oauthLinkToEmailUser:
		if err := h.OAuth.Link(ctx, emailUser.ID, googleProvider, profile.Sub); err != nil {
			return nil, err
		}
		// Google verified this email, so an account still stuck at the OTP
		// step is verified now too.
		if !emailUser.IsEmailVerified() {
			if err := h.Users.SetEmailVerified(ctx, emailUser.ID); err != nil {
				return nil, err
			}
			now := time.Now()
			emailUser.EmailVerifiedAt = &now
		}
		return emailUser, nil

	default: // oauthCreateUser
		return h.createGoogleUser(ctx, profile)
	}
}

// createGoogleUser makes a fresh verified account plus its oauth link,
// retrying with a suffixed handle when the derived one is taken.
func (h *Handler) createGoogleUser(ctx context.Context, profile googleProfile) (*user.User, error) {
	// Unusable password: hash of a random secret that is thrown away.
	// The user can set a real password later via forgot-password.
	randomSecret, err := security.RandomToken(32)
	if err != nil {
		return nil, err
	}
	passwordHash, err := security.HashPassword(randomSecret)
	if err != nil {
		return nil, err
	}

	fullName := strings.TrimSpace(profile.Name)
	if fullName == "" {
		fullName = deriveHandle(profile.Email)
	}
	var avatarURL *string
	// The Google profile picture is the one external image stored
	// as-is (lh3…/a/…); a dead Stitch-style aida URL never is.
	if profile.Picture != "" && !storage.IsDeadImageURL(profile.Picture) {
		avatarURL = &profile.Picture
	}

	base := deriveHandle(profile.Email)
	for attempt := 1; attempt <= 50; attempt++ {
		handle := base
		if attempt > 1 {
			handle = handleWithSuffix(base, attempt)
		}
		_, handleTaken, err := h.Users.ExistsByEmailOrHandle(ctx, profile.Email, handle)
		if err != nil {
			return nil, err
		}
		if handleTaken {
			continue
		}
		created, err := h.OAuth.CreateVerifiedUser(ctx, profile.Email, passwordHash, fullName, handle, avatarURL)
		if err != nil {
			// Lost a race for the handle/email — re-check and retry with
			// the next suffix if the handle is what collided.
			if _, takenNow, checkErr := h.Users.ExistsByEmailOrHandle(ctx, profile.Email, handle); checkErr == nil && takenNow {
				continue
			}
			return nil, err
		}
		if err := h.OAuth.Link(ctx, created.ID, googleProvider, profile.Sub); err != nil {
			// Account exists but unlinked; the next Google sign-in will
			// link by email, so this is recoverable — still surface it.
			return nil, err
		}
		return created, nil
	}
	return nil, fmt.Errorf("auth: could not find a free handle for %s", profile.Email)
}

// ---------- Google HTTP calls (stdlib only) ----------

func (h *Handler) googleHTTPClient() *http.Client {
	if h.GoogleHTTPClient != nil {
		return h.GoogleHTTPClient
	}
	return &http.Client{Timeout: 10 * time.Second}
}

// verifyGoogleIDToken asks Google to validate the id_token (signature,
// expiry) via tokeninfo, then checks audience/issuer/expiry ourselves —
// tokeninfo answering 200 is necessary but not sufficient.
func (h *Handler) verifyGoogleIDToken(ctx context.Context, idToken string) (googleProfile, error) {
	endpoint := googleTokenInfoURL + "?id_token=" + url.QueryEscape(idToken)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return googleProfile{}, err
	}
	resp, err := h.googleHTTPClient().Do(req)
	if err != nil {
		return googleProfile{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return googleProfile{}, fmt.Errorf("auth: google tokeninfo returned %d", resp.StatusCode)
	}

	var info googleTokenInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil {
		return googleProfile{}, err
	}
	if info.Issuer != "" && info.Issuer != "accounts.google.com" && info.Issuer != "https://accounts.google.com" {
		return googleProfile{}, errors.New("auth: google token has unexpected issuer")
	}
	if info.ExpiresAt != "" {
		if exp, err := strconv.ParseInt(info.ExpiresAt, 10, 64); err == nil && time.Now().Unix() > exp {
			return googleProfile{}, errors.New("auth: google token expired")
		}
	}

	profile := googleProfile{
		Sub:           info.Sub,
		Email:         info.Email,
		EmailVerified: bool(info.EmailVerified),
		Name:          info.Name,
		Picture:       info.Picture,
	}
	if reason := validateGoogleProfile(profile, info.Audience, h.GoogleClientID); reason != "" {
		return googleProfile{}, errors.New("auth: " + reason)
	}
	return profile, nil
}

// exchangeGoogleCode swaps an authorization code for an access token at
// Google's token endpoint, then reads the profile from userinfo.
func (h *Handler) exchangeGoogleCode(ctx context.Context, code string) (googleProfile, error) {
	form := url.Values{
		"code":          {code},
		"client_id":     {h.GoogleClientID},
		"client_secret": {h.GoogleClientSecret},
		"redirect_uri":  {h.GoogleRedirectURL},
		"grant_type":    {"authorization_code"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, googleTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return googleProfile{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := h.googleHTTPClient().Do(req)
	if err != nil {
		return googleProfile{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return googleProfile{}, fmt.Errorf("auth: google token exchange returned %d", resp.StatusCode)
	}
	var tokenResp struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tokenResp); err != nil {
		return googleProfile{}, err
	}
	if tokenResp.AccessToken == "" {
		return googleProfile{}, errors.New("auth: google token exchange returned no access token")
	}

	infoReq, err := http.NewRequestWithContext(ctx, http.MethodGet, googleUserInfoURL, nil)
	if err != nil {
		return googleProfile{}, err
	}
	infoReq.Header.Set("Authorization", "Bearer "+tokenResp.AccessToken)
	infoResp, err := h.googleHTTPClient().Do(infoReq)
	if err != nil {
		return googleProfile{}, err
	}
	defer infoResp.Body.Close()
	if infoResp.StatusCode != http.StatusOK {
		return googleProfile{}, fmt.Errorf("auth: google userinfo returned %d", infoResp.StatusCode)
	}
	var info googleUserInfo
	if err := json.NewDecoder(io.LimitReader(infoResp.Body, 1<<20)).Decode(&info); err != nil {
		return googleProfile{}, err
	}
	return googleProfile{
		Sub:           info.Sub,
		Email:         info.Email,
		EmailVerified: bool(info.EmailVerified),
		Name:          info.Name,
		Picture:       info.Picture,
	}, nil
}
