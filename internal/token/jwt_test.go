package token

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestMFAClaimRoundTrip(t *testing.T) {
	m := NewJWTManager("test-secret", time.Minute)
	id := uuid.New()

	plain, err := m.GenerateAccessToken(id, "super_admin")
	if err != nil {
		t.Fatal(err)
	}
	claims, err := m.ParseAccessToken(plain)
	if err != nil {
		t.Fatal(err)
	}
	if claims.MFA {
		t.Fatal("regular login token must not carry mfa")
	}

	admin, err := m.GenerateAccessTokenWithMFA(id, "super_admin", true)
	if err != nil {
		t.Fatal(err)
	}
	claims, err = m.ParseAccessToken(admin)
	if err != nil {
		t.Fatal(err)
	}
	if !claims.MFA || claims.Role != "super_admin" || claims.UserID != id {
		t.Fatalf("admin claims = %+v", claims)
	}
}
