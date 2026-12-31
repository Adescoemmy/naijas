package media

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

func TestNormalizeStudioWording(t *testing.T) {
	if v, ok := NormalizeMediaType("audio"); !ok || v != TypeTrack {
		t.Errorf("audio -> %q %v", v, ok)
	}
	if _, ok := NormalizeMediaType("podcast"); ok {
		t.Error("podcast should not normalize")
	}
	if v, ok := NormalizeAccess("subscriber_only"); !ok || v != "subscribers" {
		t.Errorf("subscriber_only -> %q %v", v, ok)
	}
	if v, ok := NormalizeAccess(""); !ok || v != "public" {
		t.Errorf("empty access -> %q %v", v, ok)
	}
	// Journey 6: draft is a real status (migration 010); pre-010
	// inserts fall back to uploading inside CreateContent.
	if v, ok := NormalizeContentStatus("draft"); !ok || v != "draft" {
		t.Errorf("draft -> %q %v", v, ok)
	}
	if _, ok := NormalizeContentStatus("archived"); ok {
		t.Error("archived should not normalize")
	}
}

func TestMusicCatalogShape(t *testing.T) {
	// Empty catalog: every section encodes as [], never null, so the
	// frontend adapter can map each section without null checks.
	empty := MusicCatalog{}
	empty.ensureSections()
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"tracks":[],"albums":[],"artists":[],"playlists":[],"latest_albums":[],"trending":[],"new_releases":[],"featured":[],"genres":[],"recommendations":[],"recommendations_based_on":"trending"}`
	if string(raw) != want {
		t.Errorf("empty catalog = %s", raw)
	}

	trackID := uuid.New()
	albumID := uuid.New()
	artistID := uuid.New()
	playlistID := uuid.New()
	catalog := MusicCatalog{
		Tracks:    []Asset{{ID: trackID, CreatorID: artistID, MediaType: TypeTrack, Title: "Eko Sunrise", AlbumID: &albumID, Visibility: "public", Access: "public", Status: "published", CreatorName: "Fola", CreatorHandle: "fola"}},
		Albums:    []AlbumSummary{{ID: albumID, CreatorID: artistID, Title: "Island Nights", Genre: "Afrobeats", CreatorName: "Fola", CreatorHandle: "fola", TrackCount: 1, Tracks: []TrackRef{{ID: trackID, Title: "Eko Sunrise"}}}},
		Artists:   []ArtistSummary{{ID: artistID, Handle: "fola", StageName: "Fola", Name: "Fola Ade", FollowerCount: 1200, VerifiedBadge: true, Tracks: []TrackRef{{ID: trackID, Title: "Eko Sunrise"}}, Albums: []AlbumRef{{ID: albumID, Title: "Island Nights"}}}},
		Playlists: []PlaylistSummary{{ID: playlistID, UserID: artistID, Title: "Lagos Nights", IsPublic: true, OwnerName: "Fola", AssetIDs: []uuid.UUID{trackID}, TrackCount: 1, Tracks: []TrackRef{{ID: trackID, Title: "Eko Sunrise"}}}},
		Genres:    []GenreSummary{{Genre: "Afrobeats", TrackCount: 1, AlbumCount: 1, ArtistCount: 1, TotalPlays: 42}},
	}
	catalog.ensureSections()
	raw, err = json.Marshal(catalog)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	sections := map[string][]map[string]interface{}{}
	for _, section := range []string{"tracks", "albums", "artists", "playlists", "latest_albums", "trending", "new_releases", "featured", "genres", "recommendations"} {
		var rows []map[string]interface{}
		if err := json.Unmarshal(decoded[section], &rows); err != nil {
			t.Fatalf("section %s is not an array: %s", section, raw)
		}
		sections[section] = rows
	}
	for _, section := range []string{"tracks", "albums", "artists", "playlists", "genres"} {
		if len(sections[section]) != 1 {
			t.Fatalf("%s has %d rows, want 1: %s", section, len(sections[section]), raw)
		}
	}
	if string(decoded["recommendations_based_on"]) != `"trending"` {
		t.Errorf("recommendations_based_on = %s", decoded["recommendations_based_on"])
	}
	// Track fields are the pre-existing Asset fields, unchanged.
	track := sections["tracks"][0]
	for _, field := range []string{"id", "creator_id", "media_type", "title", "album_id", "visibility", "access", "status", "play_count", "creator_name", "creator_handle", "created_at"} {
		if _, ok := track[field]; !ok {
			t.Errorf("track missing existing field %q: %s", field, raw)
		}
	}
	// Section fields the frontend adapter reads.
	if sections["albums"][0]["creator_name"] != "Fola" || sections["albums"][0]["creator_handle"] != "fola" {
		t.Errorf("album creator fields wrong: %s", raw)
	}
	if sections["albums"][0]["track_count"] != float64(1) || sections["playlists"][0]["track_count"] != float64(1) {
		t.Errorf("track_count fields wrong: %s", raw)
	}
	if sections["genres"][0]["genre"] != "Afrobeats" || sections["genres"][0]["total_plays"] != float64(42) {
		t.Errorf("genre fields wrong: %s", raw)
	}
	if sections["artists"][0]["stage_name"] != "Fola" || sections["artists"][0]["handle"] != "fola" {
		t.Errorf("artist identity fields wrong: %s", raw)
	}
	assetIDs, ok := sections["playlists"][0]["asset_ids"].([]interface{})
	if !ok || len(assetIDs) != 1 || assetIDs[0] != trackID.String() {
		t.Errorf("playlist asset_ids wrong: %s", raw)
	}
}
