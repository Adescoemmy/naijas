package ws

import (
	"net/http/httptest"
	"testing"
)

func TestCheckOriginExactList(t *testing.T) {
	h := &Handler{AllowedOrigins: []string{"http://localhost:3000", "https://app.example.com"}}
	cases := []struct {
		origin string
		want   bool
	}{
		{"", true}, // non-browser client; JWT still gates
		{"http://localhost:3000", true},
		{"https://app.example.com", true},
		{"https://evil.vercel.app", false},
		{"http://localhost:4000", false},
		{"https://app.example.com.evil.com", false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest("GET", "/api/v1/ws", nil)
		req.Host = "api.example.com"
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if got := h.checkOrigin(req); got != tc.want {
			t.Errorf("origin %q: got %v, want %v", tc.origin, got, tc.want)
		}
	}
}
