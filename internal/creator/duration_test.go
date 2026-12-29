package creator

import "testing"

func TestCreateContentDurationAliases(t *testing.T) {
	sec, seconds := 187, 200
	if got := (createContentRequest{DurationSec: &sec}).durationSec(); got == nil || *got != 187 {
		t.Errorf("duration_sec alone = %v", got)
	}
	if got := (createContentRequest{DurationSeconds: &seconds}).durationSec(); got == nil || *got != 200 {
		t.Errorf("duration_seconds alone = %v", got)
	}
	both := createContentRequest{DurationSec: &sec, DurationSeconds: &seconds}
	if got := both.durationSec(); got == nil || *got != 187 {
		t.Errorf("both sent: duration_sec must win, got %v", got)
	}
	if got := (createContentRequest{}).durationSec(); got != nil {
		t.Errorf("neither sent = %v, want nil", got)
	}
}
