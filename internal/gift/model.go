package gift

import (
	"time"

	"github.com/google/uuid"
)

// CatalogItem mirrors a row in gift_catalog.
type CatalogItem struct {
	Code     string `json:"code"`
	Name     string `json:"name"`
	CoinCost int    `json:"coin_cost"`
	// IconURL is the resolved display URL for the uploaded gift
	// icon (gift_catalog.icon_url stores the object key; the column
	// is NOT NULL, so "" means no icon). Omitted when there is no
	// uploaded icon — the frontend falls back to its bundled gift
	// artwork by code.
	IconURL   *string `json:"icon_url,omitempty"`
	SortOrder int     `json:"sort_order"`
}

// Transaction mirrors a row in gift_transactions.
type Transaction struct {
	ID                uuid.UUID
	RoomID            uuid.UUID
	SenderID          uuid.UUID
	CreatorID         uuid.UUID
	GiftCode          string
	Quantity          int
	CoinCost          int
	TotalCoins        int
	CreatorShareBps   int
	CreatorShareMinor int
	Message           *string
	CreatedAt         time.Time
}
