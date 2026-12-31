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

// parseRangeTime accepts RFC3339 or a bare YYYY-MM-DD date (UTC).
func parseRangeTime(raw string) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return &t, nil
	}
	t, err := time.Parse("2006-01-02", raw)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// listFilterFromQuery reads ?limit&sort&status&from&to shared by the
// list and calendar endpoints. A bare-date `to` is inclusive (the
// whole day), so it becomes the next midnight as an exclusive bound.
func listFilterFromQuery(r *http.Request, defaultLimit int) (ListFilter, string) {
	q := r.URL.Query()
	f := ListFilter{Limit: defaultLimit, Sort: q.Get("sort")}
	if f.Sort != "" && f.Sort != "waitlist_desc" && f.Sort != "starts_asc" {
		return f, "sort must be waitlist_desc or starts_asc"
	}
	if raw := q.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			return f, "invalid limit"
		}
		f.Limit = parsed
	}
	if raw := q.Get("status"); raw != "" {
		for _, st := range strings.Split(raw, ",") {
			st = strings.TrimSpace(st)
			if !validEventStatuses[st] || st == StatusDraft {
				return f, "invalid status"
			}
			f.Statuses = append(f.Statuses, st)
		}
	}
	var err error
	if f.From, err = parseRangeTime(q.Get("from")); err != nil {
		return f, "from must be RFC3339 or YYYY-MM-DD"
	}
	if f.To, err = parseRangeTime(q.Get("to")); err != nil {
		return f, "to must be RFC3339 or YYYY-MM-DD"
	}
	if f.To != nil && len(strings.TrimSpace(q.Get("to"))) == 10 {
		next := f.To.AddDate(0, 0, 1)
		f.To = &next
	}
	if f.From != nil && f.To != nil && !f.To.After(*f.From) {
		return f, "to must be after from"
	}
	return f, ""
}

func writeSummaries(w http.ResponseWriter, events []Event) {
	summaries := make([]EventSummary, 0, len(events))
	for i := range events {
		summaries = append(summaries, events[i].ToSummary())
	}
	httputil.JSON(w, http.StatusOK, summaries)
}

// List returns upcoming/live events ordered by waitlist_count (home
// ranking). ?sort=starts_asc, ?status=scheduled,live, ?from=&to=
// (RFC3339 or YYYY-MM-DD) and ?limit= narrow it. Signed-in callers
// get joined/has_pass/bookmarked on every row.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	f, msg := listFilterFromQuery(r, 20)
	if msg != "" {
		httputil.Error(w, http.StatusBadRequest, msg)
		return
	}
	events, err := h.Events.ListEvents(r.Context(), viewerIDPtr(r), f)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	writeSummaries(w, events)
}

// Calendar backs GET /events/calendar?from=&to=: every public event
// starting in the range (scheduled through replay_available, so a
// month view can show past days too), starts_at ascending, each row
// carrying starts_at/ends_at/status/venue/poster/trailer_url plus
// the caller's joined/has_pass/bookmarked. Without from/to it
// defaults to this month through the next two months (UTC).
func (h *Handler) Calendar(w http.ResponseWriter, r *http.Request) {
	f, msg := listFilterFromQuery(r, 200)
	if msg != "" {
		httputil.Error(w, http.StatusBadRequest, msg)
		return
	}
	if len(f.Statuses) == 0 {
		f.Statuses = []string{StatusScheduled, StatusStartingSoon, StatusLive,
			StatusEnded, StatusReplayAvailable}
	}
	f.Sort = "starts_asc"
	now := time.Now().UTC()
	if f.From == nil {
		from := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
		f.From = &from
	}
	if f.To == nil {
		to := f.From.AddDate(0, 3, 0)
		f.To = &to
	}
	events, err := h.Events.ListEvents(r.Context(), viewerIDPtr(r), f)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	writeSummaries(w, events)
}

// Detail returns one event plus its ticket tiers, looked up by slug (a
// UUID works too). OptionalAuth: signed-in callers also get joined /
// has_pass / entitled / bookmarked and their reaction state; everyone
// gets room_id, host identity, waitlist_count, share_count and
// trailer_url (null when there is no trailer).
func (h *Handler) Detail(w http.ResponseWriter, r *http.Request) {
	e := h.resolveEvent(w, r)
	if e == nil {
		return
	}
	ctx := r.Context()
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

	viewerID := viewerIDPtr(r)
	extras, err := h.Events.DetailExtras(ctx, e.ID, viewerID)
	if err != nil {
		extras = &DetailExtras{}
	}
	e.Joined = extras.Joined
	e.HasPass = extras.HasPass
	e.Bookmarked = extras.Bookmarked

	// Reaction state degrades to zeros before migration 008 runs;
	// the detail itself must keep working.
	reactions, err := h.Events.ReactionStateFor(ctx, e.ID, viewerID)
	if err != nil {
		reactions = &ReactionState{EventID: e.ID}
	} else {
		e.ShareCount = int(reactions.ShareCount)
		e.Bookmarked = reactions.Bookmarked
	}

	httputil.JSON(w, http.StatusOK, EventDetail{
		EventSummary:    e.ToSummary(),
		ReplayExpiresAt: e.ReplayExpiresAt,
		RoomID:          extras.RoomID,
		Entitled:        extras.Entitled,
		IsFree:          extras.IsFree,
		Reaction:        reactions.Reaction,
		Liked:           reactions.Liked,
		Disliked:        reactions.Disliked,
		Shared:          reactions.Shared,
		LikeCount:       reactions.LikeCount,
		DislikeCount:    reactions.DislikeCount,
		Tiers:           tiers,
	})
}

