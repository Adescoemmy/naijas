package admin

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/gift"
	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/upload"
)

// Admin gift catalog: the seed/admin path for gift icons. An admin
// uploads an icon (POST /admin/uploads/presign {kind:"gift_icon"} ->
// PUT -> POST /admin/uploads/confirm), then attaches it with
// PUT /admin/gifts/{code} {icon_object_key}. icon_url in responses
// is the resolved display URL; omitted means no uploaded icon and
// the frontend uses its bundled gift artwork.

var giftCodeRegex = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// ListGifts backs GET /admin/gifts: every gift incl. inactive.
func (h *Handler) ListGifts(w http.ResponseWriter, r *http.Request) {
	items := []gift.AdminCatalogItem{}
	if h.Gifts != nil {
		var err error
		items, err = h.Gifts.ListAllCatalog(r.Context())
		if err != nil {
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
		if items == nil {
			items = []gift.AdminCatalogItem{}
		}
	}
	httputil.JSON(w, http.StatusOK, items)
}

type upsertGiftRequest struct {
	Code     string  `json:"code"` // POST /admin/gifts only; path wins on PUT/PATCH
	Name     *string `json:"name"`
	CoinCost *int    `json:"coin_cost"`
	// IconURL/IconObjectKey: the admin's own uploaded gift icon
	// (object key or display URL); "" clears it back to the
	// bundled-artwork fallback.
	IconURL       *string `json:"icon_url"`
	IconObjectKey *string `json:"icon_object_key"`
	SortOrder     *int    `json:"sort_order"`
	IsActive      *bool   `json:"is_active"`
}

// UpsertGift backs POST /admin/gifts and PUT/PATCH
// /admin/gifts/{code}: create or edit one catalog gift.
func (h *Handler) UpsertGift(w http.ResponseWriter, r *http.Request) {
	if h.Gifts == nil {
		httputil.Error(w, http.StatusInternalServerError, "gift catalog is not configured")
		return
	}
	var req upsertGiftRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	code := strings.ToLower(strings.TrimSpace(chi.URLParam(r, "code")))
	if code == "" {
		code = strings.ToLower(strings.TrimSpace(req.Code))
	}
	if !giftCodeRegex.MatchString(code) {
		httputil.Error(w, http.StatusBadRequest, "code must be lowercase letters, numbers, - or _")
		return
	}
	if req.Name != nil && strings.TrimSpace(*req.Name) == "" {
		httputil.Error(w, http.StatusBadRequest, "name must not be empty")
		return
	}
	if req.CoinCost != nil && *req.CoinCost <= 0 {
		httputil.Error(w, http.StatusBadRequest, "coin_cost must be positive")
		return
	}

	iconRef := req.IconURL
	if req.IconObjectKey != nil {
		iconRef = req.IconObjectKey
	}
	var icon *string
	if iconRef != nil {
		if h.Uploads == nil {
			httputil.ErrorCode(w, http.StatusNotImplemented, "STORAGE_NOT_CONFIGURED",
				"uploads are not configured yet — storage credentials are missing")
			return
		}
		adminID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
		if !ok {
			httputil.Error(w, http.StatusUnauthorized, "authentication required")
			return
		}
		// Echoing the current icon URL back is a no-op.
		var current *string
		if existing, err := h.Gifts.ListAllCatalog(r.Context()); err == nil {
			for i := range existing {
				if existing[i].Code == code {
					current = existing[i].IconURL
				}
			}
		}
		var err error
		icon, err = h.Uploads.ImageField(r.Context(), adminID, iconRef, current)
		if err != nil {
			upload.WriteError(w, err)
			return
		}
	}

	item, err := h.Gifts.UpsertGift(r.Context(), code, gift.GiftPatch{
		Name: req.Name, CoinCost: req.CoinCost, IconURL: icon,
		SortOrder: req.SortOrder, IsActive: req.IsActive,
	})
	if err != nil {
		// A brand-new code without name/coin_cost fails the NOT
		// NULL / CHECK constraints — say so plainly.
		httputil.Error(w, http.StatusBadRequest,
			"could not save gift — a new gift needs name and a positive coin_cost")
		return
	}
	httputil.JSON(w, http.StatusOK, item)
}

// giftUploadHandler is the image-only upload handler for admins
// (gift icons). Built per call from the wired service so main.go
// only sets Handler.Uploads.
func (h *Handler) giftUploadHandler() *upload.Handler {
	return &upload.Handler{Service: h.Uploads, ImageOnly: true, AllowGiftIcon: true}
}

// PresignGiftUpload backs POST /admin/uploads/presign.
func (h *Handler) PresignGiftUpload(w http.ResponseWriter, r *http.Request) {
	h.giftUploadHandler().Presign(w, r)
}

// ConfirmGiftUpload backs POST /admin/uploads/confirm.
func (h *Handler) ConfirmGiftUpload(w http.ResponseWriter, r *http.Request) {
	h.giftUploadHandler().Confirm(w, r)
}
