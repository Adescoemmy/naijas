package media

import (
	"testing"

	"github.com/google/uuid"
)

func TestPlaybackAllowed(t *testing.T) {
	owner := uuid.New()
	viewer := uuid.New()
	cases := []struct {
		name       string
		visibility string
		userID     uuid.UUID
		hasUser    bool
		hasSub     bool
		want       bool
	}{
		{"public guest", "public", uuid.Nil, false, false, true},
		{"unlisted guest", "unlisted", uuid.Nil, false, false, true},
		{"subscribers guest", "subscribers", uuid.Nil, false, false, false},
		{"subscribers viewer no sub", "subscribers", viewer, true, false, false},
		{"subscribers viewer with sub", "subscribers", viewer, true, true, true},
		{"subscribers owner no sub", "subscribers", owner, true, false, true},
	}
	for _, tc := range cases {
		asset := &Asset{CreatorID: owner, Visibility: tc.visibility, Status: "published"}
		if got := playbackAllowed(asset, tc.userID, tc.hasUser, tc.hasSub); got != tc.want {
			t.Errorf("%s: playbackAllowed = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestVisibleForPlayback(t *testing.T) {
	owner := uuid.New()
	viewer := uuid.New()
	for _, status := range []string{"uploading", "processing", "failed"} {
		asset := &Asset{CreatorID: owner, Status: status}
		if visibleForPlayback(asset, viewer, true) {
			t.Errorf("%s asset visible to viewer", status)
		}
		if visibleForPlayback(asset, uuid.Nil, false) {
			t.Errorf("%s asset visible to guest", status)
		}
		if !visibleForPlayback(asset, owner, true) {
			t.Errorf("%s asset not visible to owner", status)
		}
	}
	published := &Asset{CreatorID: owner, Status: "published"}
	if !visibleForPlayback(published, uuid.Nil, false) {
		t.Error("published asset not visible to guest")
	}
}

func TestStripPublicURLs(t *testing.T) {
	key := "uploads/creator/audio/track.mp3"
	coverKey := "uploads/creator/poster/cover.jpg"
	coverURL := "https://media.example.com/cover.jpg"
	asset := &Asset{ObjectKey: &key, HLSMasterURL: &key, CoverObjectKey: &coverKey, CoverURL: &coverURL}
	stripPublicURLs(asset)
	if asset.ObjectKey != nil || asset.HLSMasterURL != nil || asset.CoverObjectKey != nil {
		t.Fatalf("keys leaked: %+v", asset)
	}
	if asset.CoverURL == nil || *asset.CoverURL != coverURL {
		t.Fatal("display cover URL must survive stripping")
	}
}
