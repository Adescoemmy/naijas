package creator

import (
	"context"
	"errors"
	"time"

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

// ApplicationInput is one creator application. City, social link and
// payout destination are their own fields (migration 010) — they used
// to be appended into bio or dropped entirely.
type ApplicationInput struct {
	StageName           string
	Category            string
	Bio                 *string
	BaseCity            string
	SocialURL           string
	PayoutBankCode      string
	PayoutBankName      string
	PayoutAccountNumber string
	PayoutAccountName   string
	PayoutGateway       string
}

// Apply creates a creator_profiles row at kyc_status = 'pending'. This is
// the endpoint that was missing before — without it, nobody could ever
// reach kyc_status = 'approved' and the RequireCreator gate had no door.
// Re-applying while pending/rejected updates the application in place;
// an approved profile is never reset by a stray re-submit.
func (r *Repository) Apply(ctx context.Context, userID uuid.UUID, in ApplicationInput) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO creator_profiles
			(user_id, stage_name, category, bio, base_city, social_url,
			 payout_bank_code, payout_bank_name, payout_account_number,
			 payout_account_name, payout_gateway, kyc_status)
		VALUES ($1, $2, $3, $4, NULLIF($5,''), NULLIF($6,''),
			NULLIF($7,''), NULLIF($8,''), NULLIF($9,''), NULLIF($10,''),
			NULLIF($11,''), 'pending')
		ON CONFLICT (user_id) DO UPDATE SET
			stage_name = EXCLUDED.stage_name,
			category = EXCLUDED.category,
			bio = EXCLUDED.bio,
			base_city = COALESCE(EXCLUDED.base_city, creator_profiles.base_city),
			social_url = COALESCE(EXCLUDED.social_url, creator_profiles.social_url),
			payout_bank_code = COALESCE(EXCLUDED.payout_bank_code, creator_profiles.payout_bank_code),
			payout_bank_name = COALESCE(EXCLUDED.payout_bank_name, creator_profiles.payout_bank_name),
			payout_account_number = COALESCE(EXCLUDED.payout_account_number, creator_profiles.payout_account_number),
			payout_account_name = COALESCE(EXCLUDED.payout_account_name, creator_profiles.payout_account_name),
			payout_gateway = COALESCE(EXCLUDED.payout_gateway, creator_profiles.payout_gateway),
			kyc_status = CASE WHEN creator_profiles.kyc_status = 'approved'
				THEN 'approved' ELSE 'pending' END,
			kyc_rejection_reason = CASE WHEN creator_profiles.kyc_status = 'approved'
				THEN creator_profiles.kyc_rejection_reason ELSE NULL END,
			updated_at = now()`,
		userID, in.StageName, in.Category, in.Bio, in.BaseCity, in.SocialURL,
		in.PayoutBankCode, in.PayoutBankName, in.PayoutAccountNumber,
		in.PayoutAccountName, in.PayoutGateway)
	if err == nil {
		return nil
	}
	// Pre-migration-010 schema: keep the original application working.
	_, err = r.pool.Exec(ctx, `
		INSERT INTO creator_profiles (user_id, stage_name, category, bio, kyc_status)
		VALUES ($1, $2, $3, $4, 'pending')
		ON CONFLICT (user_id) DO NOTHING`, userID, in.StageName, in.Category, in.Bio)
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
	return r.BlockUserWithReason(ctx, creatorID, blockedID, "")
}

// BlockUserWithReason is BlockUser plus the studio's reason note
// (reason column arrives with migration 008; before that the block
// still persists without it).
func (r *Repository) BlockUserWithReason(ctx context.Context, creatorID, blockedID uuid.UUID, reason string) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO creator_blocked_users (creator_id, blocked_id, reason)
		VALUES ($1, $2, NULLIF($3, ''))
		ON CONFLICT (creator_id, blocked_id)
		DO UPDATE SET reason = COALESCE(EXCLUDED.reason, creator_blocked_users.reason)`,
		creatorID, blockedID, reason)
	if err != nil {
		_, err = r.pool.Exec(ctx, `
			INSERT INTO creator_blocked_users (creator_id, blocked_id)
			VALUES ($1, $2) ON CONFLICT DO NOTHING`, creatorID, blockedID)
	}
	return err
}

// ResolveUserRef turns a user id or handle into a user id + handle.
func (r *Repository) ResolveUserRef(ctx context.Context, ref string) (uuid.UUID, string, error) {
	var id uuid.UUID
	var handle string
	err := r.pool.QueryRow(ctx, `
		SELECT id, COALESCE(handle, '') FROM users
		WHERE id::text = $1 OR lower(handle::text) = lower($1) LIMIT 1`, ref).
		Scan(&id, &handle)
	if err != nil {
		return uuid.Nil, "", err
	}
	return id, handle, nil
}

// AddModerationKeyword adds one keyword; RemoveModerationKeyword
// deletes one (case-insensitive). Both return the full list so the
// studio can re-render from the response.
func (r *Repository) AddModerationKeyword(ctx context.Context, creatorID uuid.UUID, keyword string) ([]string, error) {
	if _, err := r.pool.Exec(ctx, `
		INSERT INTO moderation_keywords (creator_id, keyword) VALUES ($1, $2)
		ON CONFLICT DO NOTHING`, creatorID, keyword); err != nil {
		return nil, err
	}
	return r.ListModerationKeywords(ctx, creatorID)
}

