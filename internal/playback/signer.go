// Package playback turns a stored (raw) HLS URL into a short-lived signed
// one, so a leaked playback link stops working instead of being a permanent
// free pass. Two schemes, in order of preference:
//
//  1. Cloudflare Stream signed JWT (RS256) — used when the Cloudflare
//     signing key + customer subdomain are configured AND the stored URL
//     is a Cloudflare Stream URL we can pull the video UID out of.
//     Cloudflare itself verifies the token at the edge.
//  2. HMAC-SHA256 query signing (exp + sig params) — the fallback for any
//     other CDN/origin. Whoever serves the file must call VerifyURL (or
//     replicate it) for this to actually gate anything; it is not magic.
//
// If neither is configured the raw URL is returned with Signed=false so
// callers can surface that honestly instead of pretending it's protected.
package playback

import (
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultTTL is used when Signer.TTL is unset. Two hours covers a full
// event/replay sitting without leaving links valid for days.
const DefaultTTL = 2 * time.Hour

type Signer struct {
	// Secret is the HMAC key for the fallback scheme
	// (config.PlaybackSigningSecret).
	Secret string
	// TTL is how long a signed URL stays valid. Zero means DefaultTTL.
	TTL time.Duration

	// Cloudflare Stream signed-playback settings. All three must be set
	// for the JWT scheme to be attempted.
	CloudflareCustomerSubdomain string // e.g. customer-xxxx.cloudflarestream.com
	CloudflareSigningKeyID      string // kid of the Stream signing key
	CloudflareSigningKeyPEM     string // RSA private key, PEM or base64-of-PEM

	// Now is a clock override for tests; nil means time.Now.
	Now func() time.Time
}

// Result is what handlers put in the playback response.
type Result struct {
	URL       string
	Signed    bool
	ExpiresAt time.Time // zero when Signed is false
}

func (s *Signer) now() time.Time {
	if s != nil && s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Signer) ttl() time.Duration {
	if s == nil || s.TTL <= 0 {
		return DefaultTTL
	}
	return s.TTL
}

// SignURL signs rawURL for subject (usually the viewer's user id, so an
// HMAC link minted for one account can't be verified as another's).
// A nil Signer is safe: it returns the raw URL unsigned, which lets
// handlers keep working before main.go wires a signer in.
func (s *Signer) SignURL(rawURL, subject string) (Result, error) {
	if strings.TrimSpace(rawURL) == "" {
		return Result{}, errors.New("playback: empty URL")
	}
	if s == nil {
		return Result{URL: rawURL}, nil
	}

	expiresAt := s.now().Add(s.ttl()).UTC()

	// Prefer Cloudflare when configured and the URL is one of theirs.
	if s.cloudflareConfigured() {
		if uid, ok := cloudflareVideoUID(rawURL); ok {
			signed, err := s.cloudflareSignedURL(uid, expiresAt)
			if err == nil {
				return Result{URL: signed, Signed: true, ExpiresAt: expiresAt}, nil
			}
			// A broken CF key shouldn't take playback down if we can
			// still HMAC-sign; fall through. With no HMAC secret either,
			// surface the error rather than silently serving raw.
			if s.Secret == "" {
				return Result{}, err
			}
		}
	}

	if s.Secret != "" {
		signed, err := s.hmacSign(rawURL, subject, expiresAt)
		if err != nil {
			return Result{}, err
		}
		return Result{URL: signed, Signed: true, ExpiresAt: expiresAt}, nil
	}

	// Nothing configured: hand back the raw URL, flagged unsigned.
	return Result{URL: rawURL}, nil
}

// ---- HMAC scheme ----

// hmacSign appends exp (unix seconds), sub (the subject the link was
// minted for) and sig (hex HMAC-SHA256) params. The MAC covers subject
// + the full URL with sig removed, so tampering with the path, the
// expiry, or using someone else's link all fail verify. sub travels in
// the URL so a verifier that only sees the request (the MediaMTX auth
// webhook) can check the signature without knowing the viewer upfront.
func (s *Signer) hmacSign(rawURL, subject string, expiresAt time.Time) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("playback: parse URL: %w", err)
	}
	q := u.Query()
	q.Del("sig")
	q.Set("exp", strconv.FormatInt(expiresAt.Unix(), 10))
	if subject != "" {
		q.Set("sub", subject)
	}
	u.RawQuery = q.Encode()

	q.Set("sig", s.mac(subject, u.String()))
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// VerifyURL checks an HMAC-signed URL for subject: signature intact and
// not expired. An empty subject means "take the subject from the URL's
// sub param" (the MediaMTX auth webhook case); a non-empty subject must
// also match sub when present. (Cloudflare JWTs are verified by
// Cloudflare, not here.)
func (s *Signer) VerifyURL(signedURL, subject string) error {
	if s == nil || s.Secret == "" {
		return errors.New("playback: no signing secret configured")
	}
	u, err := url.Parse(signedURL)
	if err != nil {
		return fmt.Errorf("playback: parse URL: %w", err)
	}
	q := u.Query()
	if sub := q.Get("sub"); sub != "" {
		if subject != "" && subject != sub {
			return errors.New("playback: signature mismatch")
		}
		subject = sub
	}
	sig := q.Get("sig")
	expRaw := q.Get("exp")
	if sig == "" || expRaw == "" {
		return errors.New("playback: URL is not signed")
	}
	exp, err := strconv.ParseInt(expRaw, 10, 64)
	if err != nil {
		return errors.New("playback: bad exp param")
	}
	if s.now().Unix() > exp {
		return errors.New("playback: URL has expired")
	}

	// Rebuild exactly what hmacSign MAC'd: same URL, sig stripped.
	q.Del("sig")
	u.RawQuery = q.Encode()
	expected := s.mac(subject, u.String())
	if !hmac.Equal([]byte(sig), []byte(expected)) {
		return errors.New("playback: signature mismatch")
	}
	return nil
}

