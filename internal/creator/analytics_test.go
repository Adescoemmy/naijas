package creator

import "testing"

func TestParseAnalyticsRange(t *testing.T) {
	for raw, want := range map[string]int{"": 30, "7d": 7, "30d": 30, "90d": 90} {
		got, err := ParseAnalyticsRange(raw)
		if err != nil || got != want {
			t.Errorf("ParseAnalyticsRange(%q) = %d, %v; want %d", raw, got, err, want)
		}
	}
	if _, err := ParseAnalyticsRange("365d"); err == nil {
		t.Error("unsupported range should be rejected")
	}
}
