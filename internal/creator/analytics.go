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

type Analytics struct {
	Range  string          `json:"range"`
	Days   int             `json:"days"`
	Totals AnalyticsTotals `json:"totals"`
	Series []AnalyticsDay  `json:"series"`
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
	return out, rows.Err()
}