func (r *Repository) RemoveModerationKeyword(ctx context.Context, creatorID uuid.UUID, keyword string) ([]string, error) {
	if _, err := r.pool.Exec(ctx, `
		DELETE FROM moderation_keywords
		WHERE creator_id = $1 AND lower(keyword) = lower($2)`, creatorID, keyword); err != nil {
		return nil, err
	}
	return r.ListModerationKeywords(ctx, creatorID)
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
	for _, kw := range NormalizeKeywords(keywords) {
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
	// Studio Overview design KPIs: current live viewers, waiting-list
	// demand across scheduled events, gift money ready for settlement.
	LiveViewerCount     int   `json:"live_viewer_count"`
	LiveBroadcastCount  int   `json:"live_broadcast_count"`
	ScheduledEventCount int   `json:"scheduled_event_count"`
	WaitingListCount    int   `json:"waiting_list_count"`
	GiftRevenueMinor    int64 `json:"gift_revenue_minor"`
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
	// Design KPI aggregates; each degrades to 0 on an older schema
	// rather than blanking the whole overview.
	_ = r.pool.QueryRow(ctx, `SELECT COALESCE(SUM(viewer_count),0), COUNT(*) FROM live_rooms WHERE creator_id = $1 AND status = 'live'`, creatorID).
		Scan(&s.LiveViewerCount, &s.LiveBroadcastCount)
	_ = r.pool.QueryRow(ctx, `SELECT COUNT(*), COALESCE(SUM(waitlist_count),0) FROM events WHERE creator_id = $1 AND status IN ('scheduled','starting_soon')`, creatorID).
		Scan(&s.ScheduledEventCount, &s.WaitingListCount)
	_ = r.pool.QueryRow(ctx, `SELECT COALESCE(SUM(creator_share_minor),0) FROM gift_transactions WHERE creator_id = $1`, creatorID).
		Scan(&s.GiftRevenueMinor)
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

// ApplicationStatus is the applicant's own view of their Creator Studio
// application, shown when they click Creator Studio before approval.
// Payout fields are deliberately never included.
type ApplicationStatus struct {
	Status          string     `json:"status"`
	StageName       string     `json:"stage_name,omitempty"`
	Category        string     `json:"category,omitempty"`
	Bio             string     `json:"bio,omitempty"`
	BaseCity        string     `json:"base_city,omitempty"`
	SocialURL       string     `json:"social_url,omitempty"`
	RejectionReason string     `json:"rejection_reason,omitempty"`
	SubmittedAt     *time.Time `json:"submitted_at,omitempty"`
	UpdatedAt       *time.Time `json:"updated_at,omitempty"`
	CanResubmit     bool       `json:"can_resubmit"`
	CanAccessStudio bool       `json:"can_access_studio"`
	NextSteps       []string   `json:"next_steps"`
}

// ApplicationStatusFor builds the feedback payload for one status value.
// Unknown/empty means the user has never applied.
func ApplicationStatusFor(status string) ApplicationStatus {
	out := ApplicationStatus{Status: status}
	switch status {
	case KYCPending, KYCUnderReview:
		out.NextSteps = []string{
			"Our team is reviewing your application (usually 24-48 hours).",
			"You will be notified here when a decision is made - no need to apply again.",
			"You can update your details below while you wait; updating keeps your place in the queue.",
		}
	case KYCApproved:
		out.CanAccessStudio = true
		out.NextSteps = []string{
			"Open Creator Studio to set up your profile and brand.",
			"Create your first event or go live when you are ready.",
		}
	case KYCRejected:
		out.CanResubmit = true
		out.NextSteps = []string{
			"Read the reason below and update your application.",
			"Resubmit when ready - it goes back into review as a new application.",
		}
	default:
		out.Status = "none"
		out.CanResubmit = true
		out.NextSteps = []string{
			"Tell us about your content and submit your application.",
			"Review usually takes 24-48 hours after you submit.",
		}
	}
	return out
}

// GetApplicationStatus returns the caller's application, or a "none"
// status (not an error) when they have never applied.
func (r *Repository) GetApplicationStatus(ctx context.Context, userID uuid.UUID) (ApplicationStatus, error) {
	var status, stageName, category string
	var bio, baseCity, socialURL, rejectionReason *string
	var createdAt, updatedAt time.Time
	err := r.pool.QueryRow(ctx, `
		SELECT kyc_status, stage_name, category, bio, base_city, social_url,
		       kyc_rejection_reason, created_at, updated_at
		FROM creator_profiles WHERE user_id = $1`, userID).
		Scan(&status, &stageName, &category, &bio, &baseCity, &socialURL,
			&rejectionReason, &createdAt, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ApplicationStatusFor("none"), nil
	}
	if err != nil {
		// Pre-migration-010 schema has no base_city/social_url columns.
		err = r.pool.QueryRow(ctx, `
			SELECT kyc_status, stage_name, category, bio,
			       kyc_rejection_reason, created_at, updated_at
			FROM creator_profiles WHERE user_id = $1`, userID).
			Scan(&status, &stageName, &category, &bio, &rejectionReason, &createdAt, &updatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ApplicationStatusFor("none"), nil
		}
		if err != nil {
			return ApplicationStatus{}, err
		}
	}
	out := ApplicationStatusFor(status)
	out.StageName, out.Category = stageName, category
	if bio != nil {
		out.Bio = *bio
	}
	if baseCity != nil {
		out.BaseCity = *baseCity
	}
	if socialURL != nil {
		out.SocialURL = *socialURL
	}
	if status == KYCRejected && rejectionReason != nil {
		out.RejectionReason = *rejectionReason
	}
	out.SubmittedAt, out.UpdatedAt = &createdAt, &updatedAt
	return out, nil
}
