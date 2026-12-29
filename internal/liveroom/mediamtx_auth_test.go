package liveroom

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"naija-stream-auth/internal/mediamtx"
	"naija-stream-auth/internal/playback"
	"naija-stream-auth/internal/security"
)

type fakeMediaMTXStore struct {
	room        *LiveRoom
	keyHash     *string
	eventStatus string
	liveMarks   int
	endedMarks  int
	linkedURL   string
	replayOn    bool
	viewerCount int
}

func (f *fakeMediaMTXStore) FindByID(_ context.Context, id uuid.UUID) (*LiveRoom, error) {
	if f.room == nil || f.room.ID != id {
		return nil, ErrNotFound
	}
	room := *f.room
	return &room, nil
}
func (f *fakeMediaMTXStore) StreamKeyHash(_ context.Context, _ uuid.UUID) (*string, error) {
	return f.keyHash, nil
}
func (f *fakeMediaMTXStore) EventStatusForRoom(_ context.Context, _ uuid.UUID) (string, error) {
	return f.eventStatus, nil
}
func (f *fakeMediaMTXStore) MarkLiveFromIngest(_ context.Context, _ uuid.UUID, hls string) (bool, error) {
	f.liveMarks++
	transitioned := f.room.Status == StatusOffline
	f.room.Status = StatusLive
	f.room.PlaybackHLSURL = &hls
	return transitioned, nil
}
func (f *fakeMediaMTXStore) MarkEndedFromIngest(_ context.Context, _ uuid.UUID) (bool, error) {
	f.endedMarks++
	transitioned := f.room.Status == StatusLive
	f.room.Status = StatusEnded
	return transitioned, nil
}
func (f *fakeMediaMTXStore) SetViewerCount(_ context.Context, _ uuid.UUID, count int) error {
	f.viewerCount = count
	return nil
}
func (f *fakeMediaMTXStore) ListLiveRoomIDs(_ context.Context, _ int) ([]uuid.UUID, error) {
	if f.room != nil && f.room.Status == StatusLive {
		return []uuid.UUID{f.room.ID}, nil
	}
	return nil, nil
}
func (f *fakeMediaMTXStore) LinkRecording(_ context.Context, _ uuid.UUID, objectKey string, _ int) (bool, error) {
	if !f.replayOn {
		return false, nil
	}
	f.linkedURL = objectKey
	return true, nil
}

const testRawKey = "raw-stream-key-for-tests"

func testMediaMTXHandler(store *fakeMediaMTXStore, signer *playback.Signer) *MediaMTXHandler {
	return &MediaMTXHandler{
		Rooms: store,
		Config: mediamtx.Config{
			Enabled: true, RTMPPublishURL: "rtmp://localhost:1935/live",
			WHIPBaseURL: "http://localhost:8889/live",
			HLSBaseURL:  "http://localhost:8888/live",
			AuthSecret:  "shared-secret", RecordingEnabled: true,
			RecordingPrefix: "recordings", ReplayBaseURL: "https://files.example.com",
		},
		Signer: signer,
	}
}

func testStore(status, audience string) (*fakeMediaMTXStore, *LiveRoom) {
	hash := security.HashToken(testRawKey)
	room := &LiveRoom{
		ID: uuid.New(), CreatorID: uuid.New(), Title: "Test live",
		Category: "music", Audience: audience, Status: status,
	}
	return &fakeMediaMTXStore{room: room, keyHash: &hash, replayOn: true}, room
}

func postJSON(handler http.HandlerFunc, path, body, secret string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if secret != "" {
		req.Header.Set("X-MediaMTX-Secret", secret)
	}
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec
}

func TestMediaMTXAuthPublish(t *testing.T) {
	store, room := testStore(StatusOffline, AudiencePublic)
	h := testMediaMTXHandler(store, &playback.Signer{Secret: "signing", TTL: time.Hour})
	path := mediamtx.Path(room.ID)

	// Wrong shared secret: denied before anything else.
	body := `{"action":"publish","path":"` + path + `","protocol":"rtmp","query":"user=` +
		room.CreatorID.String() + `&pass=` + testRawKey + `"}`
	if rec := postJSON(h.Auth, "/webhooks/mediamtx/auth", body, "wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret: got %d", rec.Code)
	}
	// Wrong stream key: denied, room stays offline.
	badKey := `{"action":"publish","path":"` + path + `","query":"user=` +
		room.CreatorID.String() + `&pass=nope"}`
	if rec := postJSON(h.Auth, "/webhooks/mediamtx/auth", badKey, "shared-secret"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong key: got %d", rec.Code)
	}
	if store.room.Status != StatusOffline || store.liveMarks != 0 {
		t.Fatal("denied publish must not mark live")
	}
	// Valid OBS credentials: allowed and marked live with HLS URL.
	if rec := postJSON(h.Auth, "/webhooks/mediamtx/auth", body, "shared-secret"); rec.Code != http.StatusOK {
		t.Fatalf("valid publish: got %d body %s", rec.Code, rec.Body.String())
	}
	if store.room.Status != StatusLive || store.room.PlaybackHLSURL == nil ||
		!strings.HasSuffix(*store.room.PlaybackHLSURL, "/index.m3u8") {
		t.Fatalf("room not live with HLS URL: %+v", store.room)
	}
	// WHIP bearer token form also publishes (reconnect while live).
	whip := `{"action":"publish","path":"` + path + `","protocol":"webrtc","token":"` +
		room.CreatorID.String() + `:` + testRawKey + `"}`
	if rec := postJSON(h.Auth, "/webhooks/mediamtx/auth", whip, "shared-secret"); rec.Code != http.StatusOK {
		t.Fatalf("whip publish: got %d", rec.Code)
	}
	// Another creator's id with this key: denied.
	other := `{"action":"publish","path":"` + path + `","query":"user=` +
		uuid.New().String() + `&pass=` + testRawKey + `"}`
	if rec := postJSON(h.Auth, "/webhooks/mediamtx/auth", other, "shared-secret"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong creator: got %d", rec.Code)
	}
}

