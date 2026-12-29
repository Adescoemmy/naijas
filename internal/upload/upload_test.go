package upload

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/storage"
)

// fakeStore is an in-memory uploads table.
type fakeStore struct {
	records map[string]*Record
}

func newFakeStore() *fakeStore { return &fakeStore{records: map[string]*Record{}} }

func (f *fakeStore) Create(_ context.Context, rec Record) error {
	copy := rec
	copy.Status = StatusPresigned
	f.records[rec.ObjectKey] = &copy
	return nil
}

func (f *fakeStore) FindByKey(_ context.Context, creatorID uuid.UUID, objectKey string) (*Record, error) {
	rec, ok := f.records[objectKey]
	if !ok || rec.CreatorID != creatorID {
		return nil, ErrNotFound
	}
	return rec, nil
}

func (f *fakeStore) MarkConfirmed(_ context.Context, objectKey string, actualSize int64) error {
	if rec, ok := f.records[objectKey]; ok {
		rec.Status = StatusConfirmed
		rec.ActualSizeBytes = &actualSize
	}
	return nil
}

func (f *fakeStore) MarkFailed(_ context.Context, objectKey string) error {
	if rec, ok := f.records[objectKey]; ok {
		rec.Status = StatusFailed
	}
	return nil
}

func (f *fakeStore) MarkRegistered(_ context.Context, objectKey string, assetID uuid.UUID) error {
	if rec, ok := f.records[objectKey]; ok {
		rec.Status = StatusRegistered
		rec.AssetID = &assetID
	}
	return nil
}

func (f *fakeStore) MarkRegisteredAlbum(_ context.Context, objectKey string, albumID uuid.UUID) error {
	if rec, ok := f.records[objectKey]; ok {
		rec.Status = StatusRegistered
	}
	return nil
}

func (f *fakeStore) MarkDeleted(_ context.Context, objectKey string) error {
	if rec, ok := f.records[objectKey]; ok {
		rec.Status = StatusDeleted
	}
	return nil
}

// fakeS3 serves HEAD/DELETE for a fixed object set and records deletes.
type fakeS3 struct {
	objects map[string]storage.ObjectInfo
	deleted []string
}

