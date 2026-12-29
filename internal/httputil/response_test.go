package httputil

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDecodeStrict(t *testing.T) {
	type body struct {
		Email string `json:"email"`
	}
	cases := []struct {
		name    string
		payload string
		wantErr bool
	}{
		{"valid", `{"email":"a@b.co"}`, false},
		{"unknown field", `{"email":"a@b.co","admin":true}`, true},
		{"trailing object", `{"email":"a@b.co"}{"email":"evil@b.co"}`, true},
		{"trailing garbage", `{"email":"a@b.co"} xyz`, true},
		{"malformed", `{"email":`, true},
		{"empty", ``, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var dst body
			req := httptest.NewRequest("POST", "/", strings.NewReader(tc.payload))
			err := Decode(req, &dst)
			if tc.wantErr && err == nil {
				t.Errorf("Decode(%s) = nil, want error", tc.payload)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("Decode(%s) = %v, want nil", tc.payload, err)
			}
		})
	}

	// Lenient allows unknown fields but still rejects trailing data.
	var dst body
	req := httptest.NewRequest("POST", "/", strings.NewReader(`{"email":"a@b.co","extra":1}`))
	if err := DecodeLenient(req, &dst); err != nil {
		t.Errorf("DecodeLenient unknown field: %v", err)
	}
	req = httptest.NewRequest("POST", "/", strings.NewReader(`{"email":"a@b.co"}{}`))
	if err := DecodeLenient(req, &dst); err == nil {
		t.Error("DecodeLenient trailing object should fail")
	}
}
