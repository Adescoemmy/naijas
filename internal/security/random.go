package security

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
)

// RandomToken returns a URL-safe random string suitable for a refresh token
// (the raw value sent to the client — never stored as-is).
func RandomToken(numBytes int) (string, error) {
	b := make([]byte, numBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// HashToken produces a deterministic SHA-256 hash of a token for storage/lookup.
// Refresh tokens are looked up by hash, so a fast deterministic hash (not Argon2)
// is the right tool here — Argon2 is for passwords/OTPs where brute force matters most.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
