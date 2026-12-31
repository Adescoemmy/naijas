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

func TestMaskedPayoutDestination(t *testing.T) {
	bank, acct := "GTBank", "0123454819"
	if got := MaskedPayoutDestination(&bank, &acct); got != "GTBank · •••• 4819" {
		t.Errorf("MaskedPayoutDestination = %q", got)
	}
	if got := MaskedPayoutDestination(nil, nil); got != "" {
		t.Errorf("empty destination = %q, want empty", got)
	}
	short := "12"
	if got := MaskedPayoutDestination(nil, &short); got != "••••" {
		t.Errorf("short account = %q, want masked", got)
	}
}
