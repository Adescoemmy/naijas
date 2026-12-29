package event

import "testing"

func TestSlugify(t *testing.T) {
	if got := slugify("Lagos Live! 2026"); got != "lagos-live-2026" {
		t.Errorf("got %q", got)
	}
	if got := slugify("!!!"); got != "event" {
		t.Errorf("got %q", got)
	}
}
