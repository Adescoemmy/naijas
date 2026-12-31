package liveroom

import (
	"testing"

	"github.com/google/uuid"
)

func TestValidRoomCover(t *testing.T) {
	creator := uuid.New()
	own := "uploads/" + creator.String() + "/poster/abc-cover.png"
	for _, ok := range []string{"", own, "https://cdn.example.com/cover.png"} {
		if !validRoomCover(creator, ok) {
			t.Errorf("validRoomCover(%q) = false, want true", ok)
		}
	}
	other := "uploads/" + uuid.New().String() + "/poster/abc-cover.png"
	for _, bad := range []string{other, "javascript:alert(1)", "data:image/png;base64,x", "/relative.png", "http://cdn.example.com/c.png"} {
		if validRoomCover(creator, bad) {
			t.Errorf("validRoomCover(%q) = true, want false", bad)
		}
	}
}
