package payment

import (
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"testing"
)

// The Paystack webhook gate: HMAC-SHA512 of the raw body with the
// secret key, constant-time compared. Anything else is rejected
// before the payload is trusted.
func TestPaystackVerifySignature(t *testing.T) {
	client := NewPaystackClient("sk_test_signaturecheck")
	body := []byte(`{"event":"charge.success","data":{"reference":"tx_123"}}`)

	mac := hmac.New(sha512.New, []byte("sk_test_signaturecheck"))
	mac.Write(body)
	valid := hex.EncodeToString(mac.Sum(nil))

	if !client.VerifySignature(body, valid) {
		t.Error("valid signature rejected")
	}
	if client.VerifySignature(body, "") {
		t.Error("empty signature accepted")
	}
	if client.VerifySignature([]byte(`{"event":"charge.success","data":{"reference":"tx_999"}}`), valid) {
		t.Error("signature accepted for a tampered body")
	}
	other := NewPaystackClient("sk_test_wrongkey")
	if other.VerifySignature(body, valid) {
		t.Error("signature accepted under the wrong secret")
	}
}
