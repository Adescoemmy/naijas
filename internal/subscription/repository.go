package subscription

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNotFound = errors.New("subscription: not found")

// Status values match the CHECK constraint on subscriptions.status.
const (
	StatusActive   = "active"
	StatusPastDue  = "past_due"
	StatusCanceled = "canceled"
	StatusExpired  = "expired"
)

// Plan mirrors a row in subscription_plans.
type Plan struct {
	Code          string   `json:"code"`
	Name          string   `json:"name"`
	BillingPeriod string   `json:"billing_period"` // monthly or annual
	PriceNGN      int      `json:"price_ngn"`
	PriceUSD      int      `json:"price_usd"`
	PriceGBP      int      `json:"price_gbp"`
	MaxStreams    int      `json:"max_streams"`
	Features      []string `json:"features"`
}

func (p *Plan) PriceFor(currency string) int {
	switch currency {
	case "NGN":
		return p.PriceNGN
	case "USD":
		return p.PriceUSD
	case "GBP":
		return p.PriceGBP
	default:
		return 0 // unsupported currency: checkout rejects, never NGN fallback
	}
}

// Subscription mirrors a row in subscriptions.
type Subscription struct {
	ID                 uuid.UUID `json:"id"`
	UserID             uuid.UUID `json:"user_id"`
	PlanCode           string    `json:"plan_code"`
	Status             string    `json:"status"`
	Gateway            string    `json:"gateway"`
	CurrentPeriodStart time.Time `json:"current_period_start"`
	CurrentPeriodEnd   time.Time `json:"current_period_end"`
	CancelAtPeriodEnd  bool      `json:"cancel_at_period_end"`
	CreatedAt          time.Time `json:"created_at,omitempty"`
	UpdatedAt          time.Time `json:"updated_at,omitempty"`
	// Admin list extras (joined); empty on the per-user queries.
	UserEmail  string `json:"user_email,omitempty"`
	UserHandle string `json:"user_handle,omitempty"`
	PlanName   string `json:"plan_name,omitempty"`
}

type Repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

func (r *Repository) ListActivePlans(ctx context.Context) ([]Plan, error) {
	query := `
		SELECT code, name, billing_period, price_ngn, price_usd, price_gbp, max_streams, features_json
		FROM subscription_plans WHERE is_active = true ORDER BY price_ngn ASC`
	rows, err := r.pool.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	plans := []Plan{}
	for rows.Next() {
		var p Plan
		var featuresRaw []byte
		if err := rows.Scan(&p.Code, &p.Name, &p.BillingPeriod, &p.PriceNGN, &p.PriceUSD, &p.PriceGBP, &p.MaxStreams, &featuresRaw); err != nil {
			return nil, err
		}
		p.Features = []string{}
		if len(featuresRaw) > 0 {
			_ = json.Unmarshal(featuresRaw, &p.Features)
		}
		plans = append(plans, p)
	}
	return plans, rows.Err()
}

