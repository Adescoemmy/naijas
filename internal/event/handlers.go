package event

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/upload"
)

type Handler struct {
	Events *Repository
	// Uploads verifies poster attaches: poster_url/poster_object_key
	// must be the creator's own uploaded image (kind=poster via
	// POST /creator/uploads/presign+confirm); the object key is
	// stored. Nil/unconfigured: poster changes answer 501.
	Uploads *upload.Service
}

// posterField resolves a create/patch poster reference to the stored
// value (verified object key), honouring the echo-current no-op.
func (h *Handler) posterField(r *http.Request, creatorID uuid.UUID, ref, current *string) (*string, error) {
	if ref == nil {
		return nil, nil
	}
	if h.Uploads == nil {
		return nil, &upload.ValidationError{Code: "STORAGE_NOT_CONFIGURED",
			Message: "uploads are not configured yet — storage credentials are missing"}
	}
	return h.Uploads.ImageField(r.Context(), creatorID, ref, current)
}

// ---------- Public endpoints ----------

// List returns upcoming/live events ordered by waitlist_count (home ranking).
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	limit := 20
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 && parsed <= 100 {
			limit = parsed
		}
	}

	events, err := h.Events.ListUpcoming(r.Context(), limit)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	summaries := make([]EventSummary, 0, len(events))
	for i := range events {
		summaries = append(summaries, events[i].ToSummary())
	}
	httputil.JSON(w, http.StatusOK, summaries)
}

// Detail returns one event plus its ticket tiers, looked up by slug (a
// UUID works too). OptionalAuth: signed-in callers also get joined /
// has_pass; everyone gets room_id, host identity and waitlist_count.
func (h *Handler) Detail(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "slug")
	ctx := r.Context()

	e, err := h.Events.FindBySlug(ctx, slug)
	if err != nil {
		if id, parseErr := uuid.Parse(slug); parseErr == nil {
			e, err = h.Events.FindByID(ctx, id)
		}
	}
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "event not found")
		return
	}
	h.Events.HostFor(ctx, e)

	tiers, err := h.Events.ListTiersForEvent(ctx, e.ID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if tiers == nil {
		tiers = []TicketTier{}
	}
	for i := range tiers {
		if tiers[i].Perks == nil {
			tiers[i].Perks = []string{}
		}
	}

	var viewerID *uuid.UUID
	if id, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID); ok {
		viewerID = &id
	}
	extras, err := h.Events.DetailExtras(ctx, e.ID, viewerID)
	if err != nil {
		extras = &DetailExtras{}
	}

	httputil.JSON(w, http.StatusOK, EventDetail{
		EventSummary:    e.ToSummary(),
		TrailerURL:      e.TrailerURL,
		ReplayExpiresAt: e.ReplayExpiresAt,
		RoomID:          extras.RoomID,
		Joined:          extras.Joined,
		HasPass:         extras.HasPass,
		Tiers:           tiers,
	})
}

// ListReplays backs GET /replays: a bare array of ended events whose
// replay is still watchable.
func (h *Handler) ListReplays(w http.ResponseWriter, r *http.Request) {
	replays, err := h.Events.ListReplays(r.Context(), 50)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if replays == nil {
		replays = []ReplayView{}
	}
	httputil.JSON(w, http.StatusOK, replays)
}

// MyEvents returns the events the caller holds a pass for (GET /me/events).
func (h *Handler) MyEvents(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	events, err := h.Events.ListForUser(r.Context(), userID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	summaries := make([]EventSummary, 0, len(events))
	for i := range events {
		summaries = append(summaries, events[i].ToSummary())
	}
	httputil.JSON(w, http.StatusOK, summaries)
}

// ---------- Waitlist (any logged-in viewer) ----------

func (h *Handler) JoinWaitlist(w http.ResponseWriter, r *http.Request) {
	eventID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid event id")
		return
	}
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if err := h.Events.JoinWaitlist(r.Context(), eventID, userID); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.Message(w, http.StatusOK, "added to waitlist")
}

