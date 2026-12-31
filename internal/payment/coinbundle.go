package payment

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrBundleNotFound = errors.New("payment: coin bundle not found or inactive")

// CoinBundle mirrors a row in coin_bundles.
type CoinBundle struct {
	ID         uuid.UUID `json:"id"`
	Code       string    `json:"code"`
	CoinAmount int       `json:"coin_amount"`
	BonusCoins int       `json:"bonus_coins"`
	PriceNGN   int       `json:"price_ngn"`
	PriceUSD   int       `json:"price_usd"`
	PriceGBP   int       `json:"price_gbp"`
	IsPopular  bool      `json:"is_popular"`
}

// TotalCoins is what actually lands in the wallet — base amount plus bonus.
func (b *CoinBundle) TotalCoins() int { return b.CoinAmount + b.BonusCoins }

// PriceFor returns the minor-unit price for a given currency code.
func (b *CoinBundle) PriceFor(currency string) int {
	switch currency {
	case "NGN":
		return b.PriceNGN
	case "USD":
		return b.PriceUSD
	case "GBP":
		return b.PriceGBP
	default:
		return 0 // unsupported currency: checkout rejects, never NGN fallback
	}
}

type CoinBundleRepository struct {
	pool *pgxpool.Pool
}

func NewCoinBundleRepository(pool *pgxpool.Pool) *CoinBundleRepository {
	return &CoinBundleRepository{pool: pool}
}

// ListActive returns every purchasable coin bundle.
func (r *CoinBundleRepository) ListActive(ctx context.Context) ([]CoinBundle, error) {
	query := `
		SELECT id, code, coin_amount, bonus_coins, price_ngn, price_usd, price_gbp, is_popular
		FROM coin_bundles WHERE is_active = true ORDER BY coin_amount ASC`
	rows, err := r.pool.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	bundles := []CoinBundle{}
	for rows.Next() {
		var b CoinBundle
		if err := rows.Scan(&b.ID, &b.Code, &b.CoinAmount, &b.BonusCoins, &b.PriceNGN, &b.PriceUSD, &b.PriceGBP, &b.IsPopular); err != nil {
			return nil, err
		}
		bundles = append(bundles, b)
	}
	return bundles, rows.Err()
}

// FindActiveByCode fetches one bundle — used to re-verify price/coin amount
// server-side during checkout, same principle as event ticket tiers.
func (r *CoinBundleRepository) FindActiveByCode(ctx context.Context, code string) (*CoinBundle, error) {
	query := `
		SELECT id, code, coin_amount, bonus_coins, price_ngn, price_usd, price_gbp, is_popular
		FROM coin_bundles WHERE code = $1 AND is_active = true`
	var b CoinBundle
	err := r.pool.QueryRow(ctx, query, code).Scan(&b.ID, &b.Code, &b.CoinAmount, &b.BonusCoins, &b.PriceNGN, &b.PriceUSD, &b.PriceGBP, &b.IsPopular)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrBundleNotFound
	}
	return &b, err
}