func (r *Repository) FindActivePlanByCode(ctx context.Context, code string) (*Plan, error) {
	query := `
		SELECT code, name, billing_period, price_ngn, price_usd, price_gbp, max_streams, features_json
		FROM subscription_plans WHERE code = $1 AND is_active = true`
	var p Plan
	var featuresRaw []byte
	err := r.pool.QueryRow(ctx, query, code).Scan(&p.Code, &p.Name, &p.BillingPeriod, &p.PriceNGN, &p.PriceUSD, &p.PriceGBP, &p.MaxStreams, &featuresRaw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if len(featuresRaw) > 0 {
		_ = json.Unmarshal(featuresRaw, &p.Features)
	}
	return &p, nil
}

// FindActiveForUser returns a user's currently-active subscription, if any —
// used by the playback entitlement check.
func (r *Repository) FindActiveForUser(ctx context.Context, userID uuid.UUID) (*Subscription, error) {
	query := `
		SELECT id, user_id, plan_code, status, gateway, current_period_start, current_period_end, cancel_at_period_end
		FROM subscriptions
		WHERE user_id = $1 AND status = 'active' AND current_period_end > now()
		ORDER BY current_period_end DESC LIMIT 1`
	var s Subscription
	err := r.pool.QueryRow(ctx, query, userID).Scan(
		&s.ID, &s.UserID, &s.PlanCode, &s.Status, &s.Gateway, &s.CurrentPeriodStart, &s.CurrentPeriodEnd, &s.CancelAtPeriodEnd,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &s, err
}

// Create inserts a new active subscription — called after a successful
// subscription checkout (see payment package's fulfilment switch).
func (r *Repository) Create(ctx context.Context, userID uuid.UUID, planCode, gateway string, periodEnd time.Time) error {
	query := `
		INSERT INTO subscriptions (user_id, plan_code, status, gateway, current_period_start, current_period_end)
		VALUES ($1, $2, 'active', $3, now(), $4)`
	_, err := r.pool.Exec(ctx, query, userID, planCode, gateway, periodEnd)
	return err
}

// Cancel sets cancel_at_period_end — the subscription stays active (and
// entitled) until current_period_end, it just won't renew.
func (r *Repository) Cancel(ctx context.Context, userID uuid.UUID) error {
	query := `UPDATE subscriptions SET cancel_at_period_end = true, updated_at = now() WHERE user_id = $1 AND status = 'active'`
	_, err := r.pool.Exec(ctx, query, userID)
	return err
}

const subscriptionColumns = `
	id, user_id, plan_code, status, gateway, current_period_start,
	current_period_end, cancel_at_period_end, created_at, updated_at`

func scanSubscription(row pgx.Row) (*Subscription, error) {
	var s Subscription
	err := row.Scan(&s.ID, &s.UserID, &s.PlanCode, &s.Status, &s.Gateway,
		&s.CurrentPeriodStart, &s.CurrentPeriodEnd, &s.CancelAtPeriodEnd,
		&s.CreatedAt, &s.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &s, err
}

// CurrentForUser is the caller's current subscription for GET
// /me/subscription: active/past_due inside its period, else the most
// recent one (so a just-canceled/expired state still renders). ErrNotFound
// only when the user has never subscribed.
func (r *Repository) CurrentForUser(ctx context.Context, userID uuid.UUID) (*Subscription, error) {
	return scanSubscription(r.pool.QueryRow(ctx, `
		SELECT `+subscriptionColumns+`
		FROM subscriptions
		WHERE user_id = $1
		ORDER BY (status IN ('active', 'past_due') AND current_period_end > now()) DESC,
			current_period_end DESC
		LIMIT 1`, userID))
}

// BillingEntry is one subscription charge from the transactions ledger.
type BillingEntry struct {
	ID            uuid.UUID `json:"id"`
	TxRef         string    `json:"tx_ref"`
	PlanCode      string    `json:"plan_code"`
	Gateway       string    `json:"gateway"`
	PaymentMethod string    `json:"payment_method"`
	Currency      string    `json:"currency"`
	AmountMinor   int       `json:"amount_minor"`
	FeeMinor      int       `json:"fee_minor"`
	Status        string    `json:"status"`
	CreatedAt     time.Time `json:"created_at"`
}

// BillingHistory backs GET /me/subscription/billing: the user's
// subscription-purpose transactions, newest first.
func (r *Repository) BillingHistory(ctx context.Context, userID uuid.UUID, limit int) ([]BillingEntry, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT id, tx_ref, target_id, gateway, payment_method, currency,
			amount_minor, fee_minor, status, created_at
		FROM transactions
		WHERE user_id = $1 AND purpose = 'subscription'
		ORDER BY created_at DESC LIMIT $2`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := []BillingEntry{}
	for rows.Next() {
		var e BillingEntry
		if err := rows.Scan(&e.ID, &e.TxRef, &e.PlanCode, &e.Gateway, &e.PaymentMethod,
			&e.Currency, &e.AmountMinor, &e.FeeMinor, &e.Status, &e.CreatedAt); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	return entries, rows.Err()
}

// ListAllAdmin backs GET /admin/subscriptions (bare array, user/plan joined).
func (r *Repository) ListAllAdmin(ctx context.Context, limit int) ([]Subscription, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT s.id, s.user_id, s.plan_code, s.status, s.gateway,
			s.current_period_start, s.current_period_end, s.cancel_at_period_end,
			s.created_at, s.updated_at,
			COALESCE(u.email, ''), COALESCE(u.handle, ''), COALESCE(p.name, '')
		FROM subscriptions s
		JOIN users u ON u.id = s.user_id
		LEFT JOIN subscription_plans p ON p.code = s.plan_code
		ORDER BY s.created_at DESC LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	subs := []Subscription{}
	for rows.Next() {
		var s Subscription
		if err := rows.Scan(&s.ID, &s.UserID, &s.PlanCode, &s.Status, &s.Gateway,
			&s.CurrentPeriodStart, &s.CurrentPeriodEnd, &s.CancelAtPeriodEnd,
			&s.CreatedAt, &s.UpdatedAt, &s.UserEmail, &s.UserHandle, &s.PlanName); err != nil {
			return nil, err
		}
		subs = append(subs, s)
	}
	return subs, rows.Err()
}
