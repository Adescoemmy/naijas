package auth

import "testing"

func TestLoginSecondFactor(t *testing.T) {
	if got := loginSecondFactor(false, ""); got != secondFactorNone {
		t.Fatalf("2FA off, no code = %v, want none", got)
	}
	if got := loginSecondFactor(false, "123456"); got != secondFactorNone {
		t.Fatalf("2FA off, stray code = %v, want none", got)
	}
	if got := loginSecondFactor(true, ""); got != secondFactorSendCode {
		t.Fatalf("2FA on, no code = %v, want send", got)
	}
	if got := loginSecondFactor(true, "123456"); got != secondFactorVerifyCode {
		t.Fatalf("2FA on, code = %v, want verify", got)
	}
}
