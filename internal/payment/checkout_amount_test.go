package payment

import "testing"

func TestNormalizeCurrencyAndClientAmount(t *testing.T) {
	if c, ok := normalizeCurrency(" usd "); !ok || c != "USD" {
		t.Errorf("usd: %q %v", c, ok)
	}
	if _, ok := normalizeCurrency("EUR"); ok {
		t.Error("EUR must be rejected")
	}
	amount := 1000
	if !clientAmountOK(&amount, nil, 1000) || clientAmountOK(&amount, nil, 500000) {
		t.Error("client amount must match the tier price in the chosen currency")
	}
	if !clientAmountOK(nil, nil, 1000) {
		t.Error("omitted amount is fine (server price wins)")
	}
}
