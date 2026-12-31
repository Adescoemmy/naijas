package admin

// Journey 7 (Admin Console) gap-closure endpoints.
//
// The console screens were wired to list endpoints only; the designed
// actions (feature an event, approve/edit a track, manage a video,
// create/edit a subscription tier, keyword filter, hold a report,
// inspect a user/creator/stream) had nowhere real to go. This file
// adds those writes/reads against the existing tables. Queries go
// through the settings repository's pool (same package) so no new
// wiring is needed in main.go beyond the optional MediaMTX config.
//
// Columns added by migrations/011_journey7.sql (rights_status,
// plan description/is_popular/trial_days, moderation 'held') are
// read/written with a pre-migration fallback where a read must not
// break, and a clear error where a write cannot be honoured.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
)

func (h *Handler) pool() *pgxpool.Pool {
	if h.Settings == nil {
		return nil
	}
	return h.Settings.pool
}

func (h *Handler) requirePool(w http.ResponseWriter) (*pgxpool.Pool, bool) {
	pool := h.pool()
	if pool == nil {
		httputil.Error(w, http.StatusServiceUnavailable, "admin database access is not configured")
		return nil, false
	}
	return pool, true
}

func (h *Handler) audit(ctx context.Context, action, targetType string, targetID *uuid.UUID, meta map[string]interface{}) {
	if h.Audit == nil {
		return
	}
	actorID, _ := ctx.Value(middleware.ContextKeyUserID).(uuid.UUID)
	_ = h.Audit.LogRequest(ctx, actorID, action, targetType, targetID, meta)
}

func parseID(w http.ResponseWriter, r *http.Request, what string) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid "+what+" id")
		return uuid.Nil, false
	}
	return id, true
}

// ---- Events: feature/unfeature + status -------------------------------

type updateEventRequest struct {
	IsFeatured *bool   `json:"is_featured"`
	Status     *string `json:"status"`
}

var eventStatuses = map[string]bool{
	"draft": true, "scheduled": true, "starting_soon": true, "live": true,
	"ended": true, "replay_available": true, "archived": true, "terminated": true,
}

// UpdateEvent backs PATCH /admin/events/{id}: the Event Management
// Feature/Unfeature button (and unpublish via status) for real.
func (h *Handler) UpdateEvent(w http.ResponseWriter, r *http.Request) {
	pool, ok := h.requirePool(w)
	if !ok {
		return
	}
	id, ok := parseID(w, r, "event")
	if !ok {
		return
	}
	var req updateEventRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.IsFeatured == nil && req.Status == nil {
		httputil.Error(w, http.StatusBadRequest, "nothing to update: send is_featured and/or status")
		return
	}
	if req.Status != nil && !eventStatuses[*req.Status] {
		httputil.Error(w, http.StatusBadRequest, "invalid event status")
		return
	}
	var featured bool
	var status string
	err := pool.QueryRow(r.Context(), `
		UPDATE events SET
			is_featured = COALESCE($2, is_featured),
			status = COALESCE($3, status),
			updated_at = now()
		WHERE id = $1
		RETURNING is_featured, status`, id, req.IsFeatured, req.Status).Scan(&featured, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		httputil.Error(w, http.StatusNotFound, "event not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	h.audit(r.Context(), "admin.update_event", "event", &id, map[string]interface{}{
		"is_featured": featured, "status": status,
	})
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"id": id, "is_featured": featured, "status": status,
	})
}

// ---- Media: edit / approve (rights) / video log ------------------------

type updateMediaRequest struct {
	Title        *string `json:"title"`
	Description  *string `json:"description"`
	Genre        *string `json:"genre"`
	Visibility   *string `json:"visibility"`
	IsFeatured   *bool   `json:"is_featured"`
	RightsStatus *string `json:"rights_status"`
	Status       *string `json:"status"` // transcode_status
}

