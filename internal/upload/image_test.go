package upload

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/storage"
)

func TestValidateDeclaredImageKinds(t *testing.T) {
	limits := Limits{}
	cases := []struct {
		kind, filename, contentType string
		size                        int64
		wantKind, wantCode          string
	}{
		{"avatar", "me.png", "image/png", 1 << 20, KindAvatar, ""},
		{"profile_picture", "me.jpg", "image/jpeg", 1 << 20, KindAvatar, ""},
		{"avatar", "me.png", "image/png", 6 << 20, "", "FILE_TOO_LARGE"},
		{"banner", "wide.webp", "image/webp", 9 << 20, KindBanner, ""},
		{"banner", "wide.webp", "image/webp", 11 << 20, "", "FILE_TOO_LARGE"},
		{"album_cover", "art.png", "image/png", 15 << 20, KindAlbumCover, ""},
		{"playlist_cover", "art.gif", "image/gif", 15 << 20, KindPlaylistCover, ""},
		{"gift_icon", "rose.webp", "image/webp", 1 << 20, KindGiftIcon, ""},
		{"gift_icon", "rose.webp", "image/webp", 3 << 20, "", "FILE_TOO_LARGE"},
		{"event_poster", "poster.jpg", "image/jpeg", 15 << 20, KindPoster, ""},
		// SVG is script-bearing markup; never an image upload.
		{"avatar", "me.svg", "image/svg+xml", 100, "", "UNSUPPORTED_FILE_TYPE"},
		// An image kind cannot carry audio bytes and vice versa.
		{"avatar", "song.mp3", "audio/mpeg", 100, "", "KIND_TYPE_MISMATCH"},
		{"audio", "me.png", "image/png", 100, "", "KIND_TYPE_MISMATCH"},
	}
	for _, tc := range cases {
		kind, _, err := limits.ValidateDeclared(tc.kind, tc.filename, tc.contentType, tc.size)
		if tc.wantCode == "" {
			if err != nil || kind != tc.wantKind {
				t.Errorf("%s/%s: kind=%q err=%v, want %q", tc.kind, tc.filename, kind, err, tc.wantKind)
			}
			continue
		}
		var ve *ValidationError
		if err == nil || !asValidation(err, &ve) || ve.Code != tc.wantCode {
			t.Errorf("%s/%s: err=%v, want code %s", tc.kind, tc.filename, err, tc.wantCode)
		}
	}
}

// presignAs runs one presign request through a handler as userID.
func presignAs(t *testing.T, h *Handler, userID uuid.UUID, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/uploads/presign", strings.NewReader(body))
	req = req.WithContext(context.WithValue(req.Context(), middleware.ContextKeyUserID, userID))
	rec := httptest.NewRecorder()
	h.Presign(rec, req)
	return rec
}

func TestPresignImageOnlyAndGiftIconGate(t *testing.T) {
	userID := uuid.New()
	fake := &fakeS3{objects: map[string]storage.ObjectInfo{}}
	service := testService(t, fake, newFakeStore())

	// Generic (non-creator) handler: avatar yes, audio no, gift no.
	generic := &Handler{Service: service, ImageOnly: true}
	rec := presignAs(t, generic, userID,
		`{"filename":"me.png","content_type":"image/png","size_bytes":1000,"kind":"avatar"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("avatar presign = %d %s", rec.Code, rec.Body.String())
	}
	var presigned presignResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &presigned); err != nil {
		t.Fatal(err)
	}
	if presigned.Kind != KindAvatar ||
		!strings.HasPrefix(presigned.ObjectKey, "uploads/"+userID.String()+"/avatar/") {
		t.Fatalf("presigned = %+v", presigned)
	}
	rec = presignAs(t, generic, userID,
		`{"filename":"song.mp3","content_type":"audio/mpeg","size_bytes":1000,"kind":"audio"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("audio on image-only = %d %s", rec.Code, rec.Body.String())
	}
	rec = presignAs(t, generic, userID,
		`{"filename":"rose.webp","content_type":"image/webp","size_bytes":1000,"kind":"gift_icon"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("gift icon on generic = %d %s", rec.Code, rec.Body.String())
	}

	// Admin handler may presign gift icons.
	admin := &Handler{Service: service, ImageOnly: true, AllowGiftIcon: true}
	rec = presignAs(t, admin, userID,
		`{"filename":"rose.webp","content_type":"image/webp","size_bytes":1000,"kind":"gift_icon"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin gift presign = %d %s", rec.Code, rec.Body.String())
	}
}

func TestVerifyImageRefAndImageField(t *testing.T) {
	ownerID := uuid.New()
	otherID := uuid.New()
	key := "uploads/" + ownerID.String() + "/avatar/abc-me.png"
	fake := &fakeS3{objects: map[string]storage.ObjectInfo{
		key: {SizeBytes: 1234, ContentType: "image/png"},
	}}
	service := testService(t, fake, newFakeStore())
	service.Storage.PublicBase = "https://cdn.example.com"
	ctx := context.Background()

	// Bare key, public URL and signed display URL all attach.
	for _, ref := range []string{key, "https://cdn.example.com/" + key} {
		verified, err := service.VerifyImageRef(ctx, ownerID, ref)
		if err != nil || verified.ObjectKey != key || verified.DisplayURL == "" {
			t.Fatalf("VerifyImageRef(%q) = %+v, %v", ref, verified, err)
		}
	}
	// Someone else's key, external and dead URLs are rejected.
	for _, ref := range []string{
		"uploads/" + otherID.String() + "/avatar/x.png",
		"https://images.example.com/me.png",
		"https://lh3.googleusercontent.com/aida-public/dead",
		"https://lh3.googleusercontent.com/a/google-avatar",
		"",
	} {
		if _, err := service.VerifyImageRef(ctx, ownerID, ref); err == nil {
			t.Errorf("VerifyImageRef(%q) succeeded, want rejection", ref)
		}
	}

	// ImageField: omitted = unchanged, "" = clear, echo = unchanged,
	// own upload = stored key.
	if got, err := service.ImageField(ctx, ownerID, nil, nil); got != nil || err != nil {
		t.Errorf("omitted field = %v, %v", got, err)
	}
	empty := ""
	if got, err := service.ImageField(ctx, ownerID, &empty, nil); err != nil || got == nil || *got != "" {
		t.Errorf("clear field = %v, %v", got, err)
	}
	google := "https://lh3.googleusercontent.com/a/google-avatar"
	if got, err := service.ImageField(ctx, ownerID, &google, &google); got != nil || err != nil {
		t.Errorf("echoed current = %v, %v, want no-op", got, err)
	}
	if got, err := service.ImageField(ctx, ownerID, &key, &google); err != nil || got == nil || *got != key {
		t.Errorf("own upload = %v, %v, want stored key", got, err)
	}
}
