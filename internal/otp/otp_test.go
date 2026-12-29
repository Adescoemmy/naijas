package otp

import (
	"strings"
	"testing"
)

func TestGenerateAndHash(t *testing.T) {
	raw, hash, err := Generate()
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(raw) != 6 || strings.Trim(raw, "0123456789") != "" {
		t.Errorf("raw code %q is not 6 digits", raw)
	}
	if hash == raw || len(hash) != 64 {
		t.Errorf("hash %q should be a SHA-256 hex digest, never the raw code", hash)
	}
	if Hash(raw) != hash {
		t.Error("Hash(raw) must reproduce the stored hash for verification")
	}
	other, _, _ := Generate()
	if other != raw && Hash(other) == hash {
		t.Error("different codes must hash differently")
	}
}