// updateMedia backs PATCH /admin/music/{id} and PATCH /admin/videos/{id}.
// Approve in the catalog is rights_status=approved; Edit sends the
// metadata fields. The media_type guard stops a video id being edited
// through the music route (and vice versa).
func (h *Handler) updateMedia(w http.ResponseWriter, r *http.Request, mediaTypes []string) {
	pool, ok := h.requirePool(w)
	if !ok {
		return
	}
	id, ok := parseID(w, r, "media")
	if !ok {
		return
	}
	var req updateMediaRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Title != nil && strings.TrimSpace(*req.Title) == "" {
		httputil.Error(w, http.StatusBadRequest, "title must not be empty")
		return
	}
	if req.Visibility != nil {
		switch *req.Visibility {
		case "public", "unlisted", "subscribers":
		default:
			httputil.Error(w, http.StatusBadRequest, "visibility must be public, unlisted or subscribers")
			return
		}
	}
	if req.RightsStatus != nil {
		switch *req.RightsStatus {
		case "pending", "approved", "rejected":
		default:
			httputil.Error(w, http.StatusBadRequest, "rights_status must be pending, approved or rejected")
			return
		}
	}
	if req.Status != nil {
		switch *req.Status {
		case "uploading", "processing", "published", "failed", "draft", "rejected":
		default:
			httputil.Error(w, http.StatusBadRequest, "status must be uploading, processing, published, failed, draft or rejected")
			return
		}
	}

	ctx := r.Context()
	// rights_status arrives with migration 011; without it, a rights
	// write cannot be honoured and must say so instead of faking it.
	if req.RightsStatus != nil && !h.columnExists(ctx, "media_assets", "rights_status") {
		httputil.Error(w, http.StatusConflict, "rights review needs migration 011_journey7.sql applied first")
		return
	}
	var title, status, rights, visibility string
	var featured bool
	var err error
	if h.columnExists(ctx, "media_assets", "rights_status") {
		err = pool.QueryRow(ctx, `
			UPDATE media_assets SET
				title = COALESCE($3, title),
				description = COALESCE($4, description),
				genre = COALESCE($5, genre),
				visibility = COALESCE($6, visibility),
				is_featured = COALESCE($7, is_featured),
				transcode_status = COALESCE($8, transcode_status),
				rights_status = COALESCE($9, rights_status)
			WHERE id = $1 AND media_type = ANY($2)
			RETURNING title, transcode_status, rights_status, visibility, is_featured`,
			id, mediaTypes, req.Title, req.Description, req.Genre, req.Visibility,
			req.IsFeatured, req.Status, req.RightsStatus).
			Scan(&title, &status, &rights, &visibility, &featured)
	} else {
		// Pre-011: metadata edits still work; rights stays unreported.
		err = pool.QueryRow(ctx, `
			UPDATE media_assets SET
				title = COALESCE($3, title),
				description = COALESCE($4, description),
				genre = COALESCE($5, genre),
				visibility = COALESCE($6, visibility),
				is_featured = COALESCE($7, is_featured),
				transcode_status = COALESCE($8, transcode_status)
			WHERE id = $1 AND media_type = ANY($2)
			RETURNING title, transcode_status, visibility, is_featured`,
			id, mediaTypes, req.Title, req.Description, req.Genre, req.Visibility,
			req.IsFeatured, req.Status).
			Scan(&title, &status, &visibility, &featured)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		httputil.Error(w, http.StatusNotFound, "media item not found")
		return
	}
	if err != nil {
		// Pre-011 database without rights_status in the UPDATE either.
		if strings.Contains(err.Error(), "rights_status") {
			httputil.Error(w, http.StatusConflict, "rights review needs migration 011_journey7.sql applied first")
			return
		}
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	h.audit(ctx, "admin.update_media", "media_asset", &id, map[string]interface{}{
		"status": status, "rights_status": rights, "is_featured": featured,
	})
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"id": id, "title": title, "status": status, "rights_status": rights,
		"visibility": visibility, "is_featured": featured,
	})
}

func (h *Handler) UpdateMusic(w http.ResponseWriter, r *http.Request) {
	h.updateMedia(w, r, []string{"track"})
}

func (h *Handler) UpdateVideo(w http.ResponseWriter, r *http.Request) {
	h.updateMedia(w, r, []string{"video", "replay"})
}