func (h *Handler) LeaveWaitlist(w http.ResponseWriter, r *http.Request) {
	eventID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid event id")
		return
	}
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if err := h.Events.LeaveWaitlist(r.Context(), eventID, userID); err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.Message(w, http.StatusOK, "removed from waitlist")
}

// ---------- Creator-only endpoints (mount behind RequireAuth + RequireRole) ----------

type createEventRequest struct {
	Slug            string     `json:"slug"` // optional; generated from the title when omitted
	Title           string     `json:"title"`
	Category        string     `json:"category"`
	Description     *string    `json:"description"`
	Venue           *string    `json:"venue"`
	PosterURL       *string    `json:"poster_url"`
	PosterObjectKey *string    `json:"poster_object_key"`
	TrailerURL      *string    `json:"trailer_url"`
	StartsAt        *time.Time `json:"starts_at"`
	Status          string     `json:"status"` // draft (default) or scheduled
}

// Create lets a creator create an event from the studio form, including
// starts_at, venue and poster_url. Slug is generated when not supplied.
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	var req createEventRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if strings.TrimSpace(req.Title) == "" {
		httputil.Error(w, http.StatusBadRequest, "title is required")
		return
	}
	if req.Category == "" {
		req.Category = "general"
	}
	if req.Status != "" && req.Status != StatusDraft && req.Status != StatusScheduled {
		httputil.Error(w, http.StatusBadRequest, "status must be draft or scheduled")
		return
	}
	if req.Slug == "" {
		req.Slug = slugify(req.Title) + "-" + uuid.NewString()[:8]
	}

	creatorID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	posterRef := req.PosterURL
	if req.PosterObjectKey != nil {
		posterRef = req.PosterObjectKey
	}
	poster, err := h.posterField(r, creatorID, posterRef, nil)
	if err != nil {
		upload.WriteError(w, err)
		return
	}
	req.PosterURL = poster

	e, err := h.Events.CreateFull(r.Context(), creatorID, req.Slug, req.Title, req.Category, req.Status,
		req.Description, req.Venue, req.PosterURL, req.TrailerURL, req.StartsAt)
	if err != nil {
		httputil.Error(w, http.StatusConflict, "an event with that slug may already exist")
		return
	}
	h.Events.HostFor(r.Context(), e)
	httputil.JSON(w, http.StatusCreated, e.ToSummary())
}

// slugify lowercases and dashes a title for use in a generated slug.
func slugify(title string) string {
	var b strings.Builder
	lastDash := false
	for _, c := range strings.ToLower(strings.TrimSpace(title)) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			b.WriteRune(c)
			lastDash = false
		case !lastDash && b.Len() > 0:
			b.WriteByte('-')
			lastDash = true
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		return "event"
	}
	if len(s) > 60 {
		s = strings.Trim(s[:60], "-")
	}
	return s
}

// ListOwn backs GET /creator/events: the creator's own events, bare array.
func (h *Handler) ListOwn(w http.ResponseWriter, r *http.Request) {
	creatorID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	events, err := h.Events.ListByCreator(r.Context(), creatorID, 100)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	summaries := make([]EventSummary, 0, len(events))
	for i := range events {
		summaries = append(summaries, events[i].ToSummary())
	}
	httputil.JSON(w, http.StatusOK, summaries)
}

type patchEventRequest struct {
	Title           *string    `json:"title"`
	Description     *string    `json:"description"`
	Category        *string    `json:"category"`
	Venue           *string    `json:"venue"`
	PosterURL       *string    `json:"poster_url"`
	PosterObjectKey *string    `json:"poster_object_key"`
	TrailerURL      *string    `json:"trailer_url"`
	Status          *string    `json:"status"`
	StartsAt        *time.Time `json:"starts_at"`
	EndsAt          *time.Time `json:"ends_at"`
	AllowGifts      *bool      `json:"allow_gifts"`
	IsFeatured      *bool      `json:"is_featured"`
}