func (s *Signer) mac(subject, canonical string) string {
	h := hmac.New(sha256.New, []byte(s.Secret))
	h.Write([]byte(subject))
	h.Write([]byte("\n"))
	h.Write([]byte(canonical))
	return hex.EncodeToString(h.Sum(nil))
}

// ---- Cloudflare Stream scheme ----

func (s *Signer) cloudflareConfigured() bool {
	return s.CloudflareCustomerSubdomain != "" &&
		s.CloudflareSigningKeyID != "" &&
		s.CloudflareSigningKeyPEM != ""
}

// cloudflareVideoUID pulls the video UID out of a stored Cloudflare URL
// (https://customer-xxxx.cloudflarestream.com/<uid>/manifest/video.m3u8,
// or the older videodelivery.net/<uid>/... form), or accepts a bare UID.
func cloudflareVideoUID(rawURL string) (string, bool) {
	if isHexUID(rawURL) {
		return rawURL, true
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if !strings.HasSuffix(host, "cloudflarestream.com") && !strings.HasSuffix(host, "videodelivery.net") {
		return "", false
	}
	segments := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i, seg := range segments {
		// .../<uid>/manifest/video.m3u8 — UID sits before "manifest".
		if seg == "manifest" && i > 0 {
			return segments[i-1], true
		}
	}
	if len(segments) > 0 && segments[0] != "" {
		return segments[0], true
	}
	return "", false
}

func isHexUID(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// cloudflareSignedURL builds the signed HLS manifest URL per Cloudflare's
// Stream signed-URL docs: an RS256 JWT whose sub is the video UID, passed
// as ?token= on https://{customerSubdomain}/{uid}/manifest/video.m3u8.
// Note the token can't be bound to our user id — Cloudflare only checks
// sub/kid/exp — so subject binding only exists in the HMAC scheme.
func (s *Signer) cloudflareSignedURL(uid string, expiresAt time.Time) (string, error) {
	key, err := parseRSAPrivateKey(s.CloudflareSigningKeyPEM)
	if err != nil {
		return "", fmt.Errorf("playback: cloudflare signing key: %w", err)
	}

	header := map[string]string{"alg": "RS256", "kid": s.CloudflareSigningKeyID}
	claims := map[string]interface{}{
		"sub": uid,
		"kid": s.CloudflareSigningKeyID,
		"exp": expiresAt.Unix(),
		"nbf": s.now().Add(-time.Minute).Unix(), // small skew allowance
	}
	token, err := signRS256JWT(header, claims, key)
	if err != nil {
		return "", err
	}

	subdomain := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(
		s.CloudflareCustomerSubdomain, "https://"), "http://"), "/")
	return fmt.Sprintf("https://%s/%s/manifest/video.m3u8?token=%s", subdomain, uid, token), nil
}

func signRS256JWT(header, claims interface{}, key *rsa.PrivateKey) (string, error) {
	headerJSON, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	claimsJSON, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerJSON) + "." +
		base64.RawURLEncoding.EncodeToString(claimsJSON)

	digest := sha256.Sum256([]byte(signingInput))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("playback: sign JWT: %w", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

// parseRSAPrivateKey accepts the key as Cloudflare hands it out — the
// signing-key API returns the PEM base64-encoded — or as a raw PEM block,
// in either PKCS#8 or PKCS#1 form.
func parseRSAPrivateKey(raw string) (*rsa.PrivateKey, error) {
	raw = strings.TrimSpace(raw)
	der := []byte(nil)

	if strings.Contains(raw, "BEGIN") {
		block, _ := pem.Decode([]byte(raw))
		if block == nil {
			return nil, errors.New("could not decode PEM block")
		}
		der = block.Bytes
	} else {
		// Base64-of-PEM (Cloudflare's format) or base64-of-DER.
		decoded, err := decodeBase64Loose(raw)
		if err != nil {
			return nil, fmt.Errorf("key is neither PEM nor base64: %w", err)
		}
		if block, _ := pem.Decode(decoded); block != nil {
			der = block.Bytes
		} else {
			der = decoded
		}
	}

	if parsed, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		key, ok := parsed.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("signing key is not RSA")
		}
		return key, nil
	}
	return x509.ParsePKCS1PrivateKey(der)
}

func decodeBase64Loose(s string) ([]byte, error) {
	// Env vars mangle newlines and padding; try the common alphabets.
	s = strings.Join(strings.Fields(s), "")
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding,
		base64.URLEncoding, base64.RawURLEncoding,
	} {
		if decoded, err := enc.DecodeString(s); err == nil {
			return decoded, nil
		}
	}
	return nil, errors.New("invalid base64")
}
