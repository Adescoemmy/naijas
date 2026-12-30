package gift

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCatalogItemIconOmittedWhenNoUpload(t *testing.T) {
	// No uploaded icon: icon_url is omitted so the frontend uses
	// its bundled gift artwork by code.
	raw, err := json.Marshal(CatalogItem{Code: "rose", Name: "Rose", CoinCost: 10})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "icon_url") {
		t.Fatalf("icon_url present without upload: %s", raw)
	}
	icon := "https://cdn.example.com/uploads/admin/gift_icon/rose.webp"
	raw, err = json.Marshal(CatalogItem{Code: "rose", Name: "Rose", CoinCost: 10, IconURL: &icon})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"icon_url":"`+icon+`"`) {
		t.Fatalf("resolved icon missing: %s", raw)
	}
}
