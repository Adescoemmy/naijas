package upload

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"

	"naija-stream-auth/internal/storage"
)

// Store is the uploads-table surface the service needs. *Repository
// satisfies it; tests use a fake. Nil Store = stateless mode (the
// pre-004 fallback): ownership comes from the key prefix and confirm
// is a bare HEAD check.
type Store interface {
	Create(ctx context.Context, rec Record) error
	FindByKey(ctx context.Context, creatorID uuid.UUID, objectKey string) (*Record, error)
	MarkConfirmed(ctx context.Context, objectKey string, actualSize int64) error
	MarkFailed(ctx context.Context, objectKey string) error
	MarkRegistered(ctx context.Context, objectKey string, assetID uuid.UUID) error
	MarkRegisteredAlbum(ctx context.Context, objectKey string, albumID uuid.UUID) error
	MarkDeleted(ctx context.Context, objectKey string) error
}

// Service is the shared upload logic behind the HTTP handlers and the
// studio content/album registration in internal/creator: presign
// bookkeeping, HEAD verification and storage deletion.
type Service struct {
	Storage *storage.Client
	Store   Store
	Limits  Limits
}

func (s *Service) Configured() bool {
	return s != nil && s.Storage.Configured()
}

// Verified is a HEAD-checked upload, safe to register in the catalog.
type Verified struct {
	ObjectKey   string
	Kind        string
	ContentType string
	SizeBytes   int64
	PublicURL   string // image kinds only; "" without a public base
	// DisplayURL is what a response may show for an image upload:
	// the public URL when configured, else a signed GET. Attach
	// flows store ObjectKey, never this — it can expire.
	DisplayURL string
}

// OwnsKey reports whether objectKey sits under the creator's upload
// prefix. Presign only ever mints keys there, so anything else is not
// an upload this creator made.
func OwnsKey(creatorID uuid.UUID, objectKey string) bool {
	return strings.HasPrefix(objectKey, "uploads/"+creatorID.String()+"/")
}

// findRecord loads the uploads row, tolerating stateless mode and a
// not-yet-migrated table. A row owned by someone else reads as
// ErrNotFound from the repository (no existence leak).
func (s *Service) findRecord(ctx context.Context, creatorID uuid.UUID, objectKey string) (*Record, error) {
	if s.Store == nil {
		return nil, nil
	}
	rec, err := s.Store.FindByKey(ctx, creatorID, objectKey)
	if errors.Is(err, ErrNotFound) || IsMissingTable(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return rec, nil
}

// Verify HEAD-checks an uploaded object before it is confirmed or
// registered: the object must exist under the creator's prefix, its
// real size must fit the kind cap, and its stored type must match
// what was presigned. wantKind ("" = any) pins the expected kind, so
// a poster upload can't be registered as a track. On success the row
// is marked confirmed (best-effort in stateless mode).
func (s *Service) Verify(ctx context.Context, creatorID uuid.UUID, objectKey, wantKind string) (*Verified, error) {
	if !s.Configured() {
		return nil, &ValidationError{Code: "STORAGE_NOT_CONFIGURED",
			Message: "uploads are not configured yet — storage credentials are missing"}
	}
	objectKey = strings.TrimSpace(objectKey)
	if objectKey == "" || !OwnsKey(creatorID, objectKey) {
		return nil, &ValidationError{Code: "INVALID_OBJECT_KEY",
			Message: "object_key is not an upload belonging to you"}
	}

	rec, err := s.findRecord(ctx, creatorID, objectKey)
	if err != nil {
		return nil, err
	}
	kind := wantKind
	declaredType := ""
	if rec != nil {
		switch rec.Status {
		case StatusDeleted:
			return nil, &ValidationError{Code: "UPLOAD_DELETED", Message: "this upload was deleted"}
		case StatusRegistered:
			return nil, &ValidationError{Code: "ALREADY_REGISTERED",
				Message: "this upload is already registered in your catalog"}
		case StatusFailed:
			return nil, &ValidationError{Code: "UPLOAD_FAILED",
				Message: "this upload failed verification; upload the file again"}
		}
		if wantKind != "" && rec.Kind != wantKind &&
			!(IsImageKind(rec.Kind) && (wantKind == KindImage || IsImageKind(wantKind))) {
			return nil, &ValidationError{Code: "KIND_MISMATCH",
				Message: "uploaded file kind does not match the content being created"}
		}
		kind = rec.Kind
		declaredType = rec.ContentType
	}
	if kind == "" || kind == KindImage {
		// Stateless (no uploads row): the key's kind segment names
		// the kind presign minted it for, so its cap applies;
		// fall back to the extension. HEAD type is checked below.
		kind = kindFromKey(objectKey)
		if kind == "" {
			kind = kindForExtension(objectKey)
		}
		if kind == "" {
			return nil, &ValidationError{Code: "INVALID_OBJECT_KEY",
				Message: "cannot tell what kind of file this upload is"}
		}
	}

	info, err := s.Storage.Head(ctx, objectKey)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, &ValidationError{Code: "UPLOAD_NOT_FOUND",
			Message: "uploaded file was not found in storage — the upload may not have finished"}
	}
	if err != nil {
		return nil, err
	}
	if err := s.Limits.ValidateActual(kind, declaredType, info.ContentType, info.SizeBytes); err != nil {
		if rec != nil && s.Store != nil {
			_ = s.Store.MarkFailed(ctx, objectKey)
		}
		// Oversized/wrong-type bytes should not sit in the bucket
		// waiting for a retry that can never pass; remove them.
		_ = s.Storage.Delete(ctx, objectKey)
		return nil, err
	}
	if rec != nil && s.Store != nil {
		_ = s.Store.MarkConfirmed(ctx, objectKey, info.SizeBytes)
	}

	v := &Verified{
		ObjectKey:   objectKey,
		Kind:        kind,
		ContentType: info.ContentType,
		SizeBytes:   info.SizeBytes,
	}
	if IsImageKind(kind) {
		v.PublicURL = s.Storage.PublicURL(objectKey)
		if display := s.Storage.ResolveImageURL(&objectKey); display != nil {
			v.DisplayURL = *display
		}
	}
	return v, nil
}

