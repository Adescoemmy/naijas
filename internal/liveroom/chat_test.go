package liveroom

import "testing"

func TestContainsBlockedKeyword(t *testing.T) {
	keywords := []string{"spam", "Free Money", "  crypto-giveaway  "}

	cases := []struct {
		body string
		want bool
	}{
		{"this is spam", true},
		{"THIS IS SPAM", true},                  // case-insensitive
		{"spamming the chat", true},             // substring, not whole-word
		{"get FREE money now", true},            // multi-word, case-insensitive
		{"join my crypto-giveaway today", true}, // keyword whitespace trimmed
		{"great stream, love the music", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := ContainsBlockedKeyword(tc.body, keywords); got != tc.want {
			t.Errorf("ContainsBlockedKeyword(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
}

func TestContainsBlockedKeywordIgnoresEmptyKeywords(t *testing.T) {
	// A blank row in moderation_keywords must never block every message
	// (strings.Contains(body, "") is always true).
	if ContainsBlockedKeyword("hello everyone", []string{"", "   "}) {
		t.Fatal("empty keywords blocked a clean message")
	}
	if ContainsBlockedKeyword("hello everyone", nil) {
		t.Fatal("no keywords blocked a clean message")
	}
}
