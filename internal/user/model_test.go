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

func TestPublicViewFiltersDeadAvatar(t *testing.T) {
	dead := "https://lh3.googleusercontent.com/aida-public/dead"
	u := &User{AvatarURL: &dead}
	if v := u.ToPublicView(); v.AvatarURL != nil {
		t.Fatalf("dead stitch avatar leaked: %q", *v.AvatarURL)
	}
	google := "https://lh3.googleusercontent.com/a/real-google-avatar"
	u.AvatarURL = &google
	if v := u.ToPublicView(); v.AvatarURL == nil || *v.AvatarURL != google {
		t.Fatalf("google avatar = %v, want passthrough", v.AvatarURL)
	}
	key := "uploads/11111111-1111-1111-1111-111111111111/avatar/me.png"
	u.AvatarURL = &key
	if v := u.ToPublicView(); v.AvatarURL != nil {
		t.Fatalf("bare upload key leaked: %q", *v.AvatarURL)
	}
}