var validEventStatuses = map[string]bool{
	StatusDraft: true, StatusScheduled: true, StatusStartingSoon: true,
	StatusLive: true, StatusEnded: true, StatusReplayAvailable: true,
	StatusArchived: true, StatusTerminated: true,
}

// PatchOwn backs PATCH /creator/events/{id} (owner only).
func (h *Handler) PatchOwn(w http.ResponseWriter, r *http.Request) {
	eventID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid event id")
		return
	}
	var req patchEventRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Status != nil && !validEventStatuses[*req.Status] {
		httputil.Error(w, http.StatusBadRequest, "invalid status")
		return
	}
	creatorID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	posterRef := req.PosterURL
	if req.PosterObjectKey != nil {
		posterRef = req.PosterObjectKey
	}
	if posterRef != nil {
		// Current poster (resolved) lets an echoed display URL pass
		// as a no-op instead of failing the own-upload check.
		var current *string
		if existing, err := h.Events.FindByID(r.Context(), eventID); err == nil &&
			existing.CreatorID == creatorID {
			current = existing.PosterURL
		}
		poster, err := h.posterField(r, creatorID, posterRef, current)
		if err != nil {
			upload.WriteError(w, err)
			return
		}
		req.PosterURL = poster
	}
	e, err := h.Events.UpdateOwned(r.Context(), creatorID, eventID, EventPatch{
		Title: req.Title, Description: req.Description, Category: req.Category,
		Venue: req.Venue, PosterURL: req.PosterURL, TrailerURL: req.TrailerURL,
		Status: req.Status, StartsAt: req.StartsAt, EndsAt: req.EndsAt,
		AllowGifts: req.AllowGifts, IsFeatured: req.IsFeatured,
	})
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "event not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, e.ToSummary())
}

// DeleteOwn backs DELETE /creator/events/{id} (owner only). An event with
// sold passes cannot be deleted (FK) — that returns 409, archive instead.
func (h *Handler) DeleteOwn(w http.ResponseWriter, r *http.Request) {
	eventID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid event id")
		return
	}
	creatorID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	err = h.Events.DeleteOwned(r.Context(), creatorID, eventID)
	if errors.Is(err, ErrNotFound) {
		httputil.Error(w, http.StatusNotFound, "event not found")
		return
	}
	if err != nil {
		httputil.Error(w, http.StatusConflict, "this event cannot be deleted (it may have sold passes) — archive it instead")
		return
	}
	httputil.Message(w, http.StatusOK, "event deleted")
}

type addTierRequest struct {
	Name      string `json:"name"`
	PriceNGN  int    `json:"price_ngn"`
	PriceUSD  int    `json:"price_usd"`
	PriceGBP  int    `json:"price_gbp"`
	SortOrder int    `json:"sort_order"`
}

// AddTier lets a creator add a ticket tier to one of their own events.
func (h *Handler) AddTier(w http.ResponseWriter, r *http.Request) {
	eventIDRaw := chi.URLParam(r, "id")
	eventID, err := uuid.Parse(eventIDRaw)
	if err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid event id")
		return
	}

	var req addTierRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Name == "" || req.PriceNGN < 0 || req.PriceUSD < 0 || req.PriceGBP < 0 {
		httputil.Error(w, http.StatusBadRequest, "name is required and prices cannot be negative")
		return
	}

	e, err := h.Events.FindByID(r.Context(), eventID)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "event not found")
		return
	}

	creatorID, _ := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if e.CreatorID != creatorID {
		httputil.Error(w, http.StatusForbidden, "you do not own this event")
		return
	}

	tierID, err := h.Events.AddTier(r.Context(), eventID, req.Name, req.PriceNGN, req.PriceUSD, req.PriceGBP, req.SortOrder)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}

	httputil.JSON(w, http.StatusCreated, map[string]string{"id": tierID.String()})
}
