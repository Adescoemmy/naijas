// Package audit writes best-effort rows to audit_logs: admin
// mutations, logins (success and failure), password resets, refresh
// token reuse. An audit failure must never fail the request it
// describes — callers log the error and carry on.
//
// audit_logs.actor_id is NOT NULL REFERENCES users(id), so events with
// no known account (a login attempt for an email that does not exist)
// cannot be recorded here; those are covered by the auth rate limiter
// instead. Metadata must never contain passwords, tokens or OTP codes.
package audit

import (
	"context"
	"encoding/json"
	"net"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"naija-stream-auth/internal/middleware"
)

type Repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

// Log records one event. A nil repository (partial wiring in tests)
// is a no-op rather than a panic.
func (r *Repository) Log(ctx context.Context, actorID uuid.UUID, action, targetType string, targetID *uuid.UUID, metadata map[string]interface{}) error {
	return r.log(ctx, actorID, action, targetType, targetID, "", metadata)
}

// LogRequest is Log plus the client IP recorded by
// middleware.ClientIPMiddleware, stored in audit_logs.ip_address.
func (r *Repository) LogRequest(ctx context.Context, actorID uuid.UUID, action, targetType string, targetID *uuid.UUID, metadata map[string]interface{}) error {
	return r.log(ctx, actorID, action, targetType, targetID, middleware.ClientIPFromContext(ctx), metadata)
}

func (r *Repository) log(ctx context.Context, actorID uuid.UUID, action, targetType string, targetID *uuid.UUID, ip string, metadata map[string]interface{}) error {
	if r == nil || r.pool == nil {
		return nil
	}
	metaJSON, err := json.Marshal(metadata)
	if err != nil || metadata == nil {
		metaJSON = []byte("{}")
	}
	// ip_address is INET: pass nil unless the value really parses, so
	// a malformed proxy header can never break the insert.
	var ipArg interface{}
	if parsed := net.ParseIP(ip); parsed != nil {
		ipArg = parsed.String()
	}
	_, err = r.pool.Exec(ctx,
		`INSERT INTO audit_logs (actor_id, action, target_type, target_id, metadata, ip_address)
		 VALUES ($1, $2, $3, $4, $5, $6)`,
		actorID, action, targetType, targetID, metaJSON, ipArg)
	return err
}