func (h *Handler) columnExists(ctx context.Context, table, column string) bool {
	pool := h.pool()
	if pool == nil {
		return false
	}
	var exists bool
	err := pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM information_schema.columns
			WHERE table_name = $1 AND column_name = $2)`, table, column).Scan(&exists)
	return err == nil && exists
}

// VideoLog backs GET /admin/videos/{id}/log: the real processing state
// of the asset. There is no transcoder log store, so this reports the
// stored facts (status, object/HLS presence, size, type) and says so —
// never invented log lines or percentages.
func (h *Handler) VideoLog(w http.ResponseWriter, r *http.Request) {
	pool, ok := h.requirePool(w)
	if !ok {
		return
	}
	id, ok := parseID(w, r, "video")
	if !ok {
		return
	}
	var title, status, visibility string
	var durationSec *int
	var sizeBytes *int64
	var contentType, hlsURL, objectKey *string
	var createdAt time.Time
	err := pool.QueryRow(r.Context(), `
		SELECT title, transcode_status, visibility, duration_sec, size_bytes,
			content_type, hls_master_url, object_key, created_at
		FROM media_assets
		WHERE id = $1 AND media_type IN ('video', 'replay')`, id).
		Scan(&title, &status, &visibility, &durationSec, &sizeBytes,
			&contentType, &hlsURL, &objectKey, &createdAt)
	if errors.Is(err, pgx.ErrNoRows) {
		httputil.Error(w, http.StatusNotFound, "video not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	note := "No transcoder log is stored for this video; this is its current processing state."
	switch status {
	case "published":
		note = "Processing finished and the video is published. No transcoder log is stored."
	case "processing", "uploading":
		note = "The video is still being processed. No transcoder log or percentage is stored."
	case "failed":
		note = "Processing failed. No transcoder error log is stored; re-upload or check the source file."
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"id": id, "title": title, "status": status, "visibility": visibility,
		"duration_sec": durationSec, "size_bytes": sizeBytes,
		"content_type": contentType,
		"has_hls":      hlsURL != nil && *hlsURL != "",
		"has_source":   objectKey != nil && *objectKey != "",
		"created_at":   createdAt,
		"note":         note,
	})
}

// ---- Subscription tiers -------------------------------------------------

type adminPlan struct {
	Code            string   `json:"code"`
	Name            string   `json:"name"`
	BillingPeriod   string   `json:"billing_period"`
	PriceNGN        int      `json:"price_ngn"` // minor units (kobo)
	PriceUSD        int      `json:"price_usd"`
	PriceGBP        int      `json:"price_gbp"`
	Description     string   `json:"description"`
	Features        []string `json:"features"`
	IsPopular       bool     `json:"is_popular"`
	IsActive        bool     `json:"is_active"`
	TrialDays       int      `json:"trial_days"`
	MaxStreams      int      `json:"max_streams"`
	SubscriberCount int      `json:"subscriber_count"` // active, in-period
	TotalCount      int      `json:"total_count"`
}

func (h *Handler) listPlans(ctx context.Context) ([]adminPlan, error) {
	pool := h.pool()
	if pool == nil {
		return nil, errors.New("admin: no pool")
	}
	rich := h.columnExists(ctx, "subscription_plans", "description")
	extra := `' '::text, false, 0`
	if rich {
		extra = `COALESCE(p.description, ''), COALESCE(p.is_popular, false), COALESCE(p.trial_days, 0)`
	}
	rows, err := pool.Query(ctx, `
		SELECT p.code, p.name, p.billing_period, p.price_ngn, p.price_usd,
			p.price_gbp, p.features_json, p.is_active, p.max_streams,
			`+extra+`,
			(SELECT count(*) FROM subscriptions s
				WHERE s.plan_code = p.code AND s.status = 'active'
					AND s.current_period_end > now()),
			(SELECT count(*) FROM subscriptions s WHERE s.plan_code = p.code)
		FROM subscription_plans p
		ORDER BY p.price_ngn ASC, p.code ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	plans := []adminPlan{}
	for rows.Next() {
		var p adminPlan
		var featuresRaw []byte
		if err := rows.Scan(&p.Code, &p.Name, &p.BillingPeriod, &p.PriceNGN,
			&p.PriceUSD, &p.PriceGBP, &featuresRaw, &p.IsActive, &p.MaxStreams,
			&p.Description, &p.IsPopular, &p.TrialDays,
			&p.SubscriberCount, &p.TotalCount); err != nil {
			return nil, err
		}
		p.Description = strings.TrimSpace(p.Description)
		p.Features = []string{}
		if len(featuresRaw) > 0 {
			_ = json.Unmarshal(featuresRaw, &p.Features)
		}
		plans = append(plans, p)
	}
	return plans, rows.Err()
}

