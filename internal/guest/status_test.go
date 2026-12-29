package guest

import "testing"

func TestGuestStatusAllowed(t *testing.T) {
	if !guestStatusAllowed("Buyer@Example.com", "buyer@example.com") {
		t.Fatal("same email different case must be allowed")
	}
	if !guestStatusAllowed("buyer@example.com", " buyer@example.com ") {
		t.Fatal("surrounding spaces must be trimmed")
	}
	if guestStatusAllowed("buyer@example.com", "other@example.com") {
		t.Fatal("different email must not poll someone else's purchase")
	}
	if guestStatusAllowed("buyer@example.com", "") {
		t.Fatal("empty email must not be allowed")
	}
}
