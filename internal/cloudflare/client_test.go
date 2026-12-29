package cloudflare

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCreateLiveInput(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody map[string]interface{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"success": true, "errors": [], "messages": [],
			"result": {
				"uid": "live123",
				"rtmps": {"url": "rtmps://live.cloudflare.com:443/live/", "streamKey": "secret-key"},
				"playback": {"hls": "https://customer-x.cloudflarestream.com/live123/manifest/video.m3u8",
				             "dash": "https://customer-x.cloudflarestream.com/live123/manifest/video.mpd"}
			}
		}`))
	}))
	defer server.Close()

	c := &Client{AccountID: "acct1", APIToken: "token1", BaseURL: server.URL}
	input, err := c.CreateLiveInput(context.Background(), "Friday Night Live")
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/accounts/acct1/stream/live_inputs" {
		t.Fatalf("path = %s", gotPath)
	}
	if gotAuth != "Bearer token1" {
		t.Fatalf("auth header = %q", gotAuth)
	}
	recording, _ := gotBody["recording"].(map[string]interface{})
	if recording["mode"] != "automatic" {
		t.Fatalf("recording = %v, want mode automatic", recording)
	}
	if input.UID != "live123" || input.StreamKey != "secret-key" ||
		input.RTMPSURL != "rtmps://live.cloudflare.com:443/live/" ||
		input.PlaybackHLS == "" {
		t.Fatalf("input = %+v", input)
	}
}

func TestCreateLiveInputNotConfigured(t *testing.T) {
	var nilClient *Client
	if nilClient.Configured() {
		t.Fatal("nil client must not report configured")
	}
	if _, err := nilClient.CreateLiveInput(context.Background(), "x"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("err = %v, want ErrNotConfigured", err)
	}
	if _, err := (&Client{}).CreateLiveInput(context.Background(), "x"); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("err = %v, want ErrNotConfigured", err)
	}
}
