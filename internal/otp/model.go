package otp

import (
	"time"

	"github.com/google/uuid"
)

// Purpose values match the CHECK constraint on otp_codes.purpose.
const (
	PurposeEmailVerify   = "email_verify"
	PurposePasswordReset = "password_reset"
	PurposeAdminMFA      = "admin_mfa"
	// PurposeLogin2FA is the email-code second step for accounts with
	// users.twofa_enabled (migrations/004 adds it to the CHECK).
	PurposeLogin2FA = "login_2fa"
)

// Code mirrors a row in otp_codes.
type Code struct {
	ID         uuid.UUID
	UserID     uuid.UUID
	Purpose    string
	CodeHash   string
	Attempts   int
	ExpiresAt  time.Time
	ConsumedAt *time.Time
	CreatedAt  time.Time
}

// IsExpired reports whether this code can no longer be used.
func (c *Code) IsExpired() bool {
	return time.Now().After(c.ExpiresAt)
}

// IsConsumed reports whether this code has already been used.
func (c *Code) IsConsumed() bool {
	return c.ConsumedAt != nil
}
