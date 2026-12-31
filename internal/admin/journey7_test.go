package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNormalizeKeyword(t *testing.T) {
	cases := map[string]string{
		"  Restream-Link ": "restream-link",
		"FREE   MONEY":     "free money",
		"":                 "",
		"   ":              "",
	}
	for in, want := range cases {
		if got := NormalizeKeyword(in); got != want {
			t.Errorf("NormalizeKeyword(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestValidatePlan(t *testing.T) {
	str := func(s string) *string { return &s }
	num := func(n int) *int { return &n }

	good := planRequest{Code: str("vip_monthly"), Name: str("VIP"), BillingPeriod: str("monthly"), PriceNGN: num(750000)}
	if !validatePlan(httptest.NewRecorder(), good, true) {
		t.Fatal("valid plan rejected")
	}
	for name, req := range map[string]planRequest{
		"bad code":       {Code: str("VIP Monthly!"), Name: str("VIP")},
		"missing name":   {Code: str("vip_monthly")},
		"bad period":     {Code: str("vip_monthly"), Name: str("VIP"), BillingPeriod: str("weekly")},
		"negative price": {Code: str("vip_monthly"), Name: str("VIP"), PriceNGN: num(-1)},
		"streams range":  {Code: str("vip_monthly"), Name: str("VIP"), MaxStreams: num(99)},
	} {
		rec := httptest.NewRecorder()
		if validatePlan(rec, req, true) {
			t.Errorf("%s: invalid plan accepted", name)
		}
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, rec.Code)
		}
	}
}

// Writes without a configured pool must fail clearly, never fake success.
func TestJourney7HandlersNeedPool(t *testing.T) {
	h := &Handler{}
	for name, handler := range map[string]http.HandlerFunc{
		"UpdateEvent": h.UpdateEvent,
		"UpdateMusic": h.UpdateMusic,
		"VideoLog":    h.VideoLog,
		"ListPlans":   h.ListSubscriptionPlans,
		"GetUser":     h.GetUser,
		"Diagnostics": h.StreamDiagnostics,
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPatch, "/admin/x/00000000-0000-0000-0000-000000000001",
			strings.NewReader(`{"is_featured":true}`))
		handler(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s without pool: status %d, want 503", name, rec.Code)
		}
	}
}
