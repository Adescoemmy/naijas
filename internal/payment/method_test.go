package payment

import (
	"testing"
	"time"
)

func TestNormalizePaymentMethod(t *testing.T) {
	cases := map[string]string{
		"":              MethodCard, // older clients omit the field
		"card":          MethodCard,
		"bank_transfer": MethodBankTransfer,
		" USSD ":        MethodUSSD,
		"mobile_wallet": MethodMobileWallet,
	}
	for raw, want := range cases {
		got, err := NormalizePaymentMethod(raw)
		if err != nil || got != want {
			t.Errorf("NormalizePaymentMethod(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	if _, err := NormalizePaymentMethod("bitcoin"); err == nil {
		t.Error("unknown method should be rejected, not defaulted")
	}
}

func TestMethodChannelMapping(t *testing.T) {
	// Paystack popup presents card/bank/USSD itself: no channel
	// restriction may be sent, whatever legacy method was stored.
	for _, method := range []string{MethodCard, MethodBankTransfer, MethodUSSD, MethodMobileWallet, ""} {
		if got := PaystackChannels(method); got != nil {
			t.Errorf("PaystackChannels(%q) = %v; want nil (unrestricted)", method, got)
		}
		if got := FlutterwavePaymentOptions(method); got != "" {
			t.Errorf("FlutterwavePaymentOptions(%q) = %q; want empty (unrestricted)", method, got)
		}
	}
}

func TestCheckoutExpiry(t *testing.T) {
	now := time.Date(2026, 12, 27, 11, 0, 0, 0, time.UTC)
	if got := CheckoutExpiry(MethodBankTransfer, now, 30*time.Minute); !got.Equal(now.Add(15 * time.Minute)) {
		t.Errorf("bank transfer expiry = %v; want now+15m", got)
	}
	if got := CheckoutExpiry(MethodCard, now, 30*time.Minute); !got.Equal(now.Add(30 * time.Minute)) {
		t.Errorf("card expiry = %v; want now+TTL", got)
	}
	if got := CheckoutExpiry(MethodUSSD, now, 0); !got.Equal(now.Add(30 * time.Minute)) {
		t.Errorf("zero TTL should fall back to 30m, got %v", got)
	}
}

func TestExpiresInSecondsAndExpiredCheck(t *testing.T) {
	now := time.Date(2026, 12, 27, 11, 0, 0, 0, time.UTC)
	past := now.Add(-time.Minute)
	future := now.Add(90 * time.Second)
	if got := ExpiresInSeconds(&future, now); got != 90 {
		t.Errorf("ExpiresInSeconds(future) = %d; want 90", got)
	}
	if got := ExpiresInSeconds(&past, now); got != 0 {
		t.Errorf("ExpiresInSeconds(past) = %d; want clamped 0", got)
	}
	if got := ExpiresInSeconds(nil, now); got != 0 {
		t.Errorf("ExpiresInSeconds(nil) = %d; want 0", got)
	}
	tx := &Transaction{Status: StatusPending, PaymentMethod: MethodBankTransfer, ExpiresAt: &past}
	if !IsExpiredBankTransfer(tx, now) {
		t.Error("pending bank transfer past expiry should count as expired")
	}
	tx.Status = StatusSucceeded
	if IsExpiredBankTransfer(tx, now) {
		t.Error("a succeeded transaction must never be flipped to expired")
	}
}
