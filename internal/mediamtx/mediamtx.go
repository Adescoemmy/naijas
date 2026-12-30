// Package mediamtx holds the configuration and small HTTP client for the
// self-hosted MediaMTX live-streaming server (RTMP/WHIP ingest, HLS out).
//
// Path convention: every live room publishes to path "live/<room-uuid>".
// The public base URLs in the environment therefore include the "/live"
// app segment, e.g.
//
//	MEDIAMTX_RTMP_PUBLISH_URL=rtmp://stream.example.com:1935/live
//	MEDIAMTX_WHIP_BASE_URL=https://stream.example.com:8889/live
//	MEDIAMTX_HLS_BASE_URL=https://stream.example.com:8888/live
//
// OBS is then configured with Server = the RTMP publish URL and
// Stream Key = "<room-uuid>?user=<creator-uuid>&pass=<stream key>",
// which makes MediaMTX publish to live/<room-uuid> and pass the
// credentials to our auth webhook (see internal/liveroom).
package mediamtx

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

// APIUser is the username the backend uses against the MediaMTX control
// API. The auth webhook only allows action=api for this user with
// AuthSecret as the password (or bearer token).
const APIUser = "mediamtx-api"

// Config is populated from MEDIAMTX_* environment variables in
// internal/config. Everything is optional: when Configured() is false
// the live setup falls back to Cloudflare (only if explicitly enabled)
// or to a room with no ingest details, exactly as before.
type Config struct {
	Enabled bool

	// RTMPPublishURL is the OBS "Server" value, including the /live
	// app segment (rtmp:// or rtmps://).
	RTMPPublishURL string
	// WHIPBaseURL is the browser/OBS WHIP base, including /live;
	// the per-room endpoint is WHIPBaseURL/<room>/whip.
	WHIPBaseURL string
	// HLSBaseURL is the public HLS base, including /live; the
	// per-room playlist is HLSBaseURL/<room>/index.m3u8.
	HLSBaseURL string
	// APIURL is the private MediaMTX control API base
	// (http://mediamtx:9997). Never expose it publicly.
	APIURL string
	// AuthSecret is shared between MediaMTX and this backend: it
	// authenticates MediaMTX -> backend webhook calls and
	// backend -> MediaMTX control API calls.
	AuthSecret string

	RecordingEnabled bool
	// RecordingPrefix is the R2/S3 object prefix recordings are
	// uploaded under: <prefix>/live/<room>/<segment>.mp4.
	RecordingPrefix string
	// ReplayBaseURL is the public base replay files are served from
	// (usually STORAGE_PUBLIC_BASE). The replay URL for an object is
	// ReplayBaseURL/<object key>.
	ReplayBaseURL string

	// ViewerSyncIntervalSeconds is how often viewer counts are pulled
	// from the control API. Zero disables the sync loop.
	ViewerSyncIntervalSeconds int

	// HTTPClient is overridable for tests; nil means a 5s-timeout client.
	HTTPClient *http.Client
}

func validURL(raw string, schemes ...string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	for _, scheme := range schemes {
		if strings.EqualFold(u.Scheme, scheme) {
			return true
		}
	}
	return false
}

// Configured reports whether MediaMTX ingest can actually be offered:
// enabled, with an RTMP publish URL, an HLS base and an auth secret.
// WHIP and the control API are optional extras on top.
func (c Config) Configured() bool {
	return c.Enabled &&
		validURL(c.RTMPPublishURL, "rtmp", "rtmps") &&
		validURL(c.HLSBaseURL, "http", "https") &&
		strings.TrimSpace(c.AuthSecret) != ""
}

// WHIPConfigured reports whether browser WHIP publishing can be offered.
func (c Config) WHIPConfigured() bool {
	return c.Configured() && validURL(c.WHIPBaseURL, "http", "https")
}

// APIConfigured reports whether the control API can be called (viewer
// count sync, kicking a publisher when a room ends).
func (c Config) APIConfigured() bool {
	return c.Configured() && validURL(c.APIURL, "http", "https")
}

// Missing lists the env vars still needed before Configured() is true,
// for startup logging. It never includes secret values.
func (c Config) Missing() []string {
	missing := []string{}
	if !c.Enabled {
		missing = append(missing, "MEDIAMTX_ENABLED")
	}
	if !validURL(c.RTMPPublishURL, "rtmp", "rtmps") {
		missing = append(missing, "MEDIAMTX_RTMP_PUBLISH_URL")
	}
	if !validURL(c.HLSBaseURL, "http", "https") {
		missing = append(missing, "MEDIAMTX_HLS_BASE_URL")
	}
	if strings.TrimSpace(c.AuthSecret) == "" {
		missing = append(missing, "MEDIAMTX_AUTH_SECRET")
	}
	return missing
}

