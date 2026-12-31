package creator

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// AnalyticsDay is one day of the creator time-series. Revenue figures are
// estimates in minor units: gift revenue is the creator share recorded at
// gift time, pass revenue is the succeeded transaction amount behind each
// pass. Media plays come from watch_history (there is no per-play event
// table; media_assets.play_count is a lifetime counter with no dates).
type AnalyticsDay struct {
	Date                     string `json:"date"` // YYYY-MM-DD
	GiftCoins                int64  `json:"gift_coins"`
	GiftRevenueMinorEstimate int64  `json:"gift_revenue_minor_estimate"`
	NewFollowers             int64  `json:"new_followers"`
	EventPassesSold          int64  `json:"event_passes_sold"`
	EventPassRevenueMinor    int64  `json:"event_pass_revenue_minor"`
	MediaPlays               int64  `json:"media_plays"`
}

type AnalyticsTotals struct {
	GiftCoins                int64 `json:"gift_coins"`
	GiftRevenueMinorEstimate int64 `json:"gift_revenue_minor_estimate"`
	NewFollowers             int64 `json:"new_followers"`
	EventPassesSold          int64 `json:"event_passes_sold"`
	EventPassRevenueMinor    int64 `json:"event_pass_revenue_minor"`
	MediaPlays               int64 `json:"media_plays"`
}

// AnalyticsTopRelease is one Top Content row: plays in range plus
// average watch progress when watch_history has any.
type AnalyticsTopRelease struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Type        string `json:"type"`
	Plays       int64  `json:"plays"`
	AvgWatchSec *int64 `json:"avg_watch_sec,omitempty"`
	CoverURL    string `json:"cover_url,omitempty"`
}

// AnalyticsRegion is one Top Regions row, from watchers' self-reported
// users.location. Empty when nobody who watched reported a location —
// the studio shows an honest empty state, never invented percentages.
type AnalyticsRegion struct {
	Region  string `json:"region"`
	Viewers int64  `json:"viewers"`
	Percent int    `json:"percent"`
}

type Analytics struct {
	Range  string          `json:"range"`
	Days   int             `json:"days"`
	Totals AnalyticsTotals `json:"totals"`
	Series []AnalyticsDay  `json:"series"`
	// Design KPI semantics (Creator Analytics): Total Views is counted
	// watch_history plays in range, Peak Concurrent is the highest
	// peak_viewer_count of rooms started in range, Avg Watch is mean
	// watch progress (nil when no watch data), New Followers is in
	// Totals. Previous* are the same-length prior period for deltas.
	TotalViews           int64                 `json:"total_views"`
	PreviousTotalViews   int64                 `json:"previous_total_views"`
	PeakConcurrent       int64                 `json:"peak_concurrent_viewers"`
	AvgWatchSec          *int64                `json:"avg_watch_sec,omitempty"`
	PreviousNewFollowers int64                 `json:"previous_new_followers"`
	TopReleases          []AnalyticsTopRelease `json:"top_releases"`
	TopRegions           []AnalyticsRegion     `json:"top_regions"`
	// Mobile Creator Analytics: lifetime follower total for the
	// "48.6K total" delta, and Available Payout = lifetime creator
	// gift share + succeeded pass revenue - payouts already pending/
	// processing/paid (NGN minor). PayoutDestination is masked
	// ("GTBank •••• 4819") — never the full account number.
	TotalFollowers       int64  `json:"total_followers"`
	AvailablePayoutMinor int64  `json:"available_payout_minor"`
	PayoutDestination    string `json:"payout_destination,omitempty"`
}

var ErrInvalidAnalyticsRange = errors.New("creator: range must be 7d, 30d or 90d")

// ParseAnalyticsRange maps the ?range= value to a day count, defaulting
// to 30d when omitted.
func ParseAnalyticsRange(raw string) (days int, err error) {
	switch raw {
	case "", "30d":
		return 30, nil
	case "7d":
		return 7, nil
	case "90d":
		return 90, nil
	default:
		return 0, ErrInvalidAnalyticsRange
	}
}

