package creator

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
)

// AdCampaign mirrors event_ad_campaigns in the real schema:
// (id, event_id, creator_id, budget_ngn, target_state, cta_label,
// stream_quality, status active|paused|ended, created_at).
type AdCampaign struct {
	ID            uuid.UUID `json:"id"`
	EventID       uuid.UUID `json:"event_id"`
	CreatorID     uuid.UUID `json:"creator_id"`
	BudgetNGN     int       `json:"budget_ngn"` // kobo
	TargetState   *string   `json:"target_state,omitempty"`
	CTALabel      string    `json:"cta_label"`
	StreamQuality string    `json:"stream_quality"`
	Status        string    `json:"status"`
	CreatedAt     string    `json:"created_at"`
}

var (
	ErrEventNotOwned    = errors.New("creator: event not found or not owned by this creator")
	ErrCampaignNotFound = errors.New("creator: ad campaign not found")
)

const adCampaignColumns = `id, event_id, creator_id, budget_ngn, target_state, cta_label, stream_quality, status, created_at::text`

func scanAdCampaign(row pgx.Row) (*AdCampaign, error) {
	var c AdCampaign
	err := row.Scan(&c.ID, &c.EventID, &c.CreatorID, &c.BudgetNGN, &c.TargetState,
		&c.CTALabel, &c.StreamQuality, &c.Status, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrCampaignNotFound
	}
	return &c, err
}

func (r *Repository) ownsEvent(ctx context.Context, creatorID, eventID uuid.UUID) error {
	var owned bool
	err := r.pool.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM events WHERE id = $1 AND creator_id = $2)`,
		eventID, creatorID).Scan(&owned)
	if err != nil {
		return err
	}
	if !owned {
		return ErrEventNotOwned
	}
	return nil
}

func (r *Repository) CreateAdCampaign(ctx context.Context, creatorID uuid.UUID, c *AdCampaign) (*AdCampaign, error) {
	if err := r.ownsEvent(ctx, creatorID, c.EventID); err != nil {
		return nil, err
	}
	return scanAdCampaign(r.pool.QueryRow(ctx, `
		INSERT INTO event_ad_campaigns (event_id, creator_id, budget_ngn, target_state, cta_label, stream_quality, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+adCampaignColumns,
		c.EventID, creatorID, c.BudgetNGN, c.TargetState, c.CTALabel, c.StreamQuality, c.Status))
}

func (r *Repository) ListAdCampaigns(ctx context.Context, creatorID, eventID uuid.UUID) ([]AdCampaign, error) {
	if err := r.ownsEvent(ctx, creatorID, eventID); err != nil {
		return nil, err
	}
	rows, err := r.pool.Query(ctx,
		`SELECT `+adCampaignColumns+` FROM event_ad_campaigns WHERE event_id = $1 ORDER BY created_at DESC`, eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	campaigns := []AdCampaign{}
	for rows.Next() {
		c, err := scanAdCampaign(rows)
		if err != nil {
			return nil, err
		}
		campaigns = append(campaigns, *c)
	}
	return campaigns, rows.Err()
}

func (r *Repository) UpdateAdCampaign(ctx context.Context, creatorID, eventID, campaignID uuid.UUID, budgetNGN *int, targetState, ctaLabel, streamQuality, status *string) (*AdCampaign, error) {
	if err := r.ownsEvent(ctx, creatorID, eventID); err != nil {
		return nil, err
	}
	return scanAdCampaign(r.pool.QueryRow(ctx, `
		UPDATE event_ad_campaigns SET
			budget_ngn = COALESCE($3, budget_ngn),
			target_state = COALESCE($4, target_state),
			cta_label = COALESCE($5, cta_label),
			stream_quality = COALESCE($6, stream_quality),
			status = COALESCE($7, status)
		WHERE id = $1 AND event_id = $2 RETURNING `+adCampaignColumns,
		campaignID, eventID, budgetNGN, targetState, ctaLabel, streamQuality, status))
}

// ---------- Handlers (mounted behind RequireCreator in routes.go) ----------

type adCampaignRequest struct {
	BudgetNGN     *int    `json:"budget_ngn"`
	BudgetMinor   *int    `json:"budget_minor"` // alias, treated as kobo
	TargetState   *string `json:"target_state"`
	CTALabel      *string `json:"cta_label"`
	StreamQuality *string `json:"stream_quality"`
	Status        *string `json:"status"`
}

func validCampaignStatus(s string) bool {
	switch s {
	case "active", "paused", "ended":
		return true
	}
	return false
}

// campaignIDs pulls the creator + event ids every campaign handler needs,
// writing the error response itself when something is off.
func campaignIDs(w http.ResponseWriter, r *http.Request) (creatorID, eventID uuid.UUID, ok bool) {
	creatorID, ok = r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return uuid.Nil, uuid.Nil, false
	}
	eventID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid event id")
		return uuid.Nil, uuid.Nil, false
	}
	return creatorID, eventID, true
}