// Path is the canonical MediaMTX path for a room.
func Path(roomID uuid.UUID) string {
	return "live/" + roomID.String()
}

// ParsePath extracts the room id from a MediaMTX path. It accepts the
// canonical "live/<uuid>" and a bare "<uuid>" (in case a base URL was
// configured without the /live segment), with optional slashes.
func ParsePath(path string) (uuid.UUID, bool) {
	trimmed := strings.Trim(strings.TrimSpace(path), "/")
	if trimmed == "" {
		return uuid.Nil, false
	}
	parts := strings.Split(trimmed, "/")
	last := parts[len(parts)-1]
	if len(parts) > 2 || (len(parts) == 2 && parts[0] != "live") {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(last)
	if err != nil {
		return uuid.Nil, false
	}
	return id, true
}

func joinBase(base string, segments ...string) string {
	out := strings.TrimSuffix(strings.TrimSpace(base), "/")
	for _, segment := range segments {
		out += "/" + strings.Trim(segment, "/")
	}
	return out
}

// OBSServer is the value for OBS Settings -> Stream -> Server.
func (c Config) OBSServer() string {
	return strings.TrimSuffix(strings.TrimSpace(c.RTMPPublishURL), "/")
}

// OBSStreamKey is the value for OBS Settings -> Stream -> Stream Key.
// MediaMTX turns Server + "/" + key into path live/<room> and forwards
// the user/pass query credentials to the auth webhook.
func (c Config) OBSStreamKey(roomID, creatorID uuid.UUID, rawStreamKey string) string {
	return roomID.String() + "?user=" + url.QueryEscape(creatorID.String()) +
		"&pass=" + url.QueryEscape(rawStreamKey)
}

// WHIPURL is the per-room WHIP publish endpoint (browser or OBS WHIP).
func (c Config) WHIPURL(roomID uuid.UUID) string {
	if !validURL(c.WHIPBaseURL, "http", "https") {
		return ""
	}
	return joinBase(c.WHIPBaseURL, roomID.String(), "whip")
}

// HLSURL is the raw (unsigned) per-room HLS playlist URL. It is stored
// on the room and only handed to viewers signed, via the playback
// endpoint; the auth webhook verifies the signature on read.
func (c Config) HLSURL(roomID uuid.UUID) string {
	if !validURL(c.HLSBaseURL, "http", "https") {
		return ""
	}
	return joinBase(c.HLSBaseURL, roomID.String(), "index.m3u8")
}

// IsHLSURL reports whether a stored playback URL looks like one of our
// MediaMTX playlists (used to add cookieCheck + credentials handling).
func (c Config) IsHLSURL(raw string) bool {
	if !validURL(c.HLSBaseURL, "http", "https") {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(raw), strings.TrimSuffix(strings.TrimSpace(c.HLSBaseURL), "/")+"/")
}

// RecordingObjectPrefix is the R2/S3 prefix a room's recording segments
// are uploaded under.
func (c Config) RecordingObjectPrefix(roomID uuid.UUID) string {
	prefix := strings.Trim(strings.TrimSpace(c.RecordingPrefix), "/")
	if prefix == "" {
		prefix = "recordings"
	}
	return prefix + "/" + Path(roomID) + "/"
}

// ReplayURL builds the public URL for an uploaded recording object key.
func (c Config) ReplayURL(objectKey string) string {
	if !validURL(c.ReplayBaseURL, "http", "https") {
		return ""
	}
	return joinBase(c.ReplayBaseURL, strings.Trim(objectKey, "/"))
}

func (c Config) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 5 * time.Second}
}

func (c Config) apiRequest(ctx context.Context, method, apiPath string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method,
		strings.TrimSuffix(strings.TrimSpace(c.APIURL), "/")+apiPath, nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(APIUser, c.AuthSecret)
	return c.httpClient().Do(req)
}

