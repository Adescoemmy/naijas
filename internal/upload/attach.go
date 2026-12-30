package upload

import (
	"context"
	"strings"

	"github.com/google/uuid"
)

// VerifyImageRef is the attach step every image field shares: the
// client sends back what presign/confirm gave it — the object key,
// the public URL, or a signed display URL — and gets back the
// HEAD-verified upload. The caller stores Verified.ObjectKey in the
// *_url column (the canonical value; see storage.ResolveImageURL).
//
// Anything that is not the caller's own uploaded image is rejected:
// an arbitrary external URL, a dead Stitch link, or someone else's
// key can never be attached as a poster/avatar/cover/icon. The one
// external image the API serves, a Google OAuth avatar, is set by
// the server at sign-in, never through here.
func (s *Service) VerifyImageRef(ctx context.Context, ownerID uuid.UUID, ref string) (*Verified, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, &ValidationError{Code: "INVALID_IMAGE",
			Message: "image must be an uploaded file — upload it first, then send its object_key"}
	}
	if !s.Configured() {
		return nil, &ValidationError{Code: "STORAGE_NOT_CONFIGURED",
			Message: "uploads are not configured yet — storage credentials are missing"}
	}
	key := s.Storage.ExtractUploadKey(ref)
	if key == "" || !OwnsKey(ownerID, key) {
		return nil, &ValidationError{Code: "INVALID_IMAGE",
			Message: "image must be your own uploaded file — upload it first, then send its object_key"}
	}
	return s.Verify(ctx, ownerID, key, KindImage)
}

// ImageField resolves one optional image field from a create/update
// request into the value to store:
//
//   - field omitted (nil)      -> (nil, nil): leave unchanged / unset
//   - field sent empty ("")    -> pointer to "": clears the image
//     (the resolver reads "" as no image; gift_catalog.icon_url is
//     NOT NULL, so "" is also its cleared value)
//   - field echoes current     -> (nil, nil): the client sent back
//     the URL it was shown (e.g. a Google avatar on a name-only
//     profile save); nothing to change or re-verify
//   - own uploaded key/URL     -> pointer to the verified object key
//   - anything else            -> error: external/dead URLs are not
//     accepted as user-supplied images
//
// current is the resolved URL the client was last shown, or nil.
func (s *Service) ImageField(ctx context.Context, ownerID uuid.UUID, ref, current *string) (*string, error) {
	if ref == nil {
		return nil, nil
	}
	value := strings.TrimSpace(*ref)
	if value == "" {
		empty := ""
		return &empty, nil
	}
	if current != nil && value == strings.TrimSpace(*current) {
		return nil, nil
	}
	verified, err := s.VerifyImageRef(ctx, ownerID, value)
	if err != nil {
		return nil, err
	}
	return &verified.ObjectKey, nil
}
