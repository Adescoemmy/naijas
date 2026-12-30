package upload

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Upload statuses (uploads.status, migration 004).
const (
	StatusPresigned  = "presigned"
	StatusConfirmed  = "confirmed"
	StatusRegistered = "registered"
	StatusDeleted    = "deleted"
	StatusFailed     = "failed"
)

var ErrNotFound = errors.New("upload: not found")

// Record is one row of the uploads table: the paper trail for a
// presigned PUT, from presign through confirm to catalog registration.
type Record struct {
	ID                uuid.UUID
	CreatorID         uuid.UUID
	ObjectKey         string
	Kind              string
	Filename          string
	ContentType       string
	DeclaredSizeBytes int64
	ActualSizeBytes   *int64
	Status            string
	AssetID           *uuid.UUID
	ExpiresAt         time.Time
	CreatedAt         time.Time
	ConfirmedAt       *time.Time
}

type Repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

// IsMissingTable reports whether err is Postgres "relation does not
// exist" — i.e. migration 004 has not run yet. Presign/confirm fall
// back to stateless HEAD verification in that case instead of taking
// uploads down entirely; registration still works off the object key.
func IsMissingTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01"
}

// IsCheckViolation reports Postgres 23514 — here, the pre-007
// uploads.kind CHECK rejecting a new image kind. Presign treats it
// like a missing table (stateless HEAD checks) until 007 runs.
func IsCheckViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23514"
}

func (r *Repository) Create(ctx context.Context, rec Record) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO uploads
			(creator_id, object_key, kind, filename, content_type,
			 declared_size_bytes, status, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		rec.CreatorID, rec.ObjectKey, rec.Kind, rec.Filename, rec.ContentType,
		rec.DeclaredSizeBytes, StatusPresigned, rec.ExpiresAt)
	return err
}

// FindByKey returns the upload row for an object key owned by creatorID.
// Someone else's key is ErrNotFound — no existence leak.
func (r *Repository) FindByKey(ctx context.Context, creatorID uuid.UUID, objectKey string) (*Record, error) {
	var rec Record
	err := r.pool.QueryRow(ctx, `
		SELECT id, creator_id, object_key, kind, filename, content_type,
		       declared_size_bytes, actual_size_bytes, status, asset_id,
		       expires_at, created_at, confirmed_at
		FROM uploads WHERE object_key = $1 AND creator_id = $2`,
		objectKey, creatorID).Scan(
		&rec.ID, &rec.CreatorID, &rec.ObjectKey, &rec.Kind, &rec.Filename,
		&rec.ContentType, &rec.DeclaredSizeBytes, &rec.ActualSizeBytes,
		&rec.Status, &rec.AssetID, &rec.ExpiresAt, &rec.CreatedAt, &rec.ConfirmedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

func (r *Repository) MarkConfirmed(ctx context.Context, objectKey string, actualSize int64) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE uploads
		SET status = $2, actual_size_bytes = $3, confirmed_at = now()
		WHERE object_key = $1 AND status IN ('presigned', 'confirmed')`,
		objectKey, StatusConfirmed, actualSize)
	return err
}

func (r *Repository) MarkFailed(ctx context.Context, objectKey string) error {
	_, err := r.pool.Exec(ctx,
		`UPDATE uploads SET status = $2 WHERE object_key = $1 AND status = 'presigned'`,
		objectKey, StatusFailed)
	return err
}

// MarkRegistered links a confirmed upload to the catalog asset created
// from it, so content deletion knows which object to remove and the
// file-delete endpoint can refuse to pull a live asset's bytes.
func (r *Repository) MarkRegistered(ctx context.Context, objectKey string, assetID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE uploads SET status = $2, asset_id = $3
		WHERE object_key = $1 AND status IN ('presigned', 'confirmed')`,
		objectKey, StatusRegistered, assetID)
	return err
}

func (r *Repository) MarkDeleted(ctx context.Context, objectKey string) error {
	_, err := r.pool.Exec(ctx,
		`UPDATE uploads SET status = $2 WHERE object_key = $1`,
		objectKey, StatusDeleted)
	return err
}

// MarkRegisteredAlbum is MarkRegistered for an album cover upload.
func (r *Repository) MarkRegisteredAlbum(ctx context.Context, objectKey string, albumID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE uploads SET status = $2, album_id = $3
		WHERE object_key = $1 AND status IN ('presigned', 'confirmed')`,
		objectKey, StatusRegistered, albumID)
	return err
}
