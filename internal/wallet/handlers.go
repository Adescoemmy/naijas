package wallet

import (
	"net/http"

	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
)

type Handler struct {
	Wallets *Repository
}

// Balance returns the caller's current coin balance, creating the wallet
// row on first access if it doesn't exist yet.
func (h *Handler) Balance(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}

	wal, err := h.Wallets.GetOrCreate(r.Context(), userID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	httputil.JSON(w, http.StatusOK, wal)
}

// History returns the caller's recent coin ledger entries for the
// wallet "Recent Activity" list (Journey 8 step 10). An account with
// no activity gets an empty list, not an error, so the screen can
// show its designed empty state.
func (h *Handler) History(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	entries, err := h.Wallets.ListHistory(r.Context(), userID, 20)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]any{"items": entries})
}