// ListReplays backs GET /replays: a bare array of ended events whose
// replay is still watchable.
func (h *Handler) ListReplays(w http.ResponseWriter, r *http.Request) {
	replays, err := h.Events.ListReplays(r.Context(), viewerIDPtr(r), 50)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	if replays == nil {
		replays = []ReplayView{}
	}
	// Replay like state rides on the event reactions; zeros before
	// migration 008.
	for i := range replays {
		if st, err := h.Events.ReactionStateFor(r.Context(), replays[i].ID, viewerIDPtr(r)); err == nil {
			replays[i].Reaction = st.Reaction
			replays[i].Liked = st.Liked
			replays[i].Disliked = st.Disliked
			replays[i].Shared = st.Shared
			replays[i].LikeCount = st.LikeCount
			replays[i].DislikeCount = st.DislikeCount
			replays[i].ShareCount = int(st.ShareCount)
			replays[i].Bookmarked = st.Bookmarked
		}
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

// MyWaitlist backs GET /me/waitlist: bare array of the caller's
// waitlisted events (joined=true), for the My Events waitlist split.
func (h *Handler) MyWaitlist(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	events, err := h.Events.ListWaitlistedForUser(r.Context(), userID)
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	writeSummaries(w, events)
}

// ---------- Waitlist (any logged-in viewer) ----------

// JoinWaitlist/LeaveWaitlist accept the event id or slug and answer
// the new state: {event_id, joined, waitlisted, waitlist_count}.
func (h *Handler) JoinWaitlist(w http.ResponseWriter, r *http.Request) {
	h.setWaitlist(w, r, true)
}

func (h *Handler) LeaveWaitlist(w http.ResponseWriter, r *http.Request) {
	h.setWaitlist(w, r, false)
}

func (h *Handler) setWaitlist(w http.ResponseWriter, r *http.Request, join bool) {
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	e := h.resolveEvent(w, r)
	if e == nil {
		return
	}
	var count int
	var err error
	if join {
		count, err = h.Events.JoinWaitlist(r.Context(), e.ID, userID)
	} else {
		count, err = h.Events.LeaveWaitlist(r.Context(), e.ID, userID)
	}
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"event_id":       e.ID,
		"joined":         join,
		"waitlisted":     join,
		"waitlist_count": count,
	})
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
	Status          string     `json:"status"`            // draft (default) or scheduled
	LaunchMode      string     `json:"launch_mode"`       // schedule or live
	ClientRequestID string     `json:"client_request_id"` // idempotency key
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
	if req.LaunchMode != "" && req.LaunchMode != "schedule" && req.LaunchMode != "live" {
		httputil.Error(w, http.StatusBadRequest, "launch_mode must be schedule or live")
		return
	}
	// Launching immediately schedules the event for now; the room
	// itself goes live from Go Live Setup.
	if req.Status == "" && req.LaunchMode == "live" {
		req.Status = StatusScheduled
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

	e, existing, err := h.Events.CreateStudioIdempotent(r.Context(), creatorID, req.Slug, req.Title, req.Category, req.Status,
		req.LaunchMode, strings.TrimSpace(req.ClientRequestID),
		req.Description, req.Venue, req.PosterURL, req.TrailerURL, req.StartsAt)
	if err != nil {
		httputil.Error(w, http.StatusConflict, "an event with that slug may already exist")
		return
	}
	h.Events.HostFor(r.Context(), e)
	status := http.StatusCreated
	if existing {
		status = http.StatusOK
	}
	httputil.JSON(w, status, e.ToSummary())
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
	ids := make([]uuid.UUID, len(events))
	for i := range events {
		ids[i] = events[i].ID
	}
	roomIDs := h.Events.RoomIDsByEvent(r.Context(), ids)
	summaries := make([]EventSummary, 0, len(events))
	for i := range events {
		summary := events[i].ToSummary()
		if roomID, ok := roomIDs[events[i].ID]; ok {
			summary.RoomID = &roomID
		}
		summaries = append(summaries, summary)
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
