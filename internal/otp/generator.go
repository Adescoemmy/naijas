package otp

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
)

// Generate returns a 6-digit numeric code (e.g. "048213") plus its hash.
// Store the hash in otp_codes.code_hash; send the raw code to the user by email.
// Never store the raw code anywhere.
func Generate() (rawCode string, codeHash string, err error) {
	max := big.NewInt(1000000) // 0 to 999999
	n, err := rand.Int(rand.Reader, max)
	if err != nil {
		return "", "", err
	}
	rawCode = fmt.Sprintf("%06d", n.Int64())
	codeHash = hashCode(rawCode)
	return rawCode, codeHash, nil
}

// Hash exposes the same hashing function so handlers can hash a submitted
// code and compare it to the stored hash.
func Hash(code string) string {
	return hashCode(code)
}

func hashCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}
