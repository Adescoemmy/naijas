// Package cloudflare is a tiny client for the one Cloudflare Stream call
// we need: creating a live input a creator can push RTMPS to. Everything
// is config-gated — with no account id/token, Configured() is false and
// callers degrade gracefully instead of failing.
package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

var ErrNotConfigured = errors.New("cloudflare: account id / API token not configured")

const defaultBaseURL = "https://api.cloudflare.com/client/v4"

type Client struct {
	AccountID string
	APIToken  string

	// BaseURL and HTTPClient are overridable for tests.
	BaseURL    string
	HTTPClient *http.Client
}

func (c *Client) Configured() bool {
	return c != nil && c.AccountID != "" && c.APIToken != ""
}

func (c *Client) baseURL() string {
	if c.BaseURL != "" {
		return strings.TrimSuffix(c.BaseURL, "/")
	}
	return defaultBaseURL
}

func (c *Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 15 * time.Second}
}

// LiveInput is the subset of Cloudflare's live-input response we use:
// where the creator pushes (RTMPS URL + stream key) and where viewers
// watch (HLS/DASH playback URLs).
type LiveInput struct {
	UID          string
	RTMPSURL     string
	StreamKey    string // ingest key — show to the creator once, like a password
	PlaybackHLS  string
	PlaybackDASH string
}

type liveInputResponse struct {
	Success bool `json:"success"`
	Errors  []struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
	Result struct {
		UID   string `json:"uid"`
		RTMPS struct {
			URL       string `json:"url"`
			StreamKey string `json:"streamKey"`
		} `json:"rtmps"`
		Playback struct {
			HLS  string `json:"hls"`
			DASH string `json:"dash"`
		} `json:"playback"`
	} `json:"result"`
}

// CreateLiveInput creates a Stream live input with automatic recording, so
// every live session also produces the VOD asset the replay path serves.
// name is just a label in the Cloudflare dashboard (the room title).
func (c *Client) CreateLiveInput(ctx context.Context, name string) (*LiveInput, error) {
	if !c.Configured() {
		return nil, ErrNotConfigured
	}

	body, err := json.Marshal(map[string]interface{}{
		"meta": map[string]string{"name": name},
		"recording": map[string]interface{}{
			"mode": "automatic",
			// Recordings of paid events must not be publicly playable;
			// signed URLs (internal/playback) are how viewers get in.
			"requireSignedURLs": true,
		},
	})
	if err != nil {
		return nil, err
	}

	url := fmt.Sprintf("%s/accounts/%s/stream/live_inputs", c.baseURL(), c.AccountID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.APIToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("cloudflare: create live input: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var parsed liveInputResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("cloudflare: unexpected response (status %d)", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !parsed.Success {
		msg := "unknown error"
		if len(parsed.Errors) > 0 {
			msg = parsed.Errors[0].Message
		}
		return nil, fmt.Errorf("cloudflare: create live input failed (status %d): %s", resp.StatusCode, msg)
	}

	return &LiveInput{
		UID:          parsed.Result.UID,
		RTMPSURL:     parsed.Result.RTMPS.URL,
		StreamKey:    parsed.Result.RTMPS.StreamKey,
		PlaybackHLS:  parsed.Result.Playback.HLS,
		PlaybackDASH: parsed.Result.Playback.DASH,
	}, nil
}
