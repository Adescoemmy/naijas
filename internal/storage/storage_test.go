package storage

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testClient(endpoint string) *Client {
	return &Client{
		Endpoint:  endpoint,
		Region:    "auto",
		Bucket:    "naija-media",
		AccessKey: "AKIDEXAMPLE",
		SecretKey: "secret-example",
		Now:       func() time.Time { return time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC) },
	}
}

func TestPresignPutDeterministic(t *testing.T) {
	c := testClient("https://acct.r2.cloudflarestorage.com")
	first, err := c.PresignPut("uploads/creator-1/audio/abc-track one.mp3", "audio/mpeg", 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	second, err := c.PresignPut("uploads/creator-1/audio/abc-track one.mp3", "audio/mpeg", 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("same inputs must sign identically:\n%s\n%s", first, second)
	}
	// Path-style, with the space in the key %20-encoded (SigV4 style).
	if !strings.Contains(first, "/naija-media/uploads/creator-1/audio/abc-track%20one.mp3?") {
		t.Fatalf("unexpected path in %s", first)
	}
	u, err := url.Parse(first)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	for key, want := range map[string]string{
		"X-Amz-Algorithm":     "AWS4-HMAC-SHA256",
		"X-Amz-Credential":    "AKIDEXAMPLE/20261228/auto/s3/aws4_request",
		"X-Amz-Date":          "20261228T100000Z",
		"X-Amz-Expires":       "900",
		"X-Amz-SignedHeaders": "content-type;host",
	} {
		if got := q.Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if sig := q.Get("X-Amz-Signature"); len(sig) != 64 {
		t.Errorf("signature = %q, want 64 hex chars", sig)
	}

	other := testClient("https://acct.r2.cloudflarestorage.com")
	other.SecretKey = "different-secret"
	otherURL, err := other.PresignPut("uploads/creator-1/audio/abc-track one.mp3", "audio/mpeg", 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if otherURL == first {
		t.Fatal("signature did not change with the secret")
	}
}

// Host-only signing is what makes seeking work: the browser can add
// a Range header to the presigned GET without breaking the signature,
// and R2/S3 answer the range natively.
func TestPresignGetSignsHostOnly(t *testing.T) {
	c := testClient("https://acct.r2.cloudflarestorage.com")
	signed, err := c.PresignGet("uploads/creator-1/video/clip.mp4", 2*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Query().Get("X-Amz-SignedHeaders"); got != "host" {
		t.Fatalf("signed headers = %q, want host", got)
	}
	if got := u.Query().Get("X-Amz-Expires"); got != "7200" {
		t.Fatalf("expires = %q, want 7200", got)
	}
}

// Supabase Storage's S3 endpoint carries a path prefix
// (/storage/v1/s3). Presigned URLs must keep it — in the URL and in
// the signature — or every upload/playback 404s. A trailing slash on
// the configured endpoint must not double up either.
func TestPresignKeepsEndpointPathPrefix(t *testing.T) {
	for _, endpoint := range []string{
		"https://projref.storage.supabase.co/storage/v1/s3",
		"https://projref.storage.supabase.co/storage/v1/s3/",
	} {
		c := testClient(endpoint)
		c.Region = "eu-west-1" // Supabase signs with the project region, not "auto"
		put, err := c.PresignPut("uploads/c1/poster/cover one.jpg", "image/jpeg", 15*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(put)
		if err != nil {
			t.Fatal(err)
		}
		if want := "/storage/v1/s3/naija-media/uploads/c1/poster/cover%20one.jpg"; u.EscapedPath() != want {
			t.Errorf("endpoint %q: put path = %q, want %q", endpoint, u.EscapedPath(), want)
		}
		if got, want := u.Query().Get("X-Amz-Credential"),
			"AKIDEXAMPLE/20261228/eu-west-1/s3/aws4_request"; got != want {
			t.Errorf("credential = %q, want %q", got, want)
		}
		get, err := c.PresignGet("uploads/c1/audio/track.mp3", time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(get, "/storage/v1/s3/naija-media/uploads/c1/audio/track.mp3?") {
			t.Errorf("endpoint %q: get URL lost the prefix: %s", endpoint, get)
		}
	}

	// The prefix is inside the signature: the same object signed
	// against a bare host must not produce the same signature.
	prefixed := testClient("https://projref.storage.supabase.co/storage/v1/s3")
	bare := testClient("https://projref.storage.supabase.co")
	pURL, err := prefixed.PresignGet("uploads/c1/audio/track.mp3", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	bURL, err := bare.PresignGet("uploads/c1/audio/track.mp3", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pSig := mustQuery(t, pURL).Get("X-Amz-Signature")
	bSig := mustQuery(t, bURL).Get("X-Amz-Signature")
	if pSig == "" || pSig == bSig {
		t.Fatalf("prefix not signed: prefixed sig %q, bare sig %q", pSig, bSig)
	}
}

func mustQuery(t *testing.T, raw string) url.Values {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

// fakeS3 is a minimal in-memory S3: HEAD/DELETE with header signing
// present, keyed by path. It records what the client actually sent.
// prefix simulates a path-prefixed endpoint (Supabase /storage/v1/s3):
// requests without it 404, like the real service.
type fakeS3 struct {
	objects map[string]ObjectInfo
	deleted []string
	auth    []string
	paths   []string
	prefix  string
}

func (f *fakeS3) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.auth = append(f.auth, r.Header.Get("Authorization"))
		f.paths = append(f.paths, r.URL.Path)
		path := r.URL.Path
		if f.prefix != "" {
			if !strings.HasPrefix(path, f.prefix+"/") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			path = strings.TrimPrefix(path, f.prefix)
		}
		key := strings.TrimPrefix(path, "/naija-media/")
		switch r.Method {
		case http.MethodHead:
			info, ok := f.objects[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", info.ContentType)
			w.Header().Set("Content-Length", strconv.FormatInt(info.SizeBytes, 10))
			w.Header().Set("ETag", `"`+info.ETag+`"`)
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			delete(f.objects, key)
			f.deleted = append(f.deleted, key)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
}

func TestHeadAndDeleteAgainstFakeS3(t *testing.T) {
	fake := &fakeS3{objects: map[string]ObjectInfo{
		"uploads/c1/audio/track.mp3": {SizeBytes: 12345, ContentType: "audio/mpeg", ETag: "abc123"},
	}}
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	c := testClient(server.URL)

	info, err := c.Head(context.Background(), "uploads/c1/audio/track.mp3")
	if err != nil {
		t.Fatal(err)
	}
	if info.SizeBytes != 12345 || info.ContentType != "audio/mpeg" || info.ETag != "abc123" {
		t.Fatalf("head = %+v", info)
	}
	if _, err := c.Head(context.Background(), "uploads/c1/audio/missing.mp3"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing head err = %v, want ErrNotFound", err)
	}
	if err := c.Delete(context.Background(), "uploads/c1/audio/track.mp3"); err != nil {
		t.Fatal(err)
	}
	if len(fake.deleted) != 1 || fake.deleted[0] != "uploads/c1/audio/track.mp3" {
		t.Fatalf("deleted = %v", fake.deleted)
	}
	// Every server-side request must carry a SigV4 Authorization header.
	for _, auth := range fake.auth {
		if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/") ||
			!strings.Contains(auth, "Signature=") {
			t.Fatalf("bad authorization header %q", auth)
		}
	}
}

// HEAD/DELETE (upload confirm + cleanup) must also keep the
// endpoint path prefix; the fake 404s without it, as Supabase does.
func TestHeadAndDeleteKeepEndpointPathPrefix(t *testing.T) {
	fake := &fakeS3{
		prefix: "/storage/v1/s3",
		objects: map[string]ObjectInfo{
			"uploads/c1/audio/track.mp3": {SizeBytes: 999, ContentType: "audio/mpeg", ETag: "xyz"},
		},
	}
	server := httptest.NewServer(fake.handler())
	defer server.Close()
	// Trailing slash on purpose: must not become //naija-media.
	c := testClient(server.URL + "/storage/v1/s3/")

	info, err := c.Head(context.Background(), "uploads/c1/audio/track.mp3")
	if err != nil {
		t.Fatal(err)
	}
	if info.SizeBytes != 999 {
		t.Fatalf("head = %+v", info)
	}
	if err := c.Delete(context.Background(), "uploads/c1/audio/track.mp3"); err != nil {
		t.Fatal(err)
	}
	if len(fake.deleted) != 1 || fake.deleted[0] != "uploads/c1/audio/track.mp3" {
		t.Fatalf("deleted = %v", fake.deleted)
	}
	for _, p := range fake.paths {
		if want := "/storage/v1/s3/naija-media/uploads/c1/audio/track.mp3"; p != want {
			t.Errorf("request path = %q, want %q", p, want)
		}
	}
}

func TestNotConfigured(t *testing.T) {
	var c *Client
	if c.Configured() {
		t.Fatal("nil client must not be configured")
	}
	empty := &Client{}
	if _, err := empty.PresignGet("uploads/x.mp3", time.Hour); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("err = %v, want ErrNotConfigured", err)
	}
	if got := empty.PublicURL("uploads/x.jpg"); got != "" {
		t.Fatalf("public URL = %q, want empty", got)
	}
}

func TestPublicURL(t *testing.T) {
	c := testClient("https://acct.r2.cloudflarestorage.com")
	c.PublicBase = "https://media.example.com/"
	if got, want := c.PublicURL("uploads/c1/poster/my cover.jpg"),
		"https://media.example.com/uploads/c1/poster/my%20cover.jpg"; got != want {
		t.Fatalf("public URL = %q, want %q", got, want)
	}
}