// ListSubscriptionPlans backs GET /admin/subscription-plans: every tier
// (active or not) with prices, description and real subscriber counts.
func (h *Handler) ListSubscriptionPlans(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.requirePool(w); !ok {
		return
	}
	plans, err := h.listPlans(r.Context())
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, plans)
}

type planRequest struct {
	Code          *string   `json:"code"`
	Name          *string   `json:"name"`
	BillingPeriod *string   `json:"billing_period"`
	PriceNGN      *int      `json:"price_ngn"`
	PriceUSD      *int      `json:"price_usd"`
	PriceGBP      *int      `json:"price_gbp"`
	Description   *string   `json:"description"`
	Features      *[]string `json:"features"`
	IsPopular     *bool     `json:"is_popular"`
	IsActive      *bool     `json:"is_active"`
	TrialDays     *int      `json:"trial_days"`
	MaxStreams    *int      `json:"max_streams"`
}

var planCodePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{1,63}$`)

func validatePlan(w http.ResponseWriter, req planRequest, creating bool) bool {
	if creating {
		if req.Code == nil || !planCodePattern.MatchString(*req.Code) {
			httputil.Error(w, http.StatusBadRequest, "code must be lowercase letters, numbers, dashes or underscores")
			return false
		}
		if req.Name == nil || strings.TrimSpace(*req.Name) == "" {
			httputil.Error(w, http.StatusBadRequest, "name is required")
			return false
		}
	}
	if req.BillingPeriod != nil && *req.BillingPeriod != "monthly" && *req.BillingPeriod != "annual" {
		httputil.Error(w, http.StatusBadRequest, "billing_period must be monthly or annual")
		return false
	}
	for _, price := range []*int{req.PriceNGN, req.PriceUSD, req.PriceGBP, req.TrialDays} {
		if price != nil && *price < 0 {
			httputil.Error(w, http.StatusBadRequest, "prices and trial_days must not be negative")
			return false
		}
	}
	if req.MaxStreams != nil && (*req.MaxStreams < 1 || *req.MaxStreams > 10) {
		httputil.Error(w, http.StatusBadRequest, "max_streams must be between 1 and 10")
		return false
	}
	return true
}

func (h *Handler) writePlan(w http.ResponseWriter, r *http.Request, code string, req planRequest, creating bool) {
	pool, ok := h.requirePool(w)
	if !ok {
		return
	}
	ctx := r.Context()
	rich := h.columnExists(ctx, "subscription_plans", "description")
	if !rich && (req.Description != nil || req.IsPopular != nil || req.TrialDays != nil) {
		httputil.Error(w, http.StatusConflict, "tier descriptions need migration 011_journey7.sql applied first")
		return
	}
	featuresJSON, _ := json.Marshal([]string{})
	if req.Features != nil {
		featuresJSON, _ = json.Marshal(*req.Features)
	}
	var err error
	if creating {
		if rich {
			_, err = pool.Exec(ctx, `
				INSERT INTO subscription_plans
					(code, name, billing_period, price_ngn, price_usd, price_gbp,
					 features_json, is_active, max_streams, description, is_popular, trial_days)
				VALUES ($1, $2, COALESCE($3, 'monthly'), COALESCE($4, 0), COALESCE($5, 0),
					COALESCE($6, 0), $7, COALESCE($8, true), COALESCE($9, 2),
					COALESCE($10, ''), COALESCE($11, false), COALESCE($12, 0))`,
				code, *req.Name, req.BillingPeriod, req.PriceNGN, req.PriceUSD, req.PriceGBP,
				featuresJSON, req.IsActive, req.MaxStreams, req.Description, req.IsPopular, req.TrialDays)
		} else {
			_, err = pool.Exec(ctx, `
				INSERT INTO subscription_plans
					(code, name, billing_period, price_ngn, price_usd, price_gbp,
					 features_json, is_active, max_streams)
				VALUES ($1, $2, COALESCE($3, 'monthly'), COALESCE($4, 0), COALESCE($5, 0),
					COALESCE($6, 0), $7, COALESCE($8, true), COALESCE($9, 2))`,
				code, *req.Name, req.BillingPeriod, req.PriceNGN, req.PriceUSD, req.PriceGBP,
				featuresJSON, req.IsActive, req.MaxStreams)
		}
		if err != nil && strings.Contains(err.Error(), "duplicate key") {
			httputil.Error(w, http.StatusConflict, "a tier with that code already exists")
			return
		}
	} else {
		var tag interface{ RowsAffected() int64 }
		var execErr error
		if rich {
			t, e := pool.Exec(ctx, `
				UPDATE subscription_plans SET
					name = COALESCE($2, name),
					billing_period = COALESCE($3, billing_period),
					price_ngn = COALESCE($4, price_ngn),
					price_usd = COALESCE($5, price_usd),
					price_gbp = COALESCE($6, price_gbp),
					features_json = CASE WHEN $7::boolean THEN $8 ELSE features_json END,
					is_active = COALESCE($9, is_active),
					max_streams = COALESCE($10, max_streams),
					description = COALESCE($11, description),
					is_popular = COALESCE($12, is_popular),
					trial_days = COALESCE($13, trial_days)
				WHERE code = $1`,
				code, req.Name, req.BillingPeriod, req.PriceNGN, req.PriceUSD, req.PriceGBP,
				req.Features != nil, featuresJSON, req.IsActive, req.MaxStreams,
				req.Description, req.IsPopular, req.TrialDays)
			tag, execErr = t, e
		} else {
			t, e := pool.Exec(ctx, `
				UPDATE subscription_plans SET
					name = COALESCE($2, name),
					billing_period = COALESCE($3, billing_period),
					price_ngn = COALESCE($4, price_ngn),
					price_usd = COALESCE($5, price_usd),
					price_gbp = COALESCE($6, price_gbp),
					features_json = CASE WHEN $7::boolean THEN $8 ELSE features_json END,
					is_active = COALESCE($9, is_active),
					max_streams = COALESCE($10, max_streams)
				WHERE code = $1`,
				code, req.Name, req.BillingPeriod, req.PriceNGN, req.PriceUSD, req.PriceGBP,
				req.Features != nil, featuresJSON, req.IsActive, req.MaxStreams)
			tag, execErr = t, e
		}
		err = execErr
		if err == nil && tag.RowsAffected() == 0 {
			httputil.Error(w, http.StatusNotFound, "subscription tier not found")
			return
		}
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	h.audit(ctx, "admin.write_subscription_plan", "subscription_plan", nil,
		map[string]interface{}{"code": code, "created": creating})
	plans, err := h.listPlans(ctx)
	if err != nil {
		httputil.Message(w, http.StatusOK, "subscription tier saved")
		return
	}
	for _, plan := range plans {
		if plan.Code == code {
			status := http.StatusOK
			if creating {
				status = http.StatusCreated
			}
			httputil.JSON(w, status, plan)
			return
		}
	}
	httputil.Message(w, http.StatusOK, "subscription tier saved")
}

// CreateSubscriptionPlan backs POST /admin/subscription-plans (Create Tier).
func (h *Handler) CreateSubscriptionPlan(w http.ResponseWriter, r *http.Request) {
	var req planRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if !validatePlan(w, req, true) {
		return
	}
	h.writePlan(w, r, *req.Code, req, true)
}

// UpdateSubscriptionPlan backs PATCH /admin/subscription-plans/{code}.
func (h *Handler) UpdateSubscriptionPlan(w http.ResponseWriter, r *http.Request) {
	var req planRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if !validatePlan(w, req, false) {
		return
	}
	h.writePlan(w, r, chi.URLParam(r, "code"), req, false)
}

// ---- Keyword filter -----------------------------------------------------

const (
	keywordsSettingKey = "moderation_keywords"
	autoHoldSettingKey = "keyword_auto_hold"
)

// NormalizeKeyword is the stored form: trimmed, lowercased, single-spaced.
func NormalizeKeyword(raw string) string {
	return strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(raw))), " ")
}

func (h *Handler) readKeywords(ctx context.Context) ([]string, bool) {
	keywords := []string{}
	autoHold := true
	if h.Settings == nil {
		return keywords, autoHold
	}
	all, err := h.Settings.GetAll(ctx)
	if err != nil {
		return keywords, autoHold
	}
	if raw, ok := all[keywordsSettingKey]; ok {
		_ = json.Unmarshal(raw, &keywords)
	}
	if raw, ok := all[autoHoldSettingKey]; ok {
		_ = json.Unmarshal(raw, &autoHold)
	}
	if keywords == nil {
		keywords = []string{}
	}
	return keywords, autoHold
}

func (h *Handler) writeKeywords(ctx context.Context, keywords []string, autoHold bool) error {
	if h.Settings == nil || h.Settings.pool == nil {
		return errors.New("admin: settings repository not configured")
	}
	actorID, _ := ctx.Value(middleware.ContextKeyUserID).(uuid.UUID)
	raw, err := json.Marshal(keywords)
	if err != nil {
		return err
	}
	return h.Settings.SetMany(ctx, map[string]json.RawMessage{
		keywordsSettingKey: raw,
		autoHoldSettingKey: json.RawMessage(map[bool]string{true: "true", false: "false"}[autoHold]),
	}, actorID)
}

// GetKeywords backs GET /admin/moderation/keywords.
func (h *Handler) GetKeywords(w http.ResponseWriter, r *http.Request) {
	keywords, autoHold := h.readKeywords(r.Context())
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"keywords": keywords, "auto_hold": autoHold,
	})
}

type keywordRequest struct {
	Keyword  string   `json:"keyword"`
	Keywords []string `json:"keywords"`
	AutoHold *bool    `json:"auto_hold"`
}

// AddKeyword backs POST /admin/moderation/keywords {keyword}.
func (h *Handler) AddKeyword(w http.ResponseWriter, r *http.Request) {
	var req keywordRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	keyword := NormalizeKeyword(req.Keyword)
	if keyword == "" || len(keyword) > 80 {
		httputil.Error(w, http.StatusBadRequest, "keyword must be 1-80 characters")
		return
	}
	ctx := r.Context()
	keywords, autoHold := h.readKeywords(ctx)
	for _, existing := range keywords {
		if existing == keyword {
			httputil.JSON(w, http.StatusOK, map[string]interface{}{
				"keywords": keywords, "auto_hold": autoHold,
			})
			return
		}
	}
	keywords = append(keywords, keyword)
	if err := h.writeKeywords(ctx, keywords, autoHold); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	h.audit(ctx, "admin.add_keyword", "platform_settings", nil,
		map[string]interface{}{"keyword": keyword})
	httputil.JSON(w, http.StatusCreated, map[string]interface{}{
		"keywords": keywords, "auto_hold": autoHold,
	})
}

// RemoveKeyword backs DELETE /admin/moderation/keywords/{keyword}.
func (h *Handler) RemoveKeyword(w http.ResponseWriter, r *http.Request) {
	keyword := NormalizeKeyword(chi.URLParam(r, "keyword"))
	ctx := r.Context()
	keywords, autoHold := h.readKeywords(ctx)
	kept := keywords[:0]
	removed := false
	for _, existing := range keywords {
		if existing == keyword {
			removed = true
			continue
		}
		kept = append(kept, existing)
	}
	if !removed {
		httputil.Error(w, http.StatusNotFound, "keyword not in the filter")
		return
	}
	if err := h.writeKeywords(ctx, kept, autoHold); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	h.audit(ctx, "admin.remove_keyword", "platform_settings", nil,
		map[string]interface{}{"keyword": keyword})
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"keywords": kept, "auto_hold": autoHold,
	})
}

// SetKeywords backs PUT /admin/moderation/keywords: replace the whole
// list and/or the auto-hold switch atomically.
func (h *Handler) SetKeywords(w http.ResponseWriter, r *http.Request) {
	var req keywordRequest
	if err := httputil.Decode(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	ctx := r.Context()
	keywords, autoHold := h.readKeywords(ctx)
	if req.Keywords != nil {
		seen := map[string]bool{}
		keywords = []string{}
		for _, raw := range req.Keywords {
			keyword := NormalizeKeyword(raw)
			if keyword == "" || len(keyword) > 80 || seen[keyword] {
				continue
			}
			seen[keyword] = true
			keywords = append(keywords, keyword)
		}
	}
	if req.AutoHold != nil {
		autoHold = *req.AutoHold
	}
	if err := h.writeKeywords(ctx, keywords, autoHold); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	h.audit(ctx, "admin.set_keywords", "platform_settings", nil,
		map[string]interface{}{"count": len(keywords), "auto_hold": autoHold})
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"keywords": keywords, "auto_hold": autoHold,
	})
}

// ---- User detail --------------------------------------------------------

// GetUser backs GET /admin/users/{id}: the Inspect view — account,
// wallet, passes, hosted events, subscription and creator profile.
func (h *Handler) GetUser(w http.ResponseWriter, r *http.Request) {
	pool, ok := h.requirePool(w)
	if !ok {
		return
	}
	id, ok := parseID(w, r, "user")
	if !ok {
		return
	}
	ctx := r.Context()
	var (
		fullName, handle, email, role, kyc string
		avatar, bio, location              *string
		wallet, passCount, eventCount      int
		emailVerified, suspended           bool
		studioType, stageName, category    *string
		verifiedBadge                      *bool
		createdAt                          time.Time
	)
	err := pool.QueryRow(ctx, `
		SELECT u.full_name, u.handle, u.email, u.role, u.avatar_url, u.bio,
			u.location, u.created_at,
			u.email_verified_at IS NOT NULL, u.suspended_at IS NOT NULL,
			COALESCE(w.balance, 0),
			(SELECT count(*) FROM event_passes ep WHERE ep.user_id = u.id),
			(SELECT count(*) FROM events e WHERE e.creator_id = u.id),
			COALESCE(cp.kyc_status, 'none'), cp.studio_type, cp.stage_name,
			cp.category, cp.verified_badge
		FROM users u
		LEFT JOIN coin_wallets w ON w.user_id = u.id
		LEFT JOIN creator_profiles cp ON cp.user_id = u.id
		WHERE u.id = $1`, id).Scan(
		&fullName, &handle, &email, &role, &avatar, &bio, &location, &createdAt,
		&emailVerified, &suspended, &wallet, &passCount, &eventCount,
		&kyc, &studioType, &stageName, &category, &verifiedBadge)
	if errors.Is(err, pgx.ErrNoRows) {
		httputil.Error(w, http.StatusNotFound, "user not found")
		return
	}
	if err != nil {
		// studio_type predates some databases; retry without it.
		err = pool.QueryRow(ctx, `
			SELECT u.full_name, u.handle, u.email, u.role, u.avatar_url, u.bio,
				u.location, u.created_at,
				u.email_verified_at IS NOT NULL, u.suspended_at IS NOT NULL,
				COALESCE(w.balance, 0),
				(SELECT count(*) FROM event_passes ep WHERE ep.user_id = u.id),
				(SELECT count(*) FROM events e WHERE e.creator_id = u.id),
				COALESCE(cp.kyc_status, 'none'), cp.stage_name, cp.category, cp.verified_badge
			FROM users u
			LEFT JOIN coin_wallets w ON w.user_id = u.id
			LEFT JOIN creator_profiles cp ON cp.user_id = u.id
			WHERE u.id = $1`, id).Scan(
			&fullName, &handle, &email, &role, &avatar, &bio, &location, &createdAt,
			&emailVerified, &suspended, &wallet, &passCount, &eventCount,
			&kyc, &stageName, &category, &verifiedBadge)
		if errors.Is(err, pgx.ErrNoRows) {
			httputil.Error(w, http.StatusNotFound, "user not found")
			return
		}
		if err != nil {
			httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
			return
		}
	}

	passes := []map[string]interface{}{}
	if rows, err := pool.Query(ctx, `
		SELECT e.title, e.status, ep.created_at
		FROM event_passes ep JOIN events e ON e.id = ep.event_id
		WHERE ep.user_id = $1 ORDER BY ep.created_at DESC LIMIT 10`, id); err == nil {
		for rows.Next() {
			var title, status string
			var boughtAt time.Time
			if rows.Scan(&title, &status, &boughtAt) == nil {
				passes = append(passes, map[string]interface{}{
					"event_title": title, "event_status": status, "created_at": boughtAt,
				})
			}
		}
		rows.Close()
	}

	var planCode, subStatus *string
	var periodEnd *time.Time
	_ = pool.QueryRow(ctx, `
		SELECT plan_code, status, current_period_end FROM subscriptions
		WHERE user_id = $1 ORDER BY current_period_end DESC LIMIT 1`, id).
		Scan(&planCode, &subStatus, &periodEnd)

	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"id": id, "full_name": fullName, "handle": handle, "email": email,
		"role": role, "avatar_url": avatar, "bio": bio, "location": location,
		"created_at": createdAt, "email_verified": emailVerified,
		"suspended": suspended, "wallet_balance": wallet,
		"pass_count": passCount, "event_count": eventCount,
		"kyc_status": kyc, "studio_type": studioType, "stage_name": stageName,
		"category": category, "verified_badge": verifiedBadge,
		"passes": passes,
		"subscription": map[string]interface{}{
			"plan_code": planCode, "status": subStatus, "current_period_end": periodEnd,
		},
	})
}

// ---- Stream diagnostics -------------------------------------------------

// StreamDiagnostics backs GET /admin/streams/{id}/diagnostics: room
// state from the database plus MediaMTX publisher/readers when the
// control API is configured. Health is only claimed from MediaMTX
// readiness; otherwise it is honestly "unknown".
func (h *Handler) StreamDiagnostics(w http.ResponseWriter, r *http.Request) {
	pool, ok := h.requirePool(w)
	if !ok {
		return
	}
	id, ok := parseID(w, r, "stream")
	if !ok {
		return
	}
	ctx := r.Context()
	var (
		title, category, audience, status, hostName, hostHandle string
		eventID                                                 *uuid.UUID
		eventTitle, venue                                       *string
		viewers, peakViewers                                    int
		likes                                                   int64
		startedAt, endedAt                                      *time.Time
		playbackURL                                             *string
	)
	err := pool.QueryRow(ctx, `
		SELECT lr.title, lr.category, lr.audience, lr.status, lr.event_id,
			e.title, e.venue, lr.viewer_count, lr.peak_viewer_count,
			lr.like_count, lr.started_at, lr.ended_at, lr.playback_hls_url,
			COALESCE(cp.stage_name, u.full_name), u.handle
		FROM live_rooms lr
		JOIN users u ON u.id = lr.creator_id
		LEFT JOIN creator_profiles cp ON cp.user_id = lr.creator_id
		LEFT JOIN events e ON e.id = lr.event_id
		WHERE lr.id = $1`, id).Scan(
		&title, &category, &audience, &status, &eventID, &eventTitle, &venue,
		&viewers, &peakViewers, &likes, &startedAt, &endedAt, &playbackURL,
		&hostName, &hostHandle)
	if errors.Is(err, pgx.ErrNoRows) {
		httputil.Error(w, http.StatusNotFound, "stream not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	kind := "creator"
	if eventID != nil {
		kind = "event"
	}
	health := "unknown"
	ingest := map[string]interface{}{"source": "database", "publisher_ready": nil, "readers": nil}
	if status != "live" {
		health = status
	} else if h.MediaMTX.APIConfigured() {
		if count, ready, err := h.MediaMTX.ViewerCount(ctx, id); err == nil {
			ingest = map[string]interface{}{
				"source": "mediamtx", "publisher_ready": ready, "readers": count,
			}
			if ready {
				health = "healthy"
			} else {
				health = "degraded"
			}
		}
	}
	var elapsed *int64
	if startedAt != nil {
		end := time.Now()
		if endedAt != nil {
			end = *endedAt
		}
		seconds := int64(end.Sub(*startedAt).Seconds())
		if seconds < 0 {
			seconds = 0
		}
		elapsed = &seconds
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"id": id, "title": title, "type": kind, "category": category,
		"audience": audience, "status": status, "health": health,
		"host_name": hostName, "host_handle": hostHandle,
		"event_id": eventID, "event_title": eventTitle, "venue": venue,
		"viewer_count": viewers, "peak_viewer_count": peakViewers,
		"like_count": likes, "started_at": startedAt, "ended_at": endedAt,
		"elapsed_sec": elapsed, "has_playback": playbackURL != nil && *playbackURL != "",
		"ingest": ingest,
	})
}
