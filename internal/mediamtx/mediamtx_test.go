package mediamtx

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func testConfig() Config {
	return Config{
		Enabled:          true,
		RTMPPublishURL:   "rtmp://stream.example.com:1935/live",
		WHIPBaseURL:      "https://stream.example.com:8889/live",
		HLSBaseURL:       "https://stream.example.com:8888/live",
		APIURL:           "http://localhost:9997",
		AuthSecret:       "test-secret",
		RecordingEnabled: true,
		RecordingPrefix:  "recordings",
		ReplayBaseURL:    "https://files.example.com",
	}
}

func TestConfigured(t *testing.T) {
	if !testConfig().Configured() {
		t.Fatal("full config should be configured")
	}
	disabled := testConfig()
	disabled.Enabled = false
	if disabled.Configured() {
		t.Fatal("disabled config must not be configured")
	}
	noSecret := testConfig()
	noSecret.AuthSecret = ""
	if noSecret.Configured() {
		t.Fatal("missing auth secret must not be configured")
	}
	if missing := noSecret.Missing(); len(missing) != 1 || missing[0] != "MEDIAMTX_AUTH_SECRET" {
		t.Fatalf("Missing() = %v", missing)
	}
	badRTMP := testConfig()
	badRTMP.RTMPPublishURL = "https://example.com/live"
	if badRTMP.Configured() {
		t.Fatal("https RTMP URL must not be configured")
	}
	// WHIP/API are optional.
	minimal := testConfig()
	minimal.WHIPBaseURL, minimal.APIURL = "", ""
	if !minimal.Configured() || minimal.WHIPConfigured() || minimal.APIConfigured() {
		t.Fatal("WHIP/API should be optional extras")
	}
}

func TestURLsAndPath(t *testing.T) {
	cfg := testConfig()
	roomID := uuid.New()
	creatorID := uuid.New()
	if got := Path(roomID); got != "live/"+roomID.String() {
		t.Fatalf("Path = %s", got)
	}
	if got := cfg.OBSServer(); got != "rtmp://stream.example.com:1935/live" {
		t.Fatalf("OBSServer = %s", got)
	}
	key := cfg.OBSStreamKey(roomID, creatorID, "rawkey")
	if key != roomID.String()+"?user="+creatorID.String()+"&pass=rawkey" {
		t.Fatalf("OBSStreamKey = %s", key)
	}
	if got := cfg.WHIPURL(roomID); got != "https://stream.example.com:8889/live/"+roomID.String()+"/whip" {
		t.Fatalf("WHIPURL = %s", got)
	}
	if got := cfg.HLSURL(roomID); got != "https://stream.example.com:8888/live/"+roomID.String()+"/index.m3u8" {
		t.Fatalf("HLSURL = %s", got)
	}
	if !cfg.IsHLSURL(cfg.HLSURL(roomID) + "?cookieCheck=1") {
		t.Fatal("own HLS URL should be recognised")
	}
	if cfg.IsHLSURL("https://files.example.com/recordings/x.mp4") {
		t.Fatal("replay MP4 is not a MediaMTX HLS URL")
	}
	if got := cfg.RecordingObjectPrefix(roomID); got != "recordings/live/"+roomID.String()+"/" {
		t.Fatalf("RecordingObjectPrefix = %s", got)
	}
	if got := cfg.ReplayURL("recordings/live/x/a.mp4"); got != "https://files.example.com/recordings/live/x/a.mp4" {
		t.Fatalf("ReplayURL = %s", got)
	}
}

func TestParsePath(t *testing.T) {
	roomID := uuid.New()
	for _, raw := range []string{"live/" + roomID.String(), "/" + roomID.String(), roomID.String()} {
		got, ok := ParsePath(raw)
		if !ok || got != roomID {
			t.Fatalf("ParsePath(%q) = %v, %v", raw, got, ok)
		}
	}
	for _, raw := range []string{"", "live/", "live/not-a-uuid", "other/" + roomID.String(),
		"live/" + roomID.String() + "/extra"} {
		if _, ok := ParsePath(raw); ok {
			t.Fatalf("ParsePath(%q) should fail", raw)
		}
	}
}

func TestViewerCountAndKick(t *testing.T) {
	roomID := uuid.New()
	var kicked []string
	var apiPaths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, ok := r.BasicAuth()
		if !ok || user != APIUser || password != "test-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		apiPaths = append(apiPaths, r.URL.Path)
		switch {
		case r.URL.Path == "/v3/paths/list":
			// Only the publishing room exists on MediaMTX; rooms with
			// no publisher are simply absent (never a 404).
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"itemCount": 1, "pageCount": 1,
				"items": []map[string]interface{}{{
					"name": Path(roomID), "ready": true,
					"readers": []map[string]string{{"type": "hlsSession"}, {"type": "hlsSession"}, {"type": "webRTCSession"}},
				}},
			})
		case strings.HasPrefix(r.URL.Path, "/v3/rtmpconns/list"):
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"items": []map[string]interface{}{
				{"id": "pub1", "path": Path(roomID), "state": "publish"},
				{"id": "reader1", "path": Path(roomID), "state": "read"},
				{"id": "other", "path": "live/" + uuid.New().String(), "state": "publish"},
			}})
		case strings.HasPrefix(r.URL.Path, "/v3/rtmpsconns/list"),
			strings.HasPrefix(r.URL.Path, "/v3/webrtcsessions/list"):
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"items": []interface{}{}})
		case strings.Contains(r.URL.Path, "/kick/"):
			kicked = append(kicked, r.URL.Path)
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	cfg := testConfig()
	cfg.APIURL = server.URL
	count, ready, err := cfg.ViewerCount(context.Background(), roomID)
	if err != nil || !ready || count != 3 {
		t.Fatalf("ViewerCount = %d, %v, %v", count, ready, err)
	}
	// Unknown room: absent from paths/list means not ready, not an
	// error — and paths/get must never be called (MediaMTX logs
	// "ERR [API] path not found" for every such poll).
	count, ready, err = cfg.ViewerCount(context.Background(), uuid.New())
	if err != nil || ready || count != 0 {
		t.Fatalf("ViewerCount unknown = %d, %v, %v", count, ready, err)
	}
	states, err := cfg.ViewerCounts(context.Background(), []uuid.UUID{roomID, uuid.New()})
	if err != nil || len(states) != 1 || states[roomID].Count != 3 || !states[roomID].Ready {
		t.Fatalf("ViewerCounts = %v, %v", states, err)
	}
	for _, apiPath := range apiPaths {
		if strings.HasPrefix(apiPath, "/v3/paths/get/") {
			t.Fatalf("paths/get must not be called, saw %v", apiPaths)
		}
	}
	n, err := cfg.KickPublisher(context.Background(), roomID)
	if err != nil || n != 1 || len(kicked) != 1 || !strings.HasSuffix(kicked[0], "/kick/pub1") {
		t.Fatalf("KickPublisher = %d, %v, kicked=%v", n, err, kicked)
	}
}
