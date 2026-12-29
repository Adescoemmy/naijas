package guest

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestMagicTokenRoundTrip(t *testing.T) {
	secret := "test-secret"
	eventID, txID := uuid.New(), uuid.New()
	expires := time.Now().Add(time.Hour)

	raw, err := newMagicToken(secret, "buyer@example.com", eventID, txID, expires)
	if err != nil {
		t.Fatalf("newMagicToken: %v", err)
	}

	payload, err := verifyMagicToken(secret, raw, time.Now())
	if err != nil {
		t.Fatalf("verifyMagicToken: %v", err)
	}
	if payload.Email != "buyer@example.com" || payload.EventID != eventID || payload.TransactionID != txID {
		t.Fatalf("payload mismatch: %+v", payload)
	}
	if payload.ExpiresAt != expires.Unix() {
		t.Fatalf("expiry = %d, want %d", payload.ExpiresAt, expires.Unix())
	}

	// Two links for the same purchase must differ (nonce), so revoking one
	// hash does not revoke the other.
	raw2, err := newMagicToken(secret, "buyer@example.com", eventID, txID, expires)
	if err != nil {
		t.Fatalf("newMagicToken 2: %v", err)
	}
	if raw == raw2 || HashMagicToken(raw) == HashMagicToken(raw2) {
		t.Fatal("magic tokens for the same purchase should be unique")
	}
}

func TestMagicTokenRejectsTampering(t *testing.T) {
	secret := "test-secret"
	raw, err := newMagicToken(secret, "buyer@example.com", uuid.New(), uuid.New(), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("newMagicToken: %v", err)
	}

	// Wrong secret.
	if _, err := verifyMagicToken("other-secret", raw, time.Now()); err == nil {
		t.Fatal("token verified under the wrong secret")
	}
	// Empty secret must never verify (unconfigured server).
	if _, err := verifyMagicToken("", raw, time.Now()); err == nil {
		t.Fatal("token verified with empty secret")
	}
	// Tampered payload (flip a character in the payload half).
	parts := strings.Split(raw, ".")
	tampered := "A" + parts[0][1:] + "." + parts[1]
	if tampered == raw {
		tampered = "B" + parts[0][1:] + "." + parts[1]
	}
	if _, err := verifyMagicToken(secret, tampered, time.Now()); err == nil {
		t.Fatal("tampered payload verified")
	}
	// Tampered signature.
	badSig := parts[0] + "." + "A" + parts[1][1:]
	if badSig == raw {
		badSig = parts[0] + "." + "B" + parts[1][1:]
	}
	if _, err := verifyMagicToken(secret, badSig, time.Now()); err == nil {
		t.Fatal("tampered signature verified")
	}
	// Malformed shapes.
	for _, bad := range []string{"", "no-dot", ".", "a.", ".b", "a.b.c"} {
		if _, err := verifyMagicToken(secret, bad, time.Now()); err == nil {
			t.Fatalf("malformed token %q verified", bad)
		}
	}
}

func TestMagicTokenExpiry(t *testing.T) {
	secret := "test-secret"
	issued := time.Now()
	raw, err := newMagicToken(secret, "buyer@example.com", uuid.New(), uuid.New(), issued.Add(time.Hour))
	if err != nil {
		t.Fatalf("newMagicToken: %v", err)
	}
	if _, err := verifyMagicToken(secret, raw, issued.Add(59*time.Minute)); err != nil {
		t.Fatalf("token should still be valid before expiry: %v", err)
	}
	if _, err := verifyMagicToken(secret, raw, issued.Add(2*time.Hour)); err == nil {
		t.Fatal("expired token verified")
	}
}

func TestSignMagicTokenNeedsSecret(t *testing.T) {
	if _, err := signMagicToken("", MagicPayload{}); err == nil {
		t.Fatal("signing with empty secret should fail")
	}
}