func TestMediaMTXAuthPublishEndedRoomAndEvent(t *testing.T) {
	store, room := testStore(StatusEnded, AudiencePublic)
	h := testMediaMTXHandler(store, nil)
	body := `{"action":"publish","path":"` + mediamtx.Path(room.ID) +
		`","query":"pass=` + testRawKey + `"}`
	if rec := postJSON(h.Auth, "/webhooks/mediamtx/auth", body, "shared-secret"); rec.Code != http.StatusForbidden {
		t.Fatalf("ended room publish: got %d", rec.Code)
	}

	store, room = testStore(StatusOffline, AudiencePublic)
	eventID := uuid.New()
	room.EventID = &eventID
	store.eventStatus = "ended"
	h = testMediaMTXHandler(store, nil)
	body = `{"action":"publish","path":"` + mediamtx.Path(room.ID) +
		`","query":"pass=` + testRawKey + `"}`
	if rec := postJSON(h.Auth, "/webhooks/mediamtx/auth", body, "shared-secret"); rec.Code != http.StatusForbidden {
		t.Fatalf("finished event publish: got %d", rec.Code)
	}
}

func TestMediaMTXAuthReadSigned(t *testing.T) {
	store, room := testStore(StatusLive, AudienceSubscribers)
	hls := hlsURLFor(room.ID)
	room.PlaybackHLSURL = &hls
	signer := &playback.Signer{Secret: "signing-secret", TTL: time.Hour}
	h := testMediaMTXHandler(store, signer)

	// Unsigned read of a subscribers room: denied.
	body := `{"action":"read","path":"` + mediamtx.Path(room.ID) + `","protocol":"hls","query":""}`
	if rec := postJSON(h.Auth, "/webhooks/mediamtx/auth", body, "shared-secret"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unsigned read: got %d", rec.Code)
	}
	// Signed playback URL (as the playback endpoint mints it, with
	// cookieCheck=1 added before signing): allowed.
	signed, err := signer.SignURL(hls+"?cookieCheck=1", uuid.New().String())
	if err != nil || !signed.Signed {
		t.Fatalf("sign: %v %+v", err, signed)
	}
	parsed, _ := url.Parse(signed.URL)
	body = `{"action":"read","path":"` + mediamtx.Path(room.ID) +
		`","protocol":"hls","query":"` + parsed.RawQuery + `"}`
	if rec := postJSON(h.Auth, "/webhooks/mediamtx/auth", body, "shared-secret"); rec.Code != http.StatusOK {
		t.Fatalf("signed read: got %d body %s", rec.Code, rec.Body.String())
	}
	// Tampered signature: denied.
	tampered := strings.Replace(parsed.RawQuery, "sig=", "sig=0", 1)
	body = `{"action":"read","path":"` + mediamtx.Path(room.ID) +
		`","protocol":"hls","query":"` + tampered + `"}`
	if rec := postJSON(h.Auth, "/webhooks/mediamtx/auth", body, "shared-secret"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("tampered read: got %d", rec.Code)
	}
	// Creator preview with the stream key: allowed.
	body = `{"action":"read","path":"` + mediamtx.Path(room.ID) +
		`","query":"user=` + room.CreatorID.String() + `&pass=` + testRawKey + `"}`
	if rec := postJSON(h.Auth, "/webhooks/mediamtx/auth", body, "shared-secret"); rec.Code != http.StatusOK {
		t.Fatalf("creator preview: got %d", rec.Code)
	}
	// Offline room: nobody reads.
	store.room.Status = StatusOffline
	body = `{"action":"read","path":"` + mediamtx.Path(room.ID) +
		`","query":"pass=` + testRawKey + `"}`
	if rec := postJSON(h.Auth, "/webhooks/mediamtx/auth", body, "shared-secret"); rec.Code != http.StatusForbidden {
		t.Fatalf("offline read: got %d", rec.Code)
	}
}

