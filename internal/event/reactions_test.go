package event

import (
	"net/http/httptest"
	"testing"
)

func TestTierPriceForCurrency(t *testing.T) {
	tier := &TicketTier{PriceNGN: 500000, PriceUSD: 1000, PriceGBP: 800}
	if got := tier.PriceFor("NGN"); got != 500000 {
		t.Errorf("NGN: got %d", got)
	}
	if got := tier.PriceFor("USD"); got != 1000 {
		t.Errorf("USD: got %d", got)
	}
	if got := tier.PriceFor("GBP"); got != 800 {
		t.Errorf("GBP: got %d", got)
	}
	// Unsupported currency must never fall back to the NGN price.
	if got := tier.PriceFor("EUR"); got != 0 {
		t.Errorf("EUR: got %d, want 0", got)
	}
	if SupportedCurrency("EUR") || !SupportedCurrency("USD") {
		t.Error("SupportedCurrency mismatch")
	}
}

func TestListFilterFromQuery(t *testing.T) {
	r := httptest.NewRequest("GET", "/events?from=2026-12-01&to=2026-12-31&sort=starts_asc&status=scheduled,live", nil)
	f, msg := listFilterFromQuery(r, 20)
	if msg != "" {
		t.Fatalf("msg %q", msg)
	}
	if f.From == nil || f.From.Day() != 1 || f.To == nil || f.To.Day() != 1 || f.To.Month() != 1 {
		t.Errorf("bare-date to must be inclusive: from=%v to=%v", f.From, f.To)
	}
	if len(f.Statuses) != 2 || f.Sort != "starts_asc" {
		t.Errorf("filter %+v", f)
	}
	r = httptest.NewRequest("GET", "/events?status=draft", nil)
	if _, msg := listFilterFromQuery(r, 20); msg == "" {
		t.Error("draft status must be rejected on the public list")
	}
}
