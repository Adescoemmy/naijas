package gift

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/liveroom"
	"naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/wallet"
	"naija-stream-auth/internal/ws"
)

// DefaultCreatorShareBps matches the schema's own column default (80%).
// ASSUMPTION — confirm this split with the client; it's not something to
// guess silently once real money is involved.
const DefaultCreatorShareBps = 8000

// CoinValueKobo is the assumed cash value of a single coin, in kobo, used
// only to compute creator_share_minor for payout accounting.
// ASSUMPTION — this must match whatever your coin_bundles pricing implies
// (price_ngn / coin_amount for a bundle). Confirm before relying on payouts.
const CoinValueKobo = 100 // i.e. 1 coin = ₦1.00

type Handler struct {
	Gifts   *Repository
	Rooms   *liveroom.Repository
	Wallets *wallet.Repository
	// Hub broadcasts gift.sent to the room and wallet.updated to the
	// sender. Optional — Broadcast is nil-safe.
	Hub *ws.Hub
}

// ListCatalog returns every purchasable gift. Public — no need to be logged
// in to see what gifts cost before deciding whether to top up coins.
func (h *Handler) ListCatalog(w http.ResponseWriter, r *http.Request) {
	items, err := h.Gifts.ListCatalog(r.Context())
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if items == nil {
		items = []CatalogItem{}
	}
	httputil.JSON(w, http.StatusOK, items)
}

type sendGiftRequest struct {
	GiftCode string  `json:"gift_code"`
	Quantity int     `json:"quantity"` // must be 1, 5 or 10 per the schema's CHECK constraint
	Message  *string `json:"message"`
}

type sendGiftResponse struct {
	TransactionID    uuid.UUID `json:"transaction_id"`
	TotalCoinsSpent  int       `json:"total_coins_spent"`
	RemainingBalance int       `json:"remaining_balance"`
	StageRaisedCoins int       `json:"stage_raised_coins"`
	StageGoalCoins   int       `json:"stage_goal_coins"`
}

// giftBroadcastPayload is the gift.sent WS payload. Split out so its shape
// (sender_handle + stage totals the room UI animates) is unit-testable.
func giftBroadcastPayload(giftTxID, roomID, senderID, creatorID uuid.UUID, senderHandle, giftCode, giftName string, iconURL *string, quantity, totalCoins, stageRaised, stageGoal int, message *string) map[string]interface{} {
	return map[string]interface{}{
		"transaction_id": giftTxID,
		"room_id":        roomID,
		"sender_id":      senderID,
		"sender_handle":  senderHandle,
		"creator_id":     creatorID,
		"gift_code":      giftCode,
		"gift_name":      giftName,
		// Resolved uploaded icon URL, or null when the gift has no
		// uploaded icon (frontend uses its bundled artwork by code).
		"icon_url":           iconURL,
		"quantity":           quantity,
		"total_coins":        totalCoins,
		"stage_raised_coins": stageRaised,
		"stage_goal_coins":   stageGoal,
		"message":            message,
	}
}

// SendGift spends coins on a gift inside a live room. Steps, in order:
//  1. Re-verify the room is live and gifts are allowed, and the gift exists and is active
//     (never trust coin_cost or the room's state from the client)
//  2. Debit the sender's wallet (ledger-backed, can't go negative)
//  3. Record the gift_transactions row
//  4. Bump the room's running stage_raised_coins total
//  5. Drop a gift_alert message into the room's chat feed
//
// If step 3 fails after step 2 succeeds, the coin spend is refunded — see
// the comment below. This is "eventually atomic" via compensation rather
// than a single cross-package DB transaction; fine for this stage, worth
// revisiting if you later want everything in one transaction.
func (h *Handler) SendGift(w http.ResponseWriter, r *http.Request) {
	roomID, err := uuid.Parse(chi.URLParam(r, "roomID"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid room id")
		return
	}

	var req sendGiftRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Quantity != 1 && req.Quantity != 5 && req.Quantity != 10 {
		httputil.Error(w, http.StatusBadRequest, "quantity must be 1, 5 or 10")
		return
	}

	senderID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	ctx := r.Context()

	room, err := h.Rooms.FindByID(ctx, roomID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "room not found")
		return
	}
	if room.Status != liveroom.StatusLive {
		httputil.Error(w, http.StatusConflict, "this room is not currently live")
		return
	}
	if !room.AllowGifts {
		httputil.Error(w, http.StatusForbidden, "gifting is disabled for this room")
		return
	}
	if !h.Gifts.GiftingEnabled(ctx) {
		httputil.Error(w, http.StatusForbidden, "virtual gifting is currently disabled on the platform")
		return
	}
	if room.CreatorID == senderID {
		httputil.Error(w, http.StatusBadRequest, "you cannot gift yourself")
		return
	}

	item, err := h.Gifts.FindActiveByCode(ctx, req.GiftCode)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "gift not found")
		return
	}

	totalCoins := item.CoinCost * req.Quantity
	giftTxID := uuid.New()

	if err := h.Wallets.Debit(ctx, senderID, totalCoins, wallet.TxTypeGiftSent, giftTxID); err != nil {
		if errors.Is(err, wallet.ErrInsufficientBalance) {
			httputil.ErrorCode(w, http.StatusPaymentRequired, "INSUFFICIENT_COINS", "insufficient coin balance — top up and try again")
			return
		}
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	creatorShareMinor := totalCoins * CoinValueKobo * DefaultCreatorShareBps / 10000

	if err := h.Gifts.Create(ctx, giftTxID, roomID, senderID, room.CreatorID, item.Code, req.Quantity, item.CoinCost, totalCoins, DefaultCreatorShareBps, creatorShareMinor, req.Message); err != nil {
		// Compensate: give the coins back since the gift itself was never recorded.
		_ = h.Wallets.Credit(ctx, senderID, totalCoins, wallet.TxTypeGiftRefund, giftTxID)
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	_ = h.Rooms.IncrementStageRaised(ctx, roomID, totalCoins)

	alertBody := fmt.Sprintf("sent %dx %s", req.Quantity, item.Name)
	_ = h.Gifts.InsertGiftAlertMessage(ctx, roomID, senderID, alertBody)

	wal, err := h.Wallets.GetOrCreate(ctx, senderID)
	remaining := 0
	if err == nil {
		remaining = wal.Balance
	}

	// Realtime: the room sees the gift land, the sender's other tabs see
	// their new balance.
	stageRaised := room.StageRaisedCoins + totalCoins
	h.Hub.Broadcast(ws.RoomChannel(roomID), "gift.sent", giftBroadcastPayload(
		giftTxID, roomID, senderID, room.CreatorID,
		h.Gifts.SenderHandle(ctx, senderID), item.Code, item.Name, item.IconURL,
		req.Quantity, totalCoins, stageRaised, room.StageGoalCoins, req.Message))
	h.Hub.Broadcast(ws.UserChannel(senderID), "wallet.updated", map[string]interface{}{
		"user_id": senderID,
		"balance": remaining,
		"delta":   -totalCoins,
		"reason":  "gift_sent",
	})

	httputil.JSON(w, http.StatusOK, sendGiftResponse{
		TransactionID:    giftTxID,
		TotalCoinsSpent:  totalCoins,
		RemainingBalance: remaining,
		StageRaisedCoins: stageRaised,
		StageGoalCoins:   room.StageGoalCoins,
	})
}
