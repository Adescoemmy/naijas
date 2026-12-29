package discovery

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// A creator with no content yet must still serialize every section as
// [] (never null), with live_room_id null and zeroed stats, while the
// original profile fields keep their names.
func TestCreatorDetailJSONEmptySections(t *testing.T) {
	c := CreatorDetail{
		CreatorSummary: CreatorSummary{
			UserID:        uuid.New(),
			Handle:        "folalive",
			StageName:     "Fola Live",
			Category:      "Afrobeats",
			VerifiedBadge: true,
			FollowerCount: 1200,
		},
	}
	c.ensureSections()

	body, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	for _, key := range []string{
		// Original top-level fields (backward compatibility).
		"user_id", "handle", "stage_name", "category",
		"verified_badge", "follower_count", "followed",
		// Added fields.
		"following_count", "is_live", "live_room_id", "stats",
		"events", "broadcasts", "live_rooms", "tracks", "albums",
		"videos", "suggested_creators",
	} {
		if _, ok := got[key]; !ok {
			t.Errorf("missing key %q in %s", key, body)
		}
	}
	for _, key := range []string{
		"events", "broadcasts", "live_rooms", "tracks", "albums",
		"videos", "suggested_creators",
	} {
		if string(got[key]) != "[]" {
			t.Errorf("%s = %s, want []", key, got[key])
		}
	}
	if string(got["live_room_id"]) != "null" {
		t.Errorf("live_room_id = %s, want null", got["live_room_id"])
	}
	if string(got["is_live"]) != "false" {
		t.Errorf("is_live = %s, want false", got["is_live"])
	}
	if string(got["following_count"]) != "0" {
		t.Errorf("following_count = %s, want 0", got["following_count"])
	}

	var stats map[string]int
	if err := json.Unmarshal(got["stats"], &stats); err != nil {
		t.Fatalf("stats unmarshal: %v", err)
	}
	for _, key := range []string{"events_count", "tracks_count", "videos_count", "albums_count"} {
		if v, ok := stats[key]; !ok || v != 0 {
			t.Errorf("stats.%s = %d (present=%v), want 0", key, v, ok)
		}
	}
	if strings.Contains(string(body), "null") && !strings.Contains(string(body), `"live_room_id":null`) {
		t.Errorf("unexpected null in %s", body)
	}
}

// With content present: is_live follows live_room_id, live_rooms
// mirrors broadcasts, and section items carry the documented fields.
func TestCreatorDetailJSONPopulated(t *testing.T) {
	roomID := uuid.New()
	poster := "https://example.test/poster.jpg"
	cover := "https://example.test/cover.jpg"
	duration := 214
	c := CreatorDetail{
		CreatorSummary: CreatorSummary{UserID: uuid.New(), Handle: "folalive", StageName: "Fola Live", Category: "Afrobeats"},
		FollowingCount: 7,
		LiveRoomID:     &roomID,
		Stats:          CreatorStats{EventsCount: 2, TracksCount: 3, VideosCount: 1, AlbumsCount: 1},
		Events: []CreatorEventSummary{{
			ID: uuid.New(), Slug: "fola-live-now-session", Title: "Fola Live Now Session",
			Category: "Afrobeats", PosterURL: &poster, Status: "live",
			StartsAt: time.Now(), ViewerCount: 12400,
		}},
		Broadcasts: []CreatorBroadcast{{
			ID: roomID, Title: "Fola Live Now Session", Category: "Afrobeats",
			Status: "live", ViewerCount: 12400, PosterURL: &poster, ThumbnailURL: &poster,
		}},
		Tracks: []CreatorMediaSummary{{
			ID: uuid.New(), MediaType: "track", Title: "Lagos Nights",
			CoverURL: &cover, PosterURL: &cover, ThumbnailURL: &cover,
			DurationSec: &duration, PlayCount: 982000,
		}},
		Albums: []CreatorAlbumSummary{{
			ID: uuid.New(), Title: "Lagos Nights", Genre: "Afrobeats",
			CoverURL: &cover, TrackCount: 3,
		}},
		Videos: []CreatorMediaSummary{{
			ID: uuid.New(), MediaType: "video", Title: "Lagos Nights (Official Video)",
			CoverURL: &cover, PosterURL: &cover, ThumbnailURL: &cover, PlayCount: 2100000,
		}},
		SuggestedCreators: []CreatorSummary{
			{UserID: uuid.New(), Handle: "teni", StageName: "Teni", Category: "Afrobeats"},
		},
	}
	c.ensureSections()
	if !c.IsLive {
		t.Fatal("is_live should be true when live_room_id is set")
	}

	body, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if string(got["is_live"]) != "true" {
		t.Errorf("is_live = %s, want true", got["is_live"])
	}
	if string(got["broadcasts"]) != string(got["live_rooms"]) {
		t.Errorf("live_rooms should mirror broadcasts:\n%s\n%s", got["live_rooms"], got["broadcasts"])
	}

	var events []map[string]interface{}
	if err := json.Unmarshal(got["events"], &events); err != nil || len(events) != 1 {
		t.Fatalf("events = %s (err %v)", got["events"], err)
	}
	for _, key := range []string{"id", "title", "slug", "status", "starts_at", "poster_url", "category", "viewer_count"} {
		if _, ok := events[0][key]; !ok {
			t.Errorf("events[0] missing %q", key)
		}
	}

	var tracks []map[string]interface{}
	if err := json.Unmarshal(got["tracks"], &tracks); err != nil || len(tracks) != 1 {
		t.Fatalf("tracks = %s (err %v)", got["tracks"], err)
	}
	for _, key := range []string{"id", "title", "cover_url", "poster_url", "play_count", "duration_sec"} {
		if _, ok := tracks[0][key]; !ok {
			t.Errorf("tracks[0] missing %q", key)
		}
	}

	var albums []map[string]interface{}
	if err := json.Unmarshal(got["albums"], &albums); err != nil || len(albums) != 1 {
		t.Fatalf("albums = %s (err %v)", got["albums"], err)
	}
	if albums[0]["track_count"] != float64(3) {
		t.Errorf("albums[0].track_count = %v, want 3", albums[0]["track_count"])
	}
}
