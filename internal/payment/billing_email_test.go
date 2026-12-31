package payment

import "testing"

func TestValidBillingEmail(t *testing.T) {
	valid := []string{"chidi@lagosmail.ng", "a.b+tag@example.co.uk"}
	for _, email := range valid {
		if !validBillingEmail(email) {
			t.Errorf("expected %q to be valid", email)
		}
	}
	invalid := []string{"", "no-at.example.com", "a@nodot", "a b@example.com", "@example.com", "a@example.com."}
	for _, email := range invalid {
		if validBillingEmail(email) {
			t.Errorf("expected %q to be invalid", email)
		}
	}
}
