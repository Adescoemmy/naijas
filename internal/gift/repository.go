package gift

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrCatalogItemNotFound = errors.New("gift: catalog item not found or inactive")

type Repository struct {
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool}
}

// ListCatalog returns every active gift, cheapest/first sort_order first.
func (r *Repository) ListCatalog(ctx context.Context) ([]CatalogItem, error) {
	query := `
		SELECT code, name, coin_cost, icon_url, sort_order
		FROM gift_catalog
		WHERE is_active = true
		ORDER BY sort_order ASC`
	rows, err := r.pool.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := []CatalogItem{}
	for rows.Next() {
		var c CatalogItem
		if err := rows.Scan(&c.Code, &c.Name, &c.CoinCost, &c.IconURL, &c.SortOrder); err != nil {
			return nil, err
		}
		items = append(items, c)
	}
	return items, rows.Err()
}

// FindActiveByCode fetches one active gift by its catalog code — used to
// re-verify the coin cost server-side rather than trusting the client.
func (r *Repository) FindActiveByCode(ctx context.Context, code string) (*CatalogItem, error) {
	query := `SELECT code, name, coin_cost, icon_url, sort_order FROM gift_catalog WHERE code = $1 AND is_active = true`
	var c CatalogItem
	err := r.pool.QueryRow(ctx, query, code).Scan(&c.Code, &c.Name, &c.CoinCost, &c.IconURL, &c.SortOrder)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrCatalogItemNotFound
	}
	return &c, err
}

// Create inserts a gift_transactions row with a caller-supplied ID so it can
// be used as the coin_ledger reference_id for the matching debit — see
// internal/gift/handlers.go SendGift for how these are tied together.
func (r *Repository) Create(ctx context.Context, id, roomID, senderID, creatorID uuid.UUID, giftCode string, quantity, coinCost, totalCoins, creatorShareBps, creatorShareMinor int, message *string) error {
	query := `
		INSERT INTO gift_transactions (id, room_id, sender_id, creator_id, gift_code, quantity, coin_cost, total_coins, creator_share_bps, creator_share_minor, message)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`
	_, err := r.pool.Exec(ctx, query, id, roomID, senderID, creatorID, giftCode, quantity, coinCost, totalCoins, creatorShareBps, creatorShareMinor, message)
	return err
}

// InsertGiftAlertMessage drops a 'gift_alert' row into live_chat_messages so
// the gift shows up in the room's chat feed alongside regular messages.
func (r *Repository) InsertGiftAlertMessage(ctx context.Context, roomID, senderID uuid.UUID, body string) error {
	query := `
		INSERT INTO live_chat_messages (room_id, user_id, message_type, body)
		VALUES ($1, $2, 'gift_alert', $3)`
	_, err := r.pool.Exec(ctx, query, roomID, senderID, body)
	return err
}

// SenderHandle resolves a sender's @handle for the gift broadcast payload.
func (r *Repository) SenderHandle(ctx context.Context, senderID uuid.UUID) string {
	var handle string
	_ = r.pool.QueryRow(ctx, `SELECT handle FROM users WHERE id = $1`, senderID).Scan(&handle)
	return handle
}
