package user

import (
	"time"

	"github.com/google/uuid"

	"naija-stream-auth/internal/storage"
)

// Role values match the CHECK constraint on users.role.
const (
	RoleViewer       = "viewer"
	RoleCreator      = "creator"
	RoleModerator    = "moderator"
	RoleFinanceAdmin = "finance_admin"
	RoleSuperAdmin   = "super_admin"
)

// User mirrors a row in the users table. PasswordHash is never serialized
// to JSON (see the `json:"-"` tag) so it can never leak into an API response.
type User struct {
	ID                uuid.UUID
	Email             string
	PasswordHash      string `json:"-"`
	FullName          string
	Handle            string
	AvatarURL         *string
	Role              string
	PreferredCurrency string
	PlaybackQuality   string
	EmailVerifiedAt   *time.Time
	SuspendedAt       *time.Time
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// IsEmailVerified reports whether the user has completed email verification.
func (u *User) IsEmailVerified() bool {
	return u.EmailVerifiedAt != nil
}

// IsSuspended reports whether the account is currently suspended.
func (u *User) IsSuspended() bool {
	return u.SuspendedAt != nil
}

// PublicView returns the subset of fields safe to send back in API responses.
type PublicView struct {
	ID        uuid.UUID `json:"id"`
	Email     string    `json:"email"`
	FullName  string    `json:"full_name"`
	Handle    string    `json:"handle"`
	AvatarURL *string   `json:"avatar_url,omitempty"`
	Role      string    `json:"role"`
	// KycStatus is the creator_profiles.kyc_status, or "none" when the
	// user has never applied as a creator. Filled by Repository.PublicViewFor;
	// ToPublicView alone leaves the "none" default.
	KycStatus         string `json:"kyc_status"`
	PreferredCurrency string `json:"preferred_currency"`
	// WalletBalance is the coin_wallets balance (coins), 0 with no wallet row.
	WalletBalance int `json:"wallet_balance"`
	// Bio/BannerURL/Location come from the users columns added by
	// migrations/005 (creator_profiles values are the fallback for
	// creators who set them in the studio first). Filled by
	// PublicViewFor; omitted when unset.
	Bio       *string `json:"bio,omitempty"`
	BannerURL *string `json:"banner_url,omitempty"`
	Location  *string `json:"location,omitempty"`
	// PlaybackQuality mirrors users.playback_quality so the profile
	// screen can show the saved value instead of always "auto".
	PlaybackQuality string `json:"playback_quality,omitempty"`
	// TwoFAEnabled is the email-code second login step (005). False
	// before the migration runs.
	TwoFAEnabled bool `json:"twofa_enabled"`
	// Preferences is the users.preferences JSONB (005): download /
	// autoplay / notification toggles. Empty object before 005.
	Preferences map[string]interface{} `json:"preferences,omitempty"`
	CreatedAt   string                 `json:"created_at,omitempty"`
}

func (u *User) ToPublicView() PublicView {
	currency := u.PreferredCurrency
	if currency == "" {
		currency = "NGN"
	}
	view := PublicView{
		ID:       u.ID,
		Email:    u.Email,
		FullName: u.FullName,
		Handle:   u.Handle,
		// Filtered even without a storage client: a dead Stitch URL
		// or bare upload key must never reach a response. Repository
		// scans resolve keys to display URLs before this point, and
		// those pass through here unchanged.
		AvatarURL:         (*storage.Client)(nil).ResolveImageURL(u.AvatarURL),
		Role:              u.Role,
		KycStatus:         "none",
		PreferredCurrency: currency,
		WalletBalance:     0,
		PlaybackQuality:   u.PlaybackQuality,
	}
	if !u.CreatedAt.IsZero() {
		view.CreatedAt = u.CreatedAt.Format(time.RFC3339)
	}
	return view
}