// AnalyticsSeries returns one row per day for the last `days` days
// (including today), zero-filled via generate_series so the frontend can
// chart it directly without filling gaps itself.
func (r *Repository) AnalyticsSeries(ctx context.Context, creatorID uuid.UUID, days int) (*Analytics, error) {
	query := `
		WITH days AS (
			SELECT generate_series(
				CURRENT_DATE - ($2 - 1) * INTERVAL '1 day',
				CURRENT_DATE,
				INTERVAL '1 day'
			)::date AS day
		),
		gifts AS (
			SELECT created_at::date AS day,
			       COALESCE(SUM(total_coins), 0) AS coins,
			       COALESCE(SUM(creator_share_minor), 0) AS revenue_minor
			FROM gift_transactions
			WHERE creator_id = $1 AND created_at >= CURRENT_DATE - ($2 - 1) * INTERVAL '1 day'
			GROUP BY 1
		),
		follows AS (
			SELECT created_at::date AS day, COUNT(*) AS n
			FROM creator_follows
			WHERE creator_id = $1 AND created_at >= CURRENT_DATE - ($2 - 1) * INTERVAL '1 day'
			GROUP BY 1
		),
		passes AS (
			SELECT ep.created_at::date AS day, COUNT(*) AS n,
			       COALESCE(SUM(t.amount_minor), 0) AS revenue_minor
			FROM event_passes ep
			JOIN events e ON e.id = ep.event_id
			LEFT JOIN transactions t ON t.id = ep.transaction_id AND t.status = 'succeeded'
			WHERE e.creator_id = $1 AND ep.created_at >= CURRENT_DATE - ($2 - 1) * INTERVAL '1 day'
			GROUP BY 1
		),
		plays AS (
			SELECT wh.watched_at::date AS day, COUNT(*) AS n
			FROM watch_history wh
			JOIN media_assets m ON m.id = wh.asset_id
			WHERE m.creator_id = $1 AND wh.watched_at >= CURRENT_DATE - ($2 - 1) * INTERVAL '1 day'
			GROUP BY 1
		)
		SELECT d.day,
		       COALESCE(g.coins, 0), COALESCE(g.revenue_minor, 0),
		       COALESCE(f.n, 0),
		       COALESCE(p.n, 0), COALESCE(p.revenue_minor, 0),
		       COALESCE(pl.n, 0)
		FROM days d
		LEFT JOIN gifts g   ON g.day = d.day
		LEFT JOIN follows f ON f.day = d.day
		LEFT JOIN passes p  ON p.day = d.day
		LEFT JOIN plays pl  ON pl.day = d.day
		ORDER BY d.day ASC`

	rows, err := r.pool.Query(ctx, query, creatorID, days)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := &Analytics{Days: days, Series: []AnalyticsDay{}}
	for rows.Next() {
		var day time.Time
		var d AnalyticsDay
		if err := rows.Scan(&day, &d.GiftCoins, &d.GiftRevenueMinorEstimate,
			&d.NewFollowers, &d.EventPassesSold, &d.EventPassRevenueMinor, &d.MediaPlays); err != nil {
			return nil, err
		}
		d.Date = day.Format("2006-01-02")
		out.Series = append(out.Series, d)
		out.Totals.GiftCoins += d.GiftCoins
		out.Totals.GiftRevenueMinorEstimate += d.GiftRevenueMinorEstimate
		out.Totals.NewFollowers += d.NewFollowers
		out.Totals.EventPassesSold += d.EventPassesSold
		out.Totals.EventPassRevenueMinor += d.EventPassRevenueMinor
		out.Totals.MediaPlays += d.MediaPlays
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out.TotalViews = out.Totals.MediaPlays
	out.TopReleases = []AnalyticsTopRelease{}
	out.TopRegions = []AnalyticsRegion{}
	r.fillAnalyticsExtras(ctx, creatorID, days, out)
	return out, nil
}

// fillAnalyticsExtras adds the design KPI aggregates. Every query is
// best-effort: a missing column/table on an older schema leaves the
// zero/empty value instead of failing the whole analytics page.
func (r *Repository) fillAnalyticsExtras(ctx context.Context, creatorID uuid.UUID, days int, out *Analytics) {
	since := `CURRENT_DATE - ($2 - 1) * INTERVAL '1 day'`
	_ = r.pool.QueryRow(ctx, `
		SELECT COALESCE(MAX(peak_viewer_count),0) FROM live_rooms
		WHERE creator_id = $1 AND started_at >= `+since, creatorID, days).Scan(&out.PeakConcurrent)
	var avgWatch *float64
	_ = r.pool.QueryRow(ctx, `
		SELECT AVG(wh.progress_sec) FROM watch_history wh
		JOIN media_assets m ON m.id = wh.asset_id
		WHERE m.creator_id = $1 AND wh.watched_at >= `+since+`
		  AND wh.progress_sec > 0`, creatorID, days).Scan(&avgWatch)
	if avgWatch != nil {
		sec := int64(*avgWatch + 0.5)
		out.AvgWatchSec = &sec
	}
	_ = r.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM watch_history wh
		JOIN media_assets m ON m.id = wh.asset_id
		WHERE m.creator_id = $1
		  AND wh.watched_at >= CURRENT_DATE - (2*$2 - 1) * INTERVAL '1 day'
		  AND wh.watched_at < `+since, creatorID, days).Scan(&out.PreviousTotalViews)
	_ = r.pool.QueryRow(ctx, `
		SELECT COUNT(*) FROM creator_follows
		WHERE creator_id = $1
		  AND created_at >= CURRENT_DATE - (2*$2 - 1) * INTERVAL '1 day'
		  AND created_at < `+since, creatorID, days).Scan(&out.PreviousNewFollowers)

	if rows, err := r.pool.Query(ctx, `
		SELECT m.id, m.title, m.media_type, COUNT(*) AS plays,
			AVG(NULLIF(wh.progress_sec,0)), COALESCE(m.cover_url,'')
		FROM watch_history wh
		JOIN media_assets m ON m.id = wh.asset_id
		WHERE m.creator_id = $1 AND wh.watched_at >= `+since+`
		GROUP BY m.id, m.title, m.media_type, m.cover_url
		ORDER BY plays DESC LIMIT 10`, creatorID, days); err == nil {
		defer rows.Close()
		for rows.Next() {
			var rel AnalyticsTopRelease
			var id uuid.UUID
			var avg *float64
			var cover string
			if err := rows.Scan(&id, &rel.Title, &rel.Type, &rel.Plays, &avg, &cover); err != nil {
				break
			}
			rel.ID = id.String()
			if avg != nil {
				sec := int64(*avg + 0.5)
				rel.AvgWatchSec = &sec
			}
			if resolved := r.imageURL(&cover); resolved != nil {
				rel.CoverURL = *resolved
			}
			out.TopReleases = append(out.TopReleases, rel)
		}
	}

	if rows, err := r.pool.Query(ctx, `
		SELECT TRIM(u.location) AS region, COUNT(DISTINCT wh.user_id) AS viewers
		FROM watch_history wh
		JOIN media_assets m ON m.id = wh.asset_id
		JOIN users u ON u.id = wh.user_id
		WHERE m.creator_id = $1 AND wh.watched_at >= `+since+`
		  AND u.location IS NOT NULL AND TRIM(u.location) <> ''
		GROUP BY TRIM(u.location)
		ORDER BY viewers DESC LIMIT 6`, creatorID, days); err == nil {
		defer rows.Close()
		var total int64
		for rows.Next() {
			var reg AnalyticsRegion
			if err := rows.Scan(&reg.Region, &reg.Viewers); err != nil {
				break
			}
			total += reg.Viewers
			out.TopRegions = append(out.TopRegions, reg)
		}
		if total > 0 {
			for i := range out.TopRegions {
				out.TopRegions[i].Percent = int(out.TopRegions[i].Viewers * 100 / total)
			}
		}
	}
	// Lifetime follower total + available payout (best-effort).
	_ = r.pool.QueryRow(ctx, `
		SELECT COALESCE(follower_count, 0) FROM creator_profiles WHERE user_id = $1`,
		creatorID).Scan(&out.TotalFollowers)
	var giftShare, passRevenue, paidOut int64
	_ = r.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(creator_share_minor), 0) FROM gift_transactions
		WHERE creator_id = $1`, creatorID).Scan(&giftShare)
	_ = r.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(t.amount_minor), 0)
		FROM event_passes ep
		JOIN events e ON e.id = ep.event_id
		JOIN transactions t ON t.id = ep.transaction_id AND t.status = 'succeeded'
		WHERE e.creator_id = $1 AND t.currency = 'NGN'`, creatorID).Scan(&passRevenue)
	_ = r.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(amount_minor), 0) FROM creator_payouts
		WHERE creator_id = $1 AND currency = 'NGN'
			AND status IN ('pending', 'processing', 'paid')`, creatorID).Scan(&paidOut)
	out.AvailablePayoutMinor = giftShare + passRevenue - paidOut
	if out.AvailablePayoutMinor < 0 {
		out.AvailablePayoutMinor = 0
	}
	var bankName, accountNumber *string
	if err := r.pool.QueryRow(ctx, `
		SELECT payout_bank_name, payout_account_number
		FROM creator_profiles WHERE user_id = $1`, creatorID).Scan(&bankName, &accountNumber); err == nil {
		out.PayoutDestination = MaskedPayoutDestination(bankName, accountNumber)
	}
}

// MaskedPayoutDestination renders "GTBank •••• 4819" for the mobile
// analytics payout card. Empty when no destination is on file; the
// full account number never leaves the backend.
func MaskedPayoutDestination(bankName, accountNumber *string) string {
	bank, acct := "", ""
	if bankName != nil {
		bank = *bankName
	}
	if accountNumber != nil {
		acct = *accountNumber
	}
	if bank == "" && acct == "" {
		return ""
	}
	if len(acct) > 4 {
		acct = "•••• " + acct[len(acct)-4:]
	} else if acct != "" {
		acct = "••••"
	}
	if bank == "" {
		return acct
	}
	if acct == "" {
		return bank
	}
	return bank + " · " + acct
}
