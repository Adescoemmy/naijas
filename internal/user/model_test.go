package user

import "testing"

func TestPublicViewDefaults(t *testing.T) {
	u := &User{FullName: "Test", Handle: "test", Role: RoleViewer}
	v := u.ToPublicView()
	if v.KycStatus != "none" || v.PreferredCurrency != "NGN" || v.WalletBalance != 0 {
		t.Fatalf("defaults = %+v", v)
	}
	u.PreferredCurrency = "USD"
	if v := u.ToPublicView(); v.PreferredCurrency != "USD" {
		t.Fatalf("currency = %q", v.PreferredCurrency)
	}
}