// kindFromKey reads the kind segment presign put in the key
// (uploads/<owner>/<kind>/<file>); "" when it is not a known kind.
func kindFromKey(objectKey string) string {
	parts := strings.Split(objectKey, "/")
	if len(parts) < 4 {
		return ""
	}
	if kind, ok := NormalizeKind(parts[2]); ok && kind != "" {
		return kind
	}
	return ""
}

func kindForExtension(objectKey string) string {
	lower := strings.ToLower(objectKey)
	// Image extensions map to poster (the generic image kind) so the
	// answer does not depend on map iteration order.
	for _, exts := range imageTypes {
		for _, ext := range exts {
			if strings.HasSuffix(lower, ext) {
				return KindPoster
			}
		}
	}
	for kind, types := range allowedTypes {
		for _, exts := range types {
			for _, ext := range exts {
				if strings.HasSuffix(lower, ext) {
					return kind
				}
			}
		}
	}
	return ""
}

// MarkRegistered links an upload to the asset/album created from it.
// Best-effort: catalog creation must not fail because bookkeeping did.
func (s *Service) MarkRegistered(ctx context.Context, objectKey string, assetID uuid.UUID) {
	if s != nil && s.Store != nil && objectKey != "" {
		_ = s.Store.MarkRegistered(ctx, objectKey, assetID)
	}
}

func (s *Service) MarkRegisteredAlbum(ctx context.Context, objectKey string, albumID uuid.UUID) {
	if s != nil && s.Store != nil && objectKey != "" {
		_ = s.Store.MarkRegisteredAlbum(ctx, objectKey, albumID)
	}
}

// DeleteFile removes one unregistered upload (storage object + row).
// A registered file belongs to a catalog asset/album: deleting it
// here would leave the catalog pointing at missing bytes, so it is
// refused — delete the content instead, which removes both.
func (s *Service) DeleteFile(ctx context.Context, creatorID uuid.UUID, objectKey string) error {
	if !s.Configured() {
		return &ValidationError{Code: "STORAGE_NOT_CONFIGURED",
			Message: "uploads are not configured yet — storage credentials are missing"}
	}
	objectKey = strings.TrimSpace(objectKey)
	if objectKey == "" || !OwnsKey(creatorID, objectKey) {
		return &ValidationError{Code: "INVALID_OBJECT_KEY",
			Message: "object_key is not an upload belonging to you"}
	}
	rec, err := s.findRecord(ctx, creatorID, objectKey)
	if err != nil {
		return err
	}
	if rec != nil && rec.Status == StatusRegistered {
		return &ValidationError{Code: "ALREADY_REGISTERED",
			Message: "this file belongs to catalog content — delete the content instead"}
	}
	if err := s.Storage.Delete(ctx, objectKey); err != nil {
		return err
	}
	if rec != nil && s.Store != nil {
		_ = s.Store.MarkDeleted(ctx, objectKey)
	}
	return nil
}

// DeleteObject removes a storage object by key without the
// registered-file guard. Content/album deletion uses it after the DB
// row is gone. Keys that are not uploads (external URLs) are ignored.
func (s *Service) DeleteObject(ctx context.Context, objectKey string) error {
	if !s.Configured() || !strings.HasPrefix(objectKey, "uploads/") {
		return nil
	}
	if err := s.Storage.Delete(ctx, objectKey); err != nil {
		return err
	}
	if s.Store != nil {
		_ = s.Store.MarkDeleted(ctx, objectKey)
	}
	return nil
}
