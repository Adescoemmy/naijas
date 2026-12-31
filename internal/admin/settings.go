package admin

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"naija-stream-auth/internal/audit"
)

type SettingsRepository struct {
	pool *pgxpool.Pool
}

func NewSettingsRepository(pool *pgxpool.Pool) *SettingsRepository {
	return &SettingsRepository{pool: pool}
}

// GetAll returns every platform setting as a map of key -> raw JSON value.
func (r *SettingsRepository) GetAll(ctx context.Context) (map[string]json.RawMessage, error) {
	rows, err := r.pool.Query(ctx, `SELECT key, value_json FROM platform_settings ORDER BY key ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]json.RawMessage)
	for rows.Next() {
		var key string
		var value []byte
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		out[key] = value
	}
	return out, rows.Err()
}

// Set upserts one platform setting.
func (r *SettingsRepository) Set(ctx context.Context, key string, value json.RawMessage, updatedBy uuid.UUID) error {
	query := `
		INSERT INTO platform_settings (key, value_json, updated_by)
		VALUES ($1, $2, $3)
		ON CONFLICT (key) DO UPDATE SET value_json = EXCLUDED.value_json, updated_by = EXCLUDED.updated_by, updated_at = now()`
	_, err := r.pool.Exec(ctx, query, key, value, updatedBy)
	return err
}

// SetMany upserts several settings in ONE transaction: Platform
// Settings save is all-or-nothing, never a half-applied mix.
func (r *SettingsRepository) SetMany(ctx context.Context, values map[string]json.RawMessage, updatedBy uuid.UUID) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	for key, value := range values {
		if _, err := tx.Exec(ctx, `
			INSERT INTO platform_settings (key, value_json, updated_by)
			VALUES ($1, $2, $3)
			ON CONFLICT (key) DO UPDATE SET value_json = EXCLUDED.value_json, updated_by = EXCLUDED.updated_by, updated_at = now()`,
			key, value, updatedBy); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// AuditRepository is the shared audit_logs writer (internal/audit),
// aliased here so existing wiring keeps working. Every admin write in
// this package calls LogRequest — it's the audit trail the spec
// requires for the admin gate, now with the caller's IP recorded.
type AuditRepository = audit.Repository

func NewAuditRepository(pool *pgxpool.Pool) *AuditRepository {
	return audit.NewRepository(pool)
}
