package playback

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestHMACSignAndVerify(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	s := &Signer{Secret: "test-secret", TTL: time.Hour, Now: func() time.Time { return now }}

	res, err := s.SignURL("https://cdn.example.com/events/abc/master.m3u8", "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Signed {
		t.Fatal("expected Signed=true")
	}
	if !res.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Fatalf("ExpiresAt = %v, want %v", res.ExpiresAt, now.Add(time.Hour))
	}
	u, _ := url.Parse(res.URL)
	if u.Query().Get("exp") == "" || u.Query().Get("sig") == "" {
		t.Fatalf("signed URL missing exp/sig: %s", res.URL)
	}
	if err := s.VerifyURL(res.URL, "user-1"); err != nil {
		t.Fatalf("verify own URL: %v", err)
	}
	// Bound to the subject: another user's verify must fail.
	if err := s.VerifyURL(res.URL, "user-2"); err == nil {
		t.Fatal("verify with wrong subject should fail")
	}
	// Tampering with the path must fail.
	tampered := strings.Replace(res.URL, "abc", "xyz", 1)
	if err := s.VerifyURL(tampered, "user-1"); err == nil {
		t.Fatal("verify tampered URL should fail")
	}
	// Tampering with exp (extending it) must fail.
	q := u.Query()
	q.Set("exp", "9999999999")
	u.RawQuery = q.Encode()
	if err := s.VerifyURL(u.String(), "user-1"); err == nil {
		t.Fatal("verify with extended exp should fail")
	}
}

func TestHMACExpiry(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	s := &Signer{Secret: "test-secret", TTL: time.Minute, Now: func() time.Time { return now }}
	res, err := s.SignURL("https://cdn.example.com/a.m3u8", "user-1")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute) // past expiry
	if err := s.VerifyURL(res.URL, "user-1"); err == nil {
		t.Fatal("expired URL should not verify")
	}
}

func TestUnsignedWhenNothingConfigured(t *testing.T) {
	s := &Signer{}
	res, err := s.SignURL("https://cdn.example.com/a.m3u8", "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Signed || res.URL != "https://cdn.example.com/a.m3u8" || !res.ExpiresAt.IsZero() {
		t.Fatalf("expected raw unsigned result, got %+v", res)
	}

	var nilSigner *Signer
	res, err = nilSigner.SignURL("https://cdn.example.com/a.m3u8", "user-1")
	if err != nil || res.Signed {
		t.Fatalf("nil signer should return raw unsigned, got %+v, %v", res, err)
	}
}

func TestCloudflareSignedURL(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})

	now := time.Unix(1_700_000_000, 0)
	uid := "0123456789abcdef0123456789abcdef"
	// Cloudflare returns the PEM base64-encoded; test that exact shape.
	s := &Signer{
		TTL:                         time.Hour,
		CloudflareCustomerSubdomain: "customer-test.cloudflarestream.com",
		CloudflareSigningKeyID:      "key-id-1",
		CloudflareSigningKeyPEM:     base64.StdEncoding.EncodeToString(pemBytes),
		Now:                         func() time.Time { return now },
	}

	res, err := s.SignURL("https://customer-test.cloudflarestream.com/"+uid+"/manifest/video.m3u8", "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Signed {
		t.Fatal("expected Signed=true")
	}
	wantPrefix := "https://customer-test.cloudflarestream.com/" + uid + "/manifest/video.m3u8?token="
	if !strings.HasPrefix(res.URL, wantPrefix) {
		t.Fatalf("URL = %s, want prefix %s", res.URL, wantPrefix)
	}

	// Verify the JWT ourselves: RS256 signature + sub/kid/exp claims.
	token := strings.TrimPrefix(res.URL, wantPrefix)
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts, want 3", len(parts))
	}
	headerJSON, _ := base64.RawURLEncoding.DecodeString(parts[0])
	var header map[string]string
	if err := json.Unmarshal(headerJSON, &header); err != nil {
		t.Fatal(err)
	}
	if header["alg"] != "RS256" || header["kid"] != "key-id-1" {
		t.Fatalf("header = %v", header)
	}
	claimsJSON, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims map[string]interface{}
	if err := json.Unmarshal(claimsJSON, &claims); err != nil {
		t.Fatal(err)
	}
	if claims["sub"] != uid || claims["kid"] != "key-id-1" {
		t.Fatalf("claims = %v", claims)
	}
	if int64(claims["exp"].(float64)) != now.Add(time.Hour).Unix() {
		t.Fatalf("exp claim = %v", claims["exp"])
	}
	signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], signature); err != nil {
		t.Fatalf("JWT signature does not verify: %v", err)
	}
}

func TestCloudflareFallsBackToHMACForForeignURL(t *testing.T) {
	s := &Signer{
		Secret:                      "test-secret",
		CloudflareCustomerSubdomain: "customer-test.cloudflarestream.com",
		CloudflareSigningKeyID:      "key-id-1",
		CloudflareSigningKeyPEM:     "not-a-real-key",
	}
	// Non-Cloudflare URL: CF can't sign it, HMAC should.
	res, err := s.SignURL("https://cdn.example.com/a.m3u8", "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Signed || !strings.Contains(res.URL, "sig=") {
		t.Fatalf("expected HMAC-signed URL, got %+v", res)
	}
}

func TestHMACSubjectBinding(t *testing.T) {
	signer := &Signer{Secret: "test-secret", TTL: time.Hour}
	signed, err := signer.SignURL("http://localhost:8888/live/room/index.m3u8?cookieCheck=1", "viewer-1")
	if err != nil || !signed.Signed {
		t.Fatalf("sign: %v %+v", err, signed)
	}
	// The MediaMTX auth webhook verifies without knowing the viewer:
	// the subject travels in the signed sub parameter.
	if err := signer.VerifyURL(signed.URL, ""); err != nil {
		t.Fatalf("verify with subject from URL: %v", err)
	}
	if err := signer.VerifyURL(signed.URL, "viewer-1"); err != nil {
		t.Fatalf("verify with matching subject: %v", err)
	}
	if err := signer.VerifyURL(signed.URL, "viewer-2"); err == nil {
		t.Fatal("verify with wrong subject must fail")
	}
}