func (f *fakeS3) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/naija-media/")
		switch r.Method {
		case http.MethodHead:
			info, ok := f.objects[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", info.ContentType)
			w.Header().Set("Content-Length", strconv.FormatInt(info.SizeBytes, 10))
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			delete(f.objects, key)
			f.deleted = append(f.deleted, key)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
}

func testService(t *testing.T, fake *fakeS3, store Store) *Service {
	t.Helper()
	server := fake.server(t)
	t.Cleanup(server.Close)
	return &Service{
		Storage: &storage.Client{
			Endpoint: server.URL, Region: "auto", Bucket: "naija-media",
			AccessKey: "AKID", SecretKey: "secret",
		},
		Store: store,
	}
}

func TestValidateDeclared(t *testing.T) {
	limits := Limits{}
	cases := []struct {
		name        string
		kind        string
		filename    string
		contentType string
		size        int64
		wantKind    string
		wantCode    string
	}{
		{"mp3 music", "music", "track.mp3", "audio/mpeg", 5 << 20, KindAudio, ""},
		{"infer poster", "", "cover.png", "image/png", 1 << 20, KindPoster, ""},
		{"video as music", "music", "clip.mp4", "video/mp4", 5 << 20, "", "KIND_TYPE_MISMATCH"},
		{"poster too big", "poster", "cover.jpg", "image/jpeg", 21 << 20, "", "FILE_TOO_LARGE"},
		{"audio too big", "audio", "track.flac", "audio/flac", 201 << 20, "", "FILE_TOO_LARGE"},
		{"executable", "", "evil.exe", "application/octet-stream", 100, "", "UNSUPPORTED_FILE_TYPE"},
		{"extension lies", "audio", "track.mp4", "audio/mpeg", 100, "", "EXTENSION_MISMATCH"},
		{"zero size", "audio", "track.mp3", "audio/mpeg", 0, "", "INVALID_SIZE"},
		{"bad kind", "document", "a.mp3", "audio/mpeg", 100, "", "INVALID_KIND"},
	}
	for _, tc := range cases {
		kind, _, err := limits.ValidateDeclared(tc.kind, tc.filename, tc.contentType, tc.size)
		if tc.wantCode == "" {
			if err != nil || kind != tc.wantKind {
				t.Errorf("%s: kind=%q err=%v, want %q", tc.name, kind, err, tc.wantKind)
			}
			continue
		}
		var ve *ValidationError
		if err == nil || !asValidation(err, &ve) || ve.Code != tc.wantCode {
			t.Errorf("%s: err=%v, want code %s", tc.name, err, tc.wantCode)
		}
	}
}

func asValidation(err error, target **ValidationError) bool {
	ve, ok := err.(*ValidationError)
	if ok {
		*target = ve
	}
	return ok
}

func TestPresignConfirmDeleteFlow(t *testing.T) {
	creatorID := uuid.New()
	fake := &fakeS3{objects: map[string]storage.ObjectInfo{}}
	store := newFakeStore()
	handler := &Handler{Service: testService(t, fake, store)}

	// Presign a track.
	req := httptest.NewRequest(http.MethodPost, "/creator/uploads/presign",
		strings.NewReader(`{"filename":"my song.mp3","content_type":"audio/mpeg","size_bytes":5000000,"kind":"music"}`))
	req = req.WithContext(context.WithValue(req.Context(), middleware.ContextKeyUserID, creatorID))
	rec := httptest.NewRecorder()
	handler.Presign(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("presign status = %d body %s", rec.Code, rec.Body.String())
	}
	var presigned presignResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &presigned); err != nil {
		t.Fatal(err)
	}
	if presigned.Kind != KindAudio || !strings.HasPrefix(presigned.ObjectKey, "uploads/"+creatorID.String()+"/audio/") {
		t.Fatalf("presigned = %+v", presigned)
	}
	if store.records[presigned.ObjectKey] == nil {
		t.Fatal("presign did not record the upload")
	}

	// Confirm before the PUT lands: 404 UPLOAD_NOT_FOUND.
	confirm := func(key string, as uuid.UUID) *httptest.ResponseRecorder {
		body := `{"object_key":"` + key + `"}`
		r := httptest.NewRequest(http.MethodPost, "/creator/uploads/confirm", strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), middleware.ContextKeyUserID, as))
		w := httptest.NewRecorder()
		handler.Confirm(w, r)
		return w
	}
	if w := confirm(presigned.ObjectKey, creatorID); w.Code != http.StatusNotFound {
		t.Fatalf("confirm missing status = %d body %s", w.Code, w.Body.String())
	}

	// Simulate the browser PUT, then confirm succeeds with real size.
	fake.objects[presigned.ObjectKey] = storage.ObjectInfo{SizeBytes: 4999999, ContentType: "audio/mpeg"}
	w := confirm(presigned.ObjectKey, creatorID)
	if w.Code != http.StatusOK {
		t.Fatalf("confirm status = %d body %s", w.Code, w.Body.String())
	}
	var confirmed confirmResponse
	if err := json.Unmarshal(w.Body.Bytes(), &confirmed); err != nil {
		t.Fatal(err)
	}
	if confirmed.SizeBytes != 4999999 || confirmed.Status != StatusConfirmed {
		t.Fatalf("confirmed = %+v", confirmed)
	}

	// Another creator cannot confirm or delete this key.
	other := uuid.New()
	if w := confirm(presigned.ObjectKey, other); w.Code != http.StatusBadRequest {
		t.Fatalf("foreign confirm status = %d", w.Code)
	}

	// Delete the unregistered file: storage object + row.
	delReq := httptest.NewRequest(http.MethodDelete,
		"/creator/uploads?object_key="+presigned.ObjectKey, nil)
	delReq = delReq.WithContext(context.WithValue(delReq.Context(), middleware.ContextKeyUserID, creatorID))
	delRec := httptest.NewRecorder()
	handler.DeleteFile(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete status = %d body %s", delRec.Code, delRec.Body.String())
	}
	if len(fake.deleted) != 1 || store.records[presigned.ObjectKey].Status != StatusDeleted {
		t.Fatalf("deleted=%v status=%s", fake.deleted, store.records[presigned.ObjectKey].Status)
	}
}

