package storage

import (
	"strings"
	"testing"
)

func strptr(s string) *string { return &s }

const testKey = "uploads/11111111-1111-1111-1111-111111111111/avatar/abc-me.png"

func TestResolveImageURLPublicBase(t *testing.T) {
	c := &Client{PublicBase: "https://cdn.example.com/"}
	got := c.ResolveImageURL(strptr(testKey))
	if got == nil || *got != "https://cdn.example.com/"+testKey {
		t.Fatalf("key with public base = %v", got)
	}
	// Public base alone (no R2 credentials yet) still resolves.
	if !c.Configured() && got == nil {
		t.Fatal("public base should resolve without credentials")
	}
}

func TestResolveImageURLSignedFallback(t *testing.T) {
	c := &Client{Endpoint: "https://acct.r2.cloudflarestorage.com",
		Bucket: "media", AccessKey: "ak", SecretKey: "sk"}
	got := c.ResolveImageURL(strptr(testKey))
	if got == nil || !strings.Contains(*got, "/media/"+testKey+"?") ||
		!strings.Contains(*got, "X-Amz-Signature=") ||
		!strings.Contains(*got, "X-Amz-Expires=86400") {
		t.Fatalf("key without public base = %v, want 24h signed GET", got)
	}
}

func TestResolveImageURLUnconfiguredKeyIsNil(t *testing.T) {
	var nilClient *Client
	for _, c := range []*Client{nil, {}, nilClient} {
		if got := c.ResolveImageURL(strptr(testKey)); got != nil {
			t.Fatalf("unconfigured client leaked %q for a bare key", *got)
		}
	}
}

func TestResolveImageURLExternalPassesDeadFiltered(t *testing.T) {
	c := &Client{PublicBase: "https://cdn.example.com"}
	// A real Google OAuth avatar lives on lh3 too — it must pass.
	google := "https://lh3.googleusercontent.com/a/ACg8ocExample=s96-c"
	if got := c.ResolveImageURL(strptr(google)); got == nil || *got != google {
		t.Fatalf("google avatar = %v, want passthrough", got)
	}
	dead := []string{
		"https://lh3.googleusercontent.com/aida-public/AB6AXuExample",
		"https://lh3.googleusercontent.com/aida/AB6AXuExample",
		"",
		"   ",
		"/gifts/rose.webp",
		"images/poster.png",
		"data:image/png;base64,AAAA",
		"javascript:alert(1)",
	}
	for _, value := range dead {
		if got := c.ResolveImageURL(strptr(value)); got != nil {
			t.Fatalf("ResolveImageURL(%q) = %q, want nil", value, *got)
		}
	}
	if got := c.ResolveImageURL(nil); got != nil {
		t.Fatalf("nil stored = %v", got)
	}
}

func TestResolveImageURLStoredOwnURLReResolved(t *testing.T) {
	c := &Client{Endpoint: "https://acct.r2.cloudflarestorage.com",
		Bucket: "media", AccessKey: "ak", SecretKey: "sk",
		PublicBase: "https://cdn.example.com"}
	// Older rows stored the public URL; it resolves to the same URL.
	stored := "https://cdn.example.com/" + testKey
	if got := c.ResolveImageURL(strptr(stored)); got == nil || *got != stored {
		t.Fatalf("stored public URL = %v", got)
	}
	// An expired signed GET stored by older code is re-signed fresh
	// (here: upgraded to the public URL) instead of going out stale.
	stale := "https://acct.r2.cloudflarestorage.com/media/" + testKey +
		"?X-Amz-Expires=60&X-Amz-Signature=old"
	if got := c.ResolveImageURL(strptr(stale)); got == nil || *got != stored {
		t.Fatalf("stored signed URL = %v, want re-resolved %q", got, stored)
	}
}

func TestExtractUploadKey(t *testing.T) {
	c := &Client{Endpoint: "https://acct.r2.cloudflarestorage.com",
		Bucket: "media", PublicBase: "https://cdn.example.com/assets"}
	cases := map[string]string{
		testKey: testKey,
		"https://cdn.example.com/assets/" + testKey:              testKey,
		"https://acct.r2.cloudflarestorage.com/media/" + testKey: testKey,
		"https://evil.example.com/" + testKey:                    "",
		"https://lh3.googleusercontent.com/aida-public/AB6AXu":   "",
		"https://images.example.com/poster.png":                  "",
		"uploads/":                                               "",
		"":                                                       "",
		"https://cdn.example.com/assets/other/file.png":          "",
	}
	for in, want := range cases {
		if got := c.ExtractUploadKey(in); got != want {
			t.Errorf("ExtractUploadKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveImageKeyColumnWins(t *testing.T) {
	c := &Client{PublicBase: "https://cdn.example.com"}
	stale := "https://lh3.googleusercontent.com/aida-public/dead"
	got := c.ResolveImage(strptr(stale), strptr(testKey))
	if got == nil || *got != "https://cdn.example.com/"+testKey {
		t.Fatalf("cover with key column = %v", got)
	}
	// No key column: the stored value decides.
	if got := c.ResolveImage(strptr(stale), nil); got != nil {
		t.Fatalf("dead cover without key = %q, want nil", *got)
	}
}
