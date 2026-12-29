package security

import "testing"

func TestValidatePassword(t *testing.T) {
	cases := []struct {
		name     string
		password string
		email    string
		handle   string
		wantErr  bool
	}{
		{"strong passphrase", "correct horse battery staple", "ada@example.com", "ada", false},
		{"ten mixed chars", "Tr7!mangoZ", "ada@example.com", "ada", false},
		{"too short (old minimum)", "Tr7!mang", "ada@example.com", "ada", true},
		{"nine chars", "Tr7!mango", "ada@example.com", "ada", true},
		{"common", "password123", "ada@example.com", "ada", true},
		{"common with suffix stripped", "qwerty12345!", "ada@example.com", "ada", true},
		{"common naija guess", "naijastream", "ada@example.com", "ada", true},
		{"equals handle", "adacreator", "ada@example.com", "adacreator", true},
		{"equals email local part", "adacreator", "adacreator@example.com", "ada", true},
		{"all same char", "aaaaaaaaaa", "ada@example.com", "ada", true},
		{"empty", "", "ada@example.com", "ada", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidatePassword(tc.password, 0, tc.email, tc.handle)
			if tc.wantErr && err == nil {
				t.Errorf("ValidatePassword(%q) = nil, want error", tc.password)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("ValidatePassword(%q) = %v, want nil", tc.password, err)
			}
		})
	}

	// A configured minimum overrides the default.
	if err := ValidatePassword("Tr7!mangoZ", 12, "", ""); err == nil {
		t.Error("minLength=12 should reject a 10-character password")
	}
	// Over-long input is rejected before hashing.
	long := make([]byte, MaxPasswordLength+1)
	for i := range long {
		long[i] = 'a' + byte(i%26)
	}
	if err := ValidatePassword(string(long), 0, "", ""); err == nil {
		t.Error("over-long password should be rejected")
	}
}