func hlsURLFor(roomID uuid.UUID) string {
	return "http://localhost:8888/live/" + roomID.String() + "/index.m3u8"
}

func TestMediaMTXAuthReadUnsignedPublicWithoutSigner(t *testing.T) {
	store, room := testStore(StatusLive, AudiencePublic)
	h := testMediaMTXHandler(store, &playback.Signer{})
	body := `{"action":"read","path":"` + mediamtx.Path(room.ID) + `","query":""}`
	if rec := postJSON(h.Auth, "/webhooks/mediamtx/auth", body, "shared-secret"); rec.Code != http.StatusOK {
		t.Fatalf("public unsigned read without signer: got %d", rec.Code)
	}
	// But a followers room stays closed without signing.
	store.room.Audience = AudienceFollowers
	if rec := postJSON(h.Auth, "/webhooks/mediamtx/auth", body, "shared-secret"); rec.Code != http.StatusForbidden {
		t.Fatalf("followers unsigned read without signer: got %d", rec.Code)
	}
}

func TestMediaMTXAuthAPIAction(t *testing.T) {
	store, _ := testStore(StatusLive, AudiencePublic)
	h := testMediaMTXHandler(store, nil)
	ok := `{"action":"api","user":"mediamtx-api","password":"shared-secret"}`
	if rec := postJSON(h.Auth, "/webhooks/mediamtx/auth", ok, "shared-secret"); rec.Code != http.StatusOK {
		t.Fatalf("api with secret: got %d", rec.Code)
	}
	bad := `{"action":"api","user":"mediamtx-api","password":"nope"}`
	if rec := postJSON(h.Auth, "/webhooks/mediamtx/auth", bad, "shared-secret"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("api with wrong password: got %d", rec.Code)
	}
	playbackBody := `{"action":"playback","path":"live/x"}`
	if rec := postJSON(h.Auth, "/webhooks/mediamtx/auth", playbackBody, "shared-secret"); rec.Code != http.StatusForbidden {
		t.Fatalf("playback action: got %d", rec.Code)
	}
}

func TestMediaMTXEventHookEndsRoom(t *testing.T) {
	store, room := testStore(StatusLive, AudiencePublic)
	h := testMediaMTXHandler(store, nil)
	body := `{"event":"unavailable","path":"` + mediamtx.Path(room.ID) + `"}`
	if rec := postJSON(h.Event, "/webhooks/mediamtx/event", body, "shared-secret"); rec.Code != http.StatusOK {
		t.Fatalf("unavailable hook: got %d", rec.Code)
	}
	if store.room.Status != StatusEnded {
		t.Fatal("unavailable hook must end the room")
	}
	// An available hook must not resurrect an ended room.
	body = `{"event":"available","path":"` + mediamtx.Path(room.ID) + `"}`
	if rec := postJSON(h.Event, "/webhooks/mediamtx/event", body, "shared-secret"); rec.Code != http.StatusOK {
		t.Fatalf("available hook: got %d", rec.Code)
	}
	if store.room.Status != StatusEnded {
		t.Fatal("ended room must not be resurrected")
	}
}

func TestMediaMTXRecordingComplete(t *testing.T) {
	store, room := testStore(StatusEnded, AudiencePublic)
	h := testMediaMTXHandler(store, nil)
	objectKey := "recordings/live/" + room.ID.String() + "/2026-12-28_10-00-00.mp4"
	body := `{"path":"` + mediamtx.Path(room.ID) + `","object_key":"` + objectKey + `","duration_sec":3600}`
	if rec := postJSON(h.RecordingComplete, "/webhooks/mediamtx/recording-complete", body, "shared-secret"); rec.Code != http.StatusOK {
		t.Fatalf("recording complete: got %d body %s", rec.Code, rec.Body.String())
	}
	if store.linkedURL != objectKey {
		t.Fatalf("linked URL = %s", store.linkedURL)
	}
	// Object outside the room prefix: rejected.
	body = `{"path":"` + mediamtx.Path(room.ID) + `","object_key":"recordings/live/` +
		uuid.New().String() + `/x.mp4"}`
	if rec := postJSON(h.RecordingComplete, "/webhooks/mediamtx/recording-complete", body, "shared-secret"); rec.Code != http.StatusBadRequest {
		t.Fatalf("foreign object key: got %d", rec.Code)
	}
	// Replay off: accepted, not linked.
	store.replayOn = false
	store.linkedURL = ""
	body = `{"path":"` + mediamtx.Path(room.ID) + `","object_key":"` + objectKey + `"}`
	rec := postJSON(h.RecordingComplete, "/webhooks/mediamtx/recording-complete", body, "shared-secret")
	if rec.Code != http.StatusOK || store.linkedURL != "" {
		t.Fatalf("replay off: got %d linked=%q", rec.Code, store.linkedURL)
	}
}
