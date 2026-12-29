package token

import (
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

var ErrInvalidToken = errors.New("token: invalid access token")

// ErrTokenExpired is distinct from ErrInvalidToken so the auth middleware
// can tell the frontend "refresh and retry" (TOKEN_EXPIRED) apart from
// "this credential will never work, sign in again" (UNAUTHORIZED).
var ErrTokenExpired = errors.New("token: access token expired")

// Claims is the payload embedded in every access JWT.
type Claims struct {
	UserID uuid.UUID `json:"user_id"`
	Role   string    `json:"role"`
	// MFA is true only for access tokens minted by the admin login flow
	// after the OTP step (or refreshed from an MFA refresh token). The
	// /admin/* routes require it, so a regular /auth/login token for an
	// admin-role account cannot reach the admin console.
	MFA bool `json:"mfa,omitempty"`
	jwt.RegisteredClaims
}

// JWTManager wraps the secret and TTL so handlers don't touch raw jwt.* calls.
type JWTManager struct {
	secret []byte
	ttl    time.Duration
}

func NewJWTManager(secret string, ttl time.Duration) *JWTManager {
	return &JWTManager{secret: []byte(secret), ttl: ttl}
}

// GenerateAccessToken creates a signed JWT carrying user_id and role.
func (m *JWTManager) GenerateAccessToken(userID uuid.UUID, role string) (string, error) {
	return m.GenerateAccessTokenWithMFA(userID, role, false)
}

// GenerateAccessTokenWithMFA is GenerateAccessToken plus the mfa claim.
// Only the admin login (after its OTP step) passes mfa=true.
func (m *JWTManager) GenerateAccessTokenWithMFA(userID uuid.UUID, role string, mfa bool) (string, error) {
	now := time.Now()
	claims := Claims{
		UserID: userID,
		Role:   role,
		MFA:    mfa,
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(m.ttl)),
		},
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return tok.SignedString(m.secret)
}

// ParseAccessToken verifies signature and expiry, returning the claims inside.
// Used by the auth middleware on every protected route.
func (m *JWTManager) ParseAccessToken(tokenString string) (*Claims, error) {
	claims := &Claims{}
	parsed, err := jwt.ParseWithClaims(tokenString, claims, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, ErrInvalidToken
		}
		return m.secret, nil
	})
	if err != nil || !parsed.Valid {
		if errors.Is(err, jwt.ErrTokenExpired) {
			return nil, ErrTokenExpired
		}
		return nil, ErrInvalidToken
	}
	return claims, nil
}
