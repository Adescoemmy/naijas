package media

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Journey 4 contracts: album detail carries artist identity + the
// playlists featuring it; library download rows carry duration so the
// row can show/play with its length, expired rows included.
func TestJourney4AlbumAndDownloadJSON(t *testing.T) {
	duration := 222
	album := Album{
		ID:           uuid.New(),
		Title:        "African Giant",
		ArtistName:   "Burna Boy",
		ArtistHandle: "burnaboy",
		Playlists: []PlaylistSummary{
			{ID: uuid.New(), Title: "Afro Heat", IsPublic: true, OwnerName: "Naija Stream"},
		},
	}
	raw, err := json.Marshal(album)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"artist_name":"Burna Boy"`, `"artist_handle":"burnaboy"`, `"playlists":[`, `"is_public":true`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("album JSON missing %s: %s", want, raw)
		}
	}

	entry := DownloadEntry{ID: uuid.New(), AssetID: uuid.New(), Title: "Higher", DurationSec: &duration}
	raw, err = json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"duration_sec":222`) {
		t.Errorf("download JSON missing duration_sec: %s", raw)
	}
}
