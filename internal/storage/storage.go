// Package storage is the one S3-compatible object-storage client the
// API uses (Cloudflare R2 in production, any S3 endpoint in tests).
// It covers exactly what creator uploads and file playback need:
// presigned PUT (browser uploads straight to the bucket), presigned
// GET (short-lived playback/poster URLs), HEAD (confirm an upload
// really landed, with its real size/type) and DELETE.
//
// SigV4 is implemented with the standard library only, like the
// original upload presign it replaces — no AWS SDK dependency for
// four operations. Path-style addressing ({endpoint}/{bucket}/{key})
// is what R2 expects. The endpoint may itself carry a path prefix —
// Supabase Storage is https://<ref>.storage.supabase.co/storage/v1/s3
// — and that prefix is part of every request URL and of the SigV4
// canonical URI; dropping it 404s every operation.
package storage

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ErrNotFound is returned by Head when the object does not exist.
var ErrNotFound = errors.New("storage: object not found")

// ErrNotConfigured is returned when endpoint/bucket/keys are missing.
var ErrNotConfigured = errors.New("storage: not configured")

type Client struct {
	Endpoint   string // e.g. https://<account>.r2.cloudflarestorage.com or https://<ref>.storage.supabase.co/storage/v1/s3
	Region     string // "auto" for R2; the project region (e.g. eu-west-1) for Supabase
	Bucket     string
	AccessKey  string
	SecretKey  string
	PublicBase string // optional public CDN base (posters/covers only)

	// HTTPClient performs HEAD/DELETE; nil means a 15s-timeout default.
	// Tests point Endpoint at a fake S3 (httptest) instead.
	HTTPClient *http.Client
	// Now is a clock override for tests; nil means time.Now.
	Now func() time.Time
}

func (c *Client) Configured() bool {
	return c != nil && c.Endpoint != "" && c.Bucket != "" &&
		c.AccessKey != "" && c.SecretKey != ""
}

func (c *Client) now() time.Time {
	if c != nil && c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}

func (c *Client) region() string {
	if c.Region == "" {
		return "auto"
	}
	return c.Region
}

func (c *Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 15 * time.Second}
}

// parseEndpoint validates the configured endpoint. A trailing slash
// is fine (canonicalURI trims it); scheme and host are required.
func (c *Client) parseEndpoint() (*url.URL, error) {
	endpoint, err := url.Parse(strings.TrimSpace(c.Endpoint))
	if err != nil || endpoint.Host == "" ||
		(endpoint.Scheme != "http" && endpoint.Scheme != "https") {
		return nil, fmt.Errorf("storage: bad endpoint %q", c.Endpoint)
	}
	return endpoint, nil
}

// canonicalURI is the SigV4 canonical URI for one object: the
// endpoint's own path prefix ("/storage/v1/s3" on Supabase, empty on
// R2) followed by path-style /{bucket}/{key}, each segment encoded
// once. The same string is the request URL path, so what is signed
// is exactly what is sent.
func (c *Client) canonicalURI(endpoint *url.URL, objectKey string) string {
	prefix := strings.TrimRight(endpoint.EscapedPath(), "/")
	return prefix + "/" + uriEncodePath(c.Bucket+"/"+objectKey)
}

// PublicURL is the unsigned CDN URL for an object, or "" when no
// public base is configured. Only posters/covers should use it: a
// public base makes every key in the bucket readable by anyone who
// learns the key, so paid audio/video always goes through PresignGet.
func (c *Client) PublicURL(objectKey string) string {
	if c == nil || c.PublicBase == "" || objectKey == "" {
		return ""
	}
	return strings.TrimSuffix(c.PublicBase, "/") + "/" + uriEncodePath(objectKey)
}

// PresignPut returns a short-lived PUT URL for one object key. The
// content-type is inside the signature, so the browser must send
// exactly that Content-Type header. Declared size cannot be enforced
// by a presigned PUT — Confirm's HEAD check is the enforcement point.
func (c *Client) PresignPut(objectKey, contentType string, ttl time.Duration) (string, error) {
	return c.presign(http.MethodPut, objectKey, contentType, ttl)
}

// PresignGet returns a short-lived GET URL (signed playback/poster).
// Only the host header is signed, so the browser may add a Range
// header for seeking without breaking the signature — R2/S3 answer
// Range requests on presigned GETs natively (206 + Content-Range),
// which is what makes audio seeking work with no proxying. The
// bucket CORS policy must allow Range and expose Content-Range/
// Accept-Ranges/Content-Length (see .env.example).
func (c *Client) PresignGet(objectKey string, ttl time.Duration) (string, error) {
	return c.presign(http.MethodGet, objectKey, "", ttl)
}

