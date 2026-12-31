package media

import "testing"

// Journey 6: Manage Content needs a real draft state and a rejected
// state that does not read back as Draft.
func TestNormalizeContentStatusJourney6(t *testing.T) {
	for raw, want := range map[string]string{
		"draft":     "draft",
		"rejected":  "rejected",
		"pending":   "uploading",
		"published": "published",
	} {
		got, ok := NormalizeContentStatus(raw)
		if !ok || got != want {
			t.Fatalf("NormalizeContentStatus(%q) = %q, %v; want %q", raw, got, ok, want)
		}
	}
	if _, ok := NormalizeContentStatus("bogus"); ok {
		t.Fatal("bogus status accepted")
	}
}
