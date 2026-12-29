package guest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"naija-stream-auth/internal/security"
)

// MagicPayload is what a guest watch link proves: this email paid for this
// event in this transaction, until ExpiresAt. It is signed, not encrypted —
// anyone can read it, nobody can forge or alter it without the secret.
type MagicPayload struct {
	Email         string    `json:"email"`
	EventID       uuid.UUID `json:"event_id"`
	TransactionID uuid.UUID `json:"transaction_id"`
	Nonce         string    `json:"nonce"` // makes every issued link unique
	ExpiresAt     int64     `json:"exp"`   // unix seconds
}

var ErrInvalidMagicToken = errors.New("guest: invalid or expired magic token")

// signMagicToken builds "base64url(payload).base64url(HMAC-SHA256)".
// The raw token goes in the emailed link; only its SHA-256 hash is stored
// (see HashMagicToken), so a database leak does not leak usable links.
func signMagicToken(secret string, payload MagicPayload) (string, error) {
	if secret == "" {
		return "", errors.New("guest: magic token secret is not configured")
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	encoded := base64.RawURLEncoding.EncodeToString(body)
	return encoded + "." + magicSignature(secret, encoded), nil
}

func magicSignature(secret, encodedPayload string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(encodedPayload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// HashMagicToken is the at-rest form stored in guest_magic_tokens.token_hash.
func HashMagicToken(rawToken string) string {
	return security.HashToken(rawToken)
}

// verifyMagicToken checks signature and expiry. now is a parameter so
// tests can travel in time without sleeping.
func verifyMagicToken(secret, rawToken string, now time.Time) (MagicPayload, error) {
	var payload MagicPayload
	if secret == "" {
		return payload, ErrInvalidMagicToken
	}
	parts := strings.Split(rawToken, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return payload, ErrInvalidMagicToken
	}
	// Constant-time compare: a timing side channel here would let an
	// attacker forge a signature byte by byte.
	expected := magicSignature(secret, parts[0])
	if !hmac.Equal([]byte(expected), []byte(parts[1])) {
		return payload, ErrInvalidMagicToken
	}
	body, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return payload, ErrInvalidMagicToken
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return payload, ErrInvalidMagicToken
	}
	if payload.Email == "" || payload.EventID == uuid.Nil || payload.TransactionID == uuid.Nil {
		return payload, ErrInvalidMagicToken
	}
	if now.Unix() > payload.ExpiresAt {
		return payload, ErrInvalidMagicToken
	}
	return payload, nil
}

// newMagicToken mints a signed link token for one guest purchase.
func newMagicToken(secret, email string, eventID, transactionID uuid.UUID, expiresAt time.Time) (string, error) {
	nonce, err := security.RandomToken(16)
	if err != nil {
		return "", err
	}
	return signMagicToken(secret, MagicPayload{
		Email:         email,
		EventID:       eventID,
		TransactionID: transactionID,
		Nonce:         nonce,
		ExpiresAt:     expiresAt.Unix(),
	})
}
