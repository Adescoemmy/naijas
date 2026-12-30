package creator

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"naija-stream-auth/internal/storage"
)

var ErrNotFound = errors.New("creator: profile not found")

// KYC status values match the CHECK constraint on creator_profiles.kyc_status.
const (
	KYCPending     = "pending"
	KYCUnderReview = "under_review"
	KYCApproved    = "approved"
	KYCRejected    = "rejected"
)

// Profile mirrors the subset of creator_profiles the gate needs.
// Extend this (stage_name, bio, payout fields, etc.) when the Creator
// Studio module itself gets built — this is deliberately minimal for now.
type Profile struct {
	UserID    uuid.UUID
	KYCStatus string
}

type Repository struct {
	pool *pgxpool.Pool
	// Storage resolves avatar/banner/poster object keys into display
	// URLs. Nil-safe filtering still applies. Wired in main.go.
	Storage *storage.Client
}

func (r *Repository) imageURL(stored *string) *string {
	if r == nil {
		var client *storage.Client
		return client.ResolveImageURL(stored)
	}
	return r.Storage.ResolveImageURL(stored)
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

// FindByUserID fetches the KYC status for a user's creator profile.
// Returns ErrNotFound if the user has never applied as a creator at all.
func (r *Repository) FindByUserID(ctx context.Context, userID uuid.UUID) (*Profile, error) {
	var p Profile
	p.UserID = userID
	err := r.pool.QueryRow(ctx, `SELECT kyc_status FROM creator_profiles WHERE user_id = $1`, userID).Scan(&p.KYCStatus)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &p, err
}

// Apply creates a creator_profiles row at kyc_status = 'pending'. This is
// the endpoint that was missing before — without it, nobody could ever
// reach kyc_status = 'approved' and the RequireCreator gate had no door.
func (r *Repository) Apply(ctx context.Context, userID uuid.UUID, stageName, category string, bio *string) error {
	query := `
		INSERT INTO creator_profiles (user_id, stage_name, category, bio, kyc_status)
		VALUES ($1, $2, $3, $4, 'pending')
		ON CONFLICT (user_id) DO NOTHING`
	_, err := r.pool.Exec(ctx, query, userID, stageName, category, bio)
	return err
}

// SetKYCStatus is how the admin console approves/rejects a creator application.
func (r *Repository) SetKYCStatus(ctx context.Context, userID uuid.UUID, status string, rejectionReason *string) error {
	query := `UPDATE creator_profiles SET kyc_status = $2, kyc_rejection_reason = $3, updated_at = now() WHERE user_id = $1`
	_, err := r.pool.Exec(ctx, query, userID, status, rejectionReason)
	return err
}

// ListPendingReview returns creator applications awaiting admin decision.
func (r *Repository) ListPendingReview(ctx context.Context, limit int) ([]Profile, error) {
	query := `
		SELECT user_id, kyc_status FROM creator_profiles
		WHERE kyc_status IN ('pending', 'under_review')
		ORDER BY created_at ASC LIMIT $1`
	rows, err := r.pool.Query(ctx, query, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	profiles := []Profile{}
	for rows.Next() {
		var p Profile
		if err := rows.Scan(&p.UserID, &p.KYCStatus); err != nil {
			return nil, err
		}
		profiles = append(profiles, p)
	}
	return profiles, rows.Err()
}

// BlockUser adds a viewer to a creator's block list (creator_blocked_users).
func (r *Repository) BlockUser(ctx context.Context, creatorID, blockedID uuid.UUID) error {
	query := `INSERT INTO creator_blocked_users (creator_id, blocked_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`
	_, err := r.pool.Exec(ctx, query, creatorID, blockedID)
	return err
}

// UnblockUser removes a viewer from a creator's block list.
func (r *Repository) UnblockUser(ctx context.Context, creatorID, blockedID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM creator_blocked_users WHERE creator_id = $1 AND blocked_id = $2`, creatorID, blockedID)
	return err
}

// ReplaceModerationKeywords replaces a creator's entire blocked-keyword list
// in one call, matching the spec's PUT (full replace) semantics.
func (r *Repository) ReplaceModerationKeywords(ctx context.Context, creatorID uuid.UUID, keywords []string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `DELETE FROM moderation_keywords WHERE creator_id = $1`, creatorID); err != nil {
		return err
	}
	for _, kw := range keywords {
		if kw == "" {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO moderation_keywords (creator_id, keyword) VALUES ($1, $2) ON CONFLICT DO NOTHING`, creatorID, kw); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// RequestPayout inserts a pending creator_payouts row — the bookkeeping
// record. The handler then attempts a gateway transfer when possible
// (see payout.go) and moves the row to 'processing'; otherwise it stays
// 'pending' for manual review.
func (r *Repository) RequestPayout(ctx context.Context, creatorID uuid.UUID, currency string, amountMinor int) (uuid.UUID, error) {
	var id uuid.UUID
	query := `
		INSERT INTO creator_payouts (creator_id, currency, amount_minor, status)
		VALUES ($1, $2, $3, 'pending')
		RETURNING id`
	err := r.pool.QueryRow(ctx, query, creatorID, currency, amountMinor).Scan(&id)
	return id, err
}

// DashboardStats is a minimal creator-facing summary — follower count plus
// a couple of easy aggregates. The time-series lives in analytics.go.
type DashboardStats struct {
	FollowerCount    int `json:"follower_count"`
	TotalEventsCount int `json:"total_events_count"`
	StageRaisedTotal int `json:"stage_raised_total_coins"`
}

func (r *Repository) DashboardStats(ctx context.Context, creatorID uuid.UUID) (*DashboardStats, error) {
	var s DashboardStats
	err := r.pool.QueryRow(ctx, `SELECT COALESCE(follower_count, 0) FROM creator_profiles WHERE user_id = $1`, creatorID).Scan(&s.FollowerCount)
	if err != nil {
		return nil, err
	}
	if err := r.pool.QueryRow(ctx, `SELECT COUNT(*) FROM events WHERE creator_id = $1`, creatorID).Scan(&s.TotalEventsCount); err != nil {
		return nil, err
	}
	if err := r.pool.QueryRow(ctx, `SELECT COALESCE(SUM(stage_raised_coins), 0) FROM live_rooms WHERE creator_id = $1`, creatorID).Scan(&s.StageRaisedTotal); err != nil {
		return nil, err
	}
	return &s, nil
}

// KYCStatus satisfies middleware.CreatorChecker without an import cycle.
func (r *Repository) KYCStatus(ctx context.Context, userID uuid.UUID) (string, error) {
	profile, err := r.FindByUserID(ctx, userID)
	if err != nil {
		return "", err
	}
	return profile.KYCStatus, nil
}

// SetStreamKeyHash stores the hash of a creator's rotated stream key.
// Only the hash is ever persisted — the raw key is shown once at rotation
// and can't be recovered from the database afterwards.
func (r *Repository) SetStreamKeyHash(ctx context.Context, userID uuid.UUID, hash string) error {
	tag, err := r.pool.Exec(ctx,
		`UPDATE creator_profiles SET stream_key_hash = $2, updated_at = now() WHERE user_id = $1`,
		userID, hash)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