func writeCampaignError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrEventNotOwned) || errors.Is(err, ErrCampaignNotFound) {
		httputil.Error(w, http.StatusNotFound, "event or ad campaign not found")
		return
	}
	httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
}

func (h *Handler) CreateAdCampaign(w http.ResponseWriter, r *http.Request) {
	creatorID, eventID, ok := campaignIDs(w, r)
	if !ok {
		return
	}
	var req adCampaignRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	campaign := &AdCampaign{EventID: eventID, CTALabel: "Join Waiting List", StreamQuality: "1080p60", Status: "active", TargetState: req.TargetState}
	budget := req.BudgetNGN
	if budget == nil {
		budget = req.BudgetMinor
	}
	if budget != nil {
		if *budget < 0 {
			httputil.Error(w, http.StatusBadRequest, "budget_ngn cannot be negative")
			return
		}
		campaign.BudgetNGN = *budget
	}
	if req.CTALabel != nil {
		campaign.CTALabel = *req.CTALabel
	}
	if req.StreamQuality != nil {
		campaign.StreamQuality = *req.StreamQuality
	}
	if req.Status != nil {
		if !validCampaignStatus(*req.Status) {
			httputil.Error(w, http.StatusBadRequest, "status must be active, paused or ended")
			return
		}
		campaign.Status = *req.Status
	}
	created, err := h.Creators.CreateAdCampaign(r.Context(), creatorID, campaign)
	if err != nil {
		writeCampaignError(w, err)
		return
	}
	httputil.JSON(w, http.StatusCreated, created)
}

func (h *Handler) ListAdCampaigns(w http.ResponseWriter, r *http.Request) {
	creatorID, eventID, ok := campaignIDs(w, r)
	if !ok {
		return
	}
	campaigns, err := h.Creators.ListAdCampaigns(r.Context(), creatorID, eventID)
	if err != nil {
		writeCampaignError(w, err)
		return
	}
	httputil.JSON(w, http.StatusOK, campaigns)
}

func (h *Handler) UpdateAdCampaign(w http.ResponseWriter, r *http.Request) {
	creatorID, eventID, ok := campaignIDs(w, r)
	if !ok {
		return
	}
	campaignID, err := uuid.Parse(chi.URLParam(r, "campaignID"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid campaign id")
		return
	}
	var req adCampaignRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	budget := req.BudgetNGN
	if budget == nil {
		budget = req.BudgetMinor
	}
	if budget != nil && *budget < 0 {
		httputil.Error(w, http.StatusBadRequest, "budget_ngn cannot be negative")
		return
	}
	if req.Status != nil && !validCampaignStatus(*req.Status) {
		httputil.Error(w, http.StatusBadRequest, "status must be active, paused or ended")
		return
	}
	updated, err := h.Creators.UpdateAdCampaign(r.Context(), creatorID, eventID, campaignID,
		budget, req.TargetState, req.CTALabel, req.StreamQuality, req.Status)
	if err != nil {
		writeCampaignError(w, err)
		return
	}
	httputil.JSON(w, http.StatusOK, updated)
}