func TestConfirmRejectsOversizedActualAndDeletesBytes(t *testing.T) {
	creatorID := uuid.New()
	key := "uploads/" + creatorID.String() + "/poster/huge.jpg"
	fake := &fakeS3{objects: map[string]storage.ObjectInfo{
		// Declared small at presign, actually 25 MiB: HEAD catches it.
		key: {SizeBytes: 25 << 20, ContentType: "image/jpeg"},
	}}
	store := newFakeStore()
	_ = store.Create(context.Background(), Record{
		CreatorID: creatorID, ObjectKey: key, Kind: KindPoster,
		Filename: "huge.jpg", ContentType: "image/jpeg", DeclaredSizeBytes: 100,
	})
	service := testService(t, fake, store)

	_, err := service.Verify(context.Background(), creatorID, key, KindPoster)
	var ve *ValidationError
	if !asValidation(err, &ve) || ve.Code != "FILE_TOO_LARGE" {
		t.Fatalf("err = %v, want FILE_TOO_LARGE", err)
	}
	if len(fake.deleted) != 1 {
		t.Fatalf("oversized bytes not deleted: %v", fake.deleted)
	}
	if store.records[key].Status != StatusFailed {
		t.Fatalf("status = %s, want failed", store.records[key].Status)
	}
}

func TestDeleteRegisteredFileRefused(t *testing.T) {
	creatorID := uuid.New()
	key := "uploads/" + creatorID.String() + "/audio/track.mp3"
	fake := &fakeS3{objects: map[string]storage.ObjectInfo{
		key: {SizeBytes: 100, ContentType: "audio/mpeg"},
	}}
	store := newFakeStore()
	_ = store.Create(context.Background(), Record{
		CreatorID: creatorID, ObjectKey: key, Kind: KindAudio,
		Filename: "track.mp3", ContentType: "audio/mpeg", DeclaredSizeBytes: 100,
	})
	service := testService(t, fake, store)
	service.MarkRegistered(context.Background(), key, uuid.New())

	err := service.DeleteFile(context.Background(), creatorID, key)
	var ve *ValidationError
	if !asValidation(err, &ve) || ve.Code != "ALREADY_REGISTERED" {
		t.Fatalf("err = %v, want ALREADY_REGISTERED", err)
	}
	if len(fake.deleted) != 0 {
		t.Fatal("registered file bytes must not be deleted here")
	}
}

func TestPresignNotConfigured(t *testing.T) {
	h := &Handler{Service: &Service{}}
	req := httptest.NewRequest(http.MethodPost, "/creator/uploads/presign",
		strings.NewReader(`{"filename":"a.mp3","content_type":"audio/mpeg","size_bytes":10}`))
	rec := httptest.NewRecorder()
	h.Presign(rec, req)
	if rec.Code != http.StatusNotImplemented || !strings.Contains(rec.Body.String(), "STORAGE_NOT_CONFIGURED") {
		t.Fatalf("status = %d body %s", rec.Code, rec.Body.String())
	}
}

func TestSanitizeFilename(t *testing.T) {
	cases := map[string]string{
		"track.mp3":             "track.mp3",
		"../../etc/passwd":      "passwd",
		`C:\music\my song!.mp3`: "my-song-.mp3",
		"":                      "file",
		"...":                   "file",
	}
	for in, want := range cases {
		if got := sanitizeFilename(in); got != want {
			t.Errorf("sanitizeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}
