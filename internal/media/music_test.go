package media

import (
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestShouldCountPlay(t *testing.T) {
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	recent := now.Add(-10 * time.Second)
	edge := now.Add(-PlayCountWindow)
	old := now.Add(-time.Hour)
	if !shouldCountPlay(nil, now, PlayCountWindow) {
		t.Error("first play must count")
	}
	if shouldCountPlay(&recent, now, PlayCountWindow) {
		t.Error("replay inside the window must not count")
	}
	if !shouldCountPlay(&edge, now, PlayCountWindow) {
		t.Error("play exactly one window later must count")
	}
	if !shouldCountPlay(&old, now, PlayCountWindow) {
		t.Error("play after the window must count")
	}
}

func TestMergeRelated(t *testing.T) {
	a, b, c, d := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	primary := []Asset{{ID: a}, {ID: b}}
	fill := []Asset{{ID: b}, {ID: c}, {ID: d}}

	got := mergeRelated(primary, fill, 3)
	if len(got) != 3 || got[0].ID != a || got[1].ID != b || got[2].ID != c {
		t.Fatalf("mergeRelated = %+v, want [a b c]", got)
	}
	if got := mergeRelated(primary, fill, 10); len(got) != 4 {
		t.Fatalf("mergeRelated uncapped = %d rows, want 4 (deduped)", len(got))
	}
	if got := mergeRelated(nil, nil, 12); len(got) != 0 {
		t.Fatalf("mergeRelated empty = %d rows, want 0", len(got))
	}
}

func TestParseLimitOffset(t *testing.T) {
	cases := []struct {
		query             string
		defaultLimit      int
		wantLimit, wantOf int
	}{
		{"", 20, 20, 0},
		{"limit=5&offset=10", 20, 5, 10},
		{"limit=0", 20, 1, 0},
		{"limit=5000", 20, 100, 0},
		{"limit=abc&offset=-3", 20, 20, 0},
		{"offset=999999", 50, 50, 10000},
	}
	for _, tc := range cases {
		q, err := url.ParseQuery(tc.query)
		if err != nil {
			t.Fatal(err)
		}
		limit, offset := parseLimitOffset(q, tc.defaultLimit)
		if limit != tc.wantLimit || offset != tc.wantOf {
			t.Errorf("parseLimitOffset(%q, %d) = %d, %d; want %d, %d",
				tc.query, tc.defaultLimit, limit, offset, tc.wantLimit, tc.wantOf)
		}
	}
}

func TestLikePattern(t *testing.T) {
	if got := likePattern(""); got != "" {
		t.Errorf("empty query = %q, want no-filter sentinel", got)
	}
	if got := likePattern("  afro  "); got != "%afro%" {
		t.Errorf("likePattern = %q", got)
	}
	if got := likePattern("100%_x"); got != `%100\%\_x%` {
		t.Errorf("wildcards must be escaped, got %q", got)
	}
}
