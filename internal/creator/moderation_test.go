package creator

import "testing"

func TestNormalizeKeywords(t *testing.T) {
	got := NormalizeKeywords([]string{" Spam ", "spam", "", "  ", "scam", "SCAM"})
	if len(got) != 2 || got[0] != "Spam" || got[1] != "scam" {
		t.Errorf("got %v", got)
	}
}
