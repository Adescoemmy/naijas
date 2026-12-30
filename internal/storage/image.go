package storage

import (
	"net/url"
	"strings"
	"time"
)

// Canonical image storage (see migrations/007_image_urls.sql):
//
//   - An uploaded image is stored in its *_url column as the bare
//     object key ("uploads/<owner-id>/<kind>/<file>"), never as a
//     public or signed URL — those expire or change with config.
//     media_assets/albums additionally keep cover_object_key.
//   - An external https URL is stored as-is only where the server
//     itself set it (the Google OAuth profile picture). User-supplied
//     image fields must be the caller's own uploaded key/URL and are
//     normalised back to the key before saving.
//   - Responses resolve the stored value at read time through
//     ResolveImageURL: public base when configured, else a signed
//     GET, else nil. A bare key or a dead Stitch URL never goes out.

// ImageURLTTL is how long a signed image GET stays valid. Covers and
// avatars are artwork, not paid media, so a day keeps catalog pages
// from re-signing on every render (same choice the media cover
// resolver already made).
const ImageURLTTL = 24 * time.Hour

// IsUploadKey reports whether a stored value is one of our object keys.
func IsUploadKey(value string) bool {
	value = strings.TrimSpace(value)
	return strings.HasPrefix(value, "uploads/") && len(value) > len("uploads/")
}

// IsDeadImageURL reports whether a URL is a dead Google Stitch asset.
// Stitch exports point at lh3.googleusercontent.com/aida-public/… and
// those links rot. A real Google OAuth avatar is also on
// lh3.googleusercontent.com but under /a/…, so only the aida path is
// dead — filtering the whole host would break Google sign-in avatars.
func IsDeadImageURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	path := strings.ToLower(parsed.Path)
	if strings.Contains(path, "aida-public") || strings.Contains(path, "/aida/") ||
		strings.HasSuffix(path, "/aida") {
		return true
	}
	return strings.HasSuffix(host, "googleusercontent.com") &&
		strings.Contains(path, "aida")
}

// ExtractUploadKey pulls the object key out of a value a client sends
// back: the bare key itself, our public-base URL for it, or a signed
// GET we issued for it (endpoint/{bucket}/{key}?X-Amz-…). Anything
// else — an arbitrary external URL, a dead Stitch link, a relative
// path — returns "" so callers can reject it instead of storing it.
func (c *Client) ExtractUploadKey(value string) string {
	value = strings.TrimSpace(value)
	if IsUploadKey(value) {
		return value
	}
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") ||
		parsed.Host == "" || IsDeadImageURL(value) {
		return ""
	}
	// Only URLs on our own public base or storage endpoint can name
	// one of our objects; an uploads/… path on someone else's host
	// is not our upload.
	if !c.ownsHost(parsed) {
		return ""
	}
	path := strings.TrimPrefix(parsed.EscapedPath(), "/")
	if unescaped, err := url.PathUnescape(path); err == nil {
		path = unescaped
	}
	// Signed GETs are path-style: {endpoint}/{bucket}/{key}.
	if c != nil && c.Bucket != "" {
		path = strings.TrimPrefix(path, c.Bucket+"/")
	}
	// A public base may itself carry a path prefix.
	if base := c.publicBasePath(); base != "" {
		path = strings.TrimPrefix(path, strings.TrimPrefix(base, "/")+"/")
	}
	if IsUploadKey(path) {
		return path
	}
	return ""
}

func (c *Client) ownsHost(parsed *url.URL) bool {
	if c == nil {
		return false
	}
	for _, raw := range []string{c.PublicBase, c.Endpoint} {
		if raw == "" {
			continue
		}
		base, err := url.Parse(strings.TrimSuffix(raw, "/"))
		if err == nil && base.Host != "" &&
			strings.EqualFold(base.Host, parsed.Host) {
			return true
		}
	}
	return false
}

func (c *Client) publicBasePath() string {
	if c == nil || c.PublicBase == "" {
		return ""
	}
	base, err := url.Parse(strings.TrimSuffix(c.PublicBase, "/"))
	if err != nil {
		return ""
	}
	return base.Path
}

// resolveKey turns an object key into a displayable URL: public base
// first (it needs no credentials, so it works even before the R2 keys
// are set), else a signed GET, else nil — never the bare key.
func (c *Client) resolveKey(key string) *string {
	if public := c.PublicURL(key); public != "" {
		return &public
	}
	if c.Configured() {
		if signed, err := c.PresignGet(key, ImageURLTTL); err == nil {
			return &signed
		}
	}
	return nil
}

// ResolveImageURL turns a stored *_url value into what a response may
// carry, or nil when there is nothing displayable:
//
//   - nil/empty, a dead Stitch URL, or a non-URL bare string → nil
//   - an upload key (or our own public/signed URL for one, stored by
//     older code) → public-base URL, else signed GET, else nil
//   - any other http(s) URL (e.g. a Google OAuth avatar) → as stored
//
// Nil-receiver safe: an unwired repository still filters dead URLs
// and bare keys instead of leaking them.
func (c *Client) ResolveImageURL(stored *string) *string {
	if stored == nil {
		return nil
	}
	value := strings.TrimSpace(*stored)
	if value == "" || IsDeadImageURL(value) {
		return nil
	}
	if key := c.ExtractUploadKey(value); key != "" {
		return c.resolveKey(key)
	}
	if IsUploadKey(value) {
		// Bare key but no client to resolve it with (nil receiver
		// reaches here because ExtractUploadKey needs no client for
		// keys — kept for clarity if that ever changes).
		return c.resolveKey(value)
	}
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") ||
		parsed.Host == "" {
		return nil // relative path, data:, javascript:, junk
	}
	return &value
}

// ResolveImage is ResolveImageURL for rows that keep the upload key in
// its own column (media_assets.cover_object_key, albums likewise):
// the key wins, because cover_url may hold a stale public URL from
// before the canonical-key convention.
func (c *Client) ResolveImage(stored, objectKey *string) *string {
	if objectKey != nil && IsUploadKey(*objectKey) {
		return c.resolveKey(strings.TrimSpace(*objectKey))
	}
	return c.ResolveImageURL(stored)
}