// PathState is the subset of a /v3/paths/list item we use.
type PathState struct {
	Name        string `json:"name"`
	Ready       bool   `json:"ready"`
	Available   bool   `json:"available"`
	ReaderCount int    `json:"readerCount"`
	Readers     []struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"readers"`
}

// ViewerState is one room's reader count + publisher readiness.
type ViewerState struct {
	Count int
	Ready bool
}

// listPaths fetches every path MediaMTX currently knows about in one
// call (GET /v3/paths/list, paginated). We deliberately never call
// /v3/paths/get/<path> per room: for a room that is "live" in the
// database but has no publisher connected yet (seeded rooms, encoder
// not started), MediaMTX answers 404 and logs
// "ERR [API] path not found" on every poll, which floods its log
// every sync interval. The list endpoint returns 200 with the paths
// that exist; a room missing from it simply has no publisher.
func (c Config) listPaths(ctx context.Context) ([]PathState, error) {
	if !c.APIConfigured() {
		return nil, fmt.Errorf("mediamtx: control API not configured")
	}
	var all []PathState
	for page := 0; ; page++ {
		resp, err := c.apiRequest(ctx, http.MethodGet,
			fmt.Sprintf("/v3/paths/list?page=%d&itemsPerPage=200", page))
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			return nil, fmt.Errorf("mediamtx: paths/list status %d: %s",
				resp.StatusCode, strings.TrimSpace(string(body)))
		}
		var list struct {
			ItemCount int         `json:"itemCount"`
			PageCount int         `json:"pageCount"`
			Items     []PathState `json:"items"`
		}
		decodeErr := json.NewDecoder(resp.Body).Decode(&list)
		resp.Body.Close()
		if decodeErr != nil {
			return nil, fmt.Errorf("mediamtx: paths/list decode: %w", decodeErr)
		}
		all = append(all, list.Items...)
		if list.PageCount <= page+1 || len(list.Items) == 0 {
			return all, nil
		}
	}
}

// ViewerCounts returns reader counts for the given rooms from a single
// paths/list call. Rooms with no publisher on MediaMTX are absent
// from the result (not an error): the caller leaves their stored
// count alone and the unavailable hook owns ending rooms.
func (c Config) ViewerCounts(ctx context.Context, roomIDs []uuid.UUID) (map[uuid.UUID]ViewerState, error) {
	paths, err := c.listPaths(ctx)
	if err != nil {
		return nil, err
	}
	wanted := make(map[string]uuid.UUID, len(roomIDs))
	for _, id := range roomIDs {
		wanted[Path(id)] = id
	}
	out := make(map[uuid.UUID]ViewerState, len(roomIDs))
	for _, state := range paths {
		roomID, ok := wanted[state.Name]
		if !ok {
			continue
		}
		count := len(state.Readers)
		if state.ReaderCount > count {
			count = state.ReaderCount
		}
		out[roomID] = ViewerState{Count: count, Ready: state.Ready || state.Available}
	}
	return out, nil
}

// ViewerCount returns how many readers (HLS sessions, WHEP, ...) are on
// the room's path right now, and whether a publisher is connected.
// A room MediaMTX has never seen is zero viewers / not-ready, not an
// error (see listPaths for why this goes through paths/list).
func (c Config) ViewerCount(ctx context.Context, roomID uuid.UUID) (count int, ready bool, err error) {
	states, err := c.ViewerCounts(ctx, []uuid.UUID{roomID})
	if err != nil {
		return 0, false, err
	}
	state := states[roomID]
	return state.Count, state.Ready, nil
}

type apiSession struct {
	ID    string `json:"id"`
	Path  string `json:"path"`
	State string `json:"state"`
}

// KickPublisher disconnects any RTMP/WebRTC publisher on the room's path
// via the control API. Best-effort: it is used when a creator ends a
// room from the UI while OBS is still pushing. Returns how many
// publisher sessions were kicked.
func (c Config) KickPublisher(ctx context.Context, roomID uuid.UUID) (int, error) {
	if !c.APIConfigured() {
		return 0, fmt.Errorf("mediamtx: control API not configured")
	}
	path := Path(roomID)
	kicked := 0
	var firstErr error
	for _, collection := range []string{"rtmpconns", "rtmpsconns", "webrtcsessions"} {
		resp, err := c.apiRequest(ctx, http.MethodGet, "/v3/"+collection+"/list")
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		var list struct {
			Items []apiSession `json:"items"`
		}
		decodeErr := json.NewDecoder(resp.Body).Decode(&list)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || decodeErr != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("mediamtx: %s/list status %d", collection, resp.StatusCode)
			}
			continue
		}
		for _, session := range list.Items {
			if session.Path != path {
				continue
			}
			// RTMP conns report state publish/read; WebRTC sessions
			// the same. Only kick publishers, never viewers.
			if session.State != "" && session.State != "publish" {
				continue
			}
			kickResp, err := c.apiRequest(ctx, http.MethodPost,
				"/v3/"+collection+"/kick/"+url.PathEscape(session.ID))
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			_, _ = io.Copy(io.Discard, kickResp.Body)
			kickResp.Body.Close()
			if kickResp.StatusCode >= 200 && kickResp.StatusCode < 300 {
				kicked++
			} else if firstErr == nil {
				firstErr = fmt.Errorf("mediamtx: %s/kick status %d", collection, kickResp.StatusCode)
			}
		}
	}
	return kicked, firstErr
}
