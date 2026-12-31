package gift

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"naija-stream-auth/internal/storage"
)

var ErrCatalogItemNotFound = errors.New("gift: catalog item not found or inactive")

type Repository struct {
	pool *pgxpool.Pool
	// Storage resolves image object keys into display URLs.
	// Nil-safe filtering still applies. Wired in main.go.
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
		var icon string
		if err := rows.Scan(&c.Code, &c.Name, &c.CoinCost, &icon, &c.SortOrder); err != nil {
			return nil, err
		}
		c.IconURL = r.imageURL(&icon)
		items = append(items, c)
	}
	return items, rows.Err()
}

// FindActiveByCode fetches one active gift by its catalog code — used to
// re-verify the coin cost server-side rather than trusting the client.
func (r *Repository) FindActiveByCode(ctx context.Context, code string) (*CatalogItem, error) {
	query := `SELECT code, name, coin_cost, icon_url, sort_order FROM gift_catalog WHERE code = $1 AND is_active = true`
	var c CatalogItem
	var icon string
	err := r.pool.QueryRow(ctx, query, code).Scan(&c.Code, &c.Name, &c.CoinCost, &icon, &c.SortOrder)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrCatalogItemNotFound
	}
	if err == nil {
		c.IconURL = r.imageURL(&icon)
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

// ListAllCatalog is the admin variant: every gift, active or not,
// with is_active so the console can show what is purchasable.
type AdminCatalogItem struct {
	CatalogItem
	IsActive bool `json:"is_active"`
}

func (r *Repository) ListAllCatalog(ctx context.Context) ([]AdminCatalogItem, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT code, name, coin_cost, icon_url, sort_order, is_active
		FROM gift_catalog ORDER BY sort_order ASC, code ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []AdminCatalogItem{}
	for rows.Next() {
		var item AdminCatalogItem
		var icon string
		if err := rows.Scan(&item.Code, &item.Name, &item.CoinCost, &icon,
			&item.SortOrder, &item.IsActive); err != nil {
			return nil, err
		}
		item.IconURL = r.imageURL(&icon)
		items = append(items, item)
	}
	return items, rows.Err()
}

// GiftPatch carries optional admin edits; nil leaves a field as is.
// IconURL is the verified upload object key ("" clears the icon —
// the column is NOT NULL, so empty string is the cleared value).
type GiftPatch struct {
	Name      *string
	CoinCost  *int
	IconURL   *string
	SortOrder *int
	IsActive  *bool
}

// UpsertGift creates or updates one catalog gift (admin). A new code
// needs name + coin_cost (handler-enforced); icon defaults to ""
// (bundled-artwork fallback) until an icon is uploaded.
func (r *Repository) UpsertGift(ctx context.Context, code string, p GiftPatch) (*AdminCatalogItem, error) {
	name, coinCost, icon, sortOrder, isActive := "", 0, "", 0, true
	if p.Name != nil {
		name = *p.Name
	}
	if p.CoinCost != nil {
		coinCost = *p.CoinCost
	}
	if p.IconURL != nil {
		icon = *p.IconURL
	}
	if p.SortOrder != nil {
		sortOrder = *p.SortOrder
	}
	if p.IsActive != nil {
		isActive = *p.IsActive
	}
	var item AdminCatalogItem
	var storedIcon string
	err := r.pool.QueryRow(ctx, `
		INSERT INTO gift_catalog (code, name, coin_cost, icon_url, sort_order, is_active)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (code) DO UPDATE SET
			name = CASE WHEN $7 THEN EXCLUDED.name ELSE gift_catalog.name END,
			coin_cost = CASE WHEN $8 THEN EXCLUDED.coin_cost ELSE gift_catalog.coin_cost END,
			icon_url = CASE WHEN $9 THEN EXCLUDED.icon_url ELSE gift_catalog.icon_url END,
			sort_order = CASE WHEN $10 THEN EXCLUDED.sort_order ELSE gift_catalog.sort_order END,
			is_active = CASE WHEN $11 THEN EXCLUDED.is_active ELSE gift_catalog.is_active END
		RETURNING code, name, coin_cost, icon_url, sort_order, is_active`,
		code, name, coinCost, icon, sortOrder, isActive,
		p.Name != nil, p.CoinCost != nil, p.IconURL != nil,
		p.SortOrder != nil, p.IsActive != nil).
		Scan(&item.Code, &item.Name, &item.CoinCost, &storedIcon, &item.SortOrder, &item.IsActive)
	if err != nil {
		return nil, err
	}
	item.IconURL = r.imageURL(&storedIcon)
	return &item, nil
}

// GiftingEnabled reads the Platform Settings virtual-gifting switch
// (admin console). Missing row/table = enabled: gifting shipped live
// before the toggle was enforced (migration 015 flips the seeded
// false to true), so only an explicit false stops new gifts.
func (r *Repository) GiftingEnabled(ctx context.Context) bool {
	var enabled bool
	err := r.pool.QueryRow(ctx, `
		SELECT COALESCE((value_json)::boolean, true)
		FROM platform_settings WHERE key = 'gifting_enabled'`).Scan(&enabled)
	if err != nil {
		return true
	}
	return enabled
}
