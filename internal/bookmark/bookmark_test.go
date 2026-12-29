package bookmark

import "testing"

func TestValidTargetType(t *testing.T) {
	for _, target := range []string{"event", "live_room", "media_asset", "forum_post", "album", "playlist"} {
		if !ValidTargetType(target) {
			t.Fatalf("%q must be a valid bookmark target", target)
		}
	}
	for _, target := range []string{"", "track", "user", "ALBUM"} {
		if ValidTargetType(target) {
			t.Fatalf("%q must not be a valid bookmark target", target)
		}
	}
}