func (c *Client) presign(method, objectKey, contentType string, ttl time.Duration) (string, error) {
	if !c.Configured() {
		return "", ErrNotConfigured
	}
	endpoint, err := c.parseEndpoint()
	if err != nil {
		return "", err
	}
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	if ttl > 7*24*time.Hour {
		ttl = 7 * 24 * time.Hour // SigV4 query-signing maximum
	}
	now := c.now()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	credentialScope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, c.region())

	signedHeaders := "host"
	canonicalHeaders := "host:" + endpoint.Host + "\n"
	if contentType != "" {
		signedHeaders = "content-type;host"
		canonicalHeaders = "content-type:" + contentType + "\n" + canonicalHeaders
	}

	canonicalURI := c.canonicalURI(endpoint, objectKey)
	query := url.Values{
		"X-Amz-Algorithm":     {"AWS4-HMAC-SHA256"},
		"X-Amz-Credential":    {c.AccessKey + "/" + credentialScope},
		"X-Amz-Date":          {amzDate},
		"X-Amz-Expires":       {fmt.Sprintf("%d", int(ttl.Seconds()))},
		"X-Amz-SignedHeaders": {signedHeaders},
	}
	canonicalQuery := canonicalQueryString(query)

	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		signedHeaders,
		"UNSIGNED-PAYLOAD", // presigned URLs can't hash a body we haven't seen
	}, "\n")

	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credentialScope,
		sha256Hex(canonicalRequest),
	}, "\n")

	signature := hex.EncodeToString(hmacSHA256(signingKey(c.SecretKey, dateStamp, c.region()), stringToSign))

	return endpoint.Scheme + "://" + endpoint.Host + canonicalURI +
		"?" + canonicalQuery + "&X-Amz-Signature=" + signature, nil
}

// ObjectInfo is what HEAD reports about a stored object.
type ObjectInfo struct {
	SizeBytes   int64
	ContentType string
	ETag        string
}

// Head asks storage whether the object exists and what actually
// landed (real size + stored content-type). This is the confirm
// step: client-declared size/type at presign time are not trusted.
func (c *Client) Head(ctx context.Context, objectKey string) (*ObjectInfo, error) {
	resp, err := c.doSigned(ctx, http.MethodHead, objectKey)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, ErrNotFound
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return nil, fmt.Errorf("storage: HEAD %s: status %d", objectKey, resp.StatusCode)
	}
	size, _ := strconv.ParseInt(resp.Header.Get("Content-Length"), 10, 64)
	return &ObjectInfo{
		SizeBytes:   size,
		ContentType: strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0])),
		ETag:        strings.Trim(resp.Header.Get("ETag"), `"`),
	}, nil
}

// Delete removes one object. S3/R2 DELETE is idempotent: deleting a
// missing key succeeds, which is what file cleanup wants.
func (c *Client) Delete(ctx context.Context, objectKey string) error {
	resp, err := c.doSigned(ctx, http.MethodDelete, objectKey)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("storage: DELETE %s: status %d", objectKey, resp.StatusCode)
	}
	return nil
}

// doSigned performs a header-signed (Authorization: AWS4-HMAC-SHA256)
// server-to-storage request. Payload is empty for HEAD/DELETE, so the
// payload hash is the well-known empty-string hash.
func (c *Client) doSigned(ctx context.Context, method, objectKey string) (*http.Response, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}
	endpoint, err := c.parseEndpoint()
	if err != nil {
		return nil, err
	}
	now := c.now()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	credentialScope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, c.region())
	canonicalURI := c.canonicalURI(endpoint, objectKey)
	payloadHash := sha256Hex("")

	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI,
		"", // no query string
		"host:" + endpoint.Host + "\n" +
			"x-amz-content-sha256:" + payloadHash + "\n" +
			"x-amz-date:" + amzDate + "\n",
		"host;x-amz-content-sha256;x-amz-date",
		payloadHash,
	}, "\n")
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256", amzDate, credentialScope, sha256Hex(canonicalRequest),
	}, "\n")
	signature := hex.EncodeToString(hmacSHA256(signingKey(c.SecretKey, dateStamp, c.region()), stringToSign))

	reqURL := endpoint.Scheme + "://" + endpoint.Host + canonicalURI
	req, err := http.NewRequestWithContext(ctx, method, reqURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	req.Header.Set("Authorization", fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=%s",
		c.AccessKey, credentialScope, signature))
	return c.httpClient().Do(req)
}

// signingKey derives the SigV4 signing key: HMAC chain over
// date -> region -> service -> "aws4_request", seeded with "AWS4"+secret.
func signingKey(secret, dateStamp, region string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, "s3")
	return hmacSHA256(kService, "aws4_request")
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// canonicalQueryString sorts params by name and URI-encodes names/values
// the SigV4 way (unreserved chars only, space as %20 not +).
func canonicalQueryString(values url.Values) string {
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		for _, v := range values[k] {
			parts = append(parts, uriEncode(k)+"="+uriEncode(v))
		}
	}
	return strings.Join(parts, "&")
}

// uriEncodePath encodes each path segment but keeps the slashes.
func uriEncodePath(path string) string {
	segments := strings.Split(path, "/")
	for i, seg := range segments {
		segments[i] = uriEncode(seg)
	}
	return strings.Join(segments, "/")
}

// uriEncode is RFC 3986 encoding with only unreserved characters left
// alone — stricter than url.QueryEscape (which leaves some marks and
// turns space into +), and SigV4 cares about the difference.
func uriEncode(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
