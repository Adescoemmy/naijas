package event

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"naija-stream-auth/internal/httputil"
	"naija-stream-auth/internal/middleware"
)

// ErrMigration008: event_reactions/event_shares arrive with
// migrations/008_journey2.sql. Handlers answer 501 MIGRATION_REQUIRED
// until it runs; the event detail degrades to zeroed reaction state.
var ErrMigration008 = errors.New("event: migrations/008_journey2.sql has not been run yet")

func migration008Err(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "42703") {
		return ErrMigration008
	}
	return err
}

// ReactionStateFor reads one viewer's like/dislike/share/bookmark
// state plus the totals. viewerID nil (guest) reads totals only.
func (r *Repository) ReactionStateFor(ctx context.Context, eventID uuid.UUID, viewerID *uuid.UUID) (*ReactionState, error) {
	st := &ReactionState{EventID: eventID}
	err := r.pool.QueryRow(ctx, `
		SELECT
			COALESCE((SELECT reaction FROM event_reactions
				WHERE event_id = $1 AND user_id = $2), ''),
			(SELECT COUNT(*) FROM event_reactions WHERE event_id = $1 AND reaction = 'like'),
			(SELECT COUNT(*) FROM event_reactions WHERE event_id = $1 AND reaction = 'dislike'),
			COALESCE((SELECT share_count FROM events WHERE id = $1), 0),
			($2::uuid IS NOT NULL AND EXISTS (
				SELECT 1 FROM event_shares WHERE event_id = $1 AND user_id = $2)),
			($2::uuid IS NOT NULL AND EXISTS (
				SELECT 1 FROM user_bookmarks
				WHERE target_type = 'event' AND target_id = $1 AND user_id = $2))`,
		eventID, viewerID).Scan(&st.Reaction, &st.LikeCount, &st.DislikeCount,
		&st.ShareCount, &st.Shared, &st.Bookmarked)
	if err != nil {
		return nil, migration008Err(err)
	}
	st.Liked = st.Reaction == "like"
	st.Disliked = st.Reaction == "dislike"
	return st, nil
}

// SetReaction applies one reaction action for a viewer and returns
// the new state. action is like|dislike|share|bookmark; active nil
// toggles, non-nil sets exactly that state. Like and dislike are
// mutually exclusive (one row, flipped in place). Share/bookmark are
// recorded per user, so share_count only moves on a real change.
func (r *Repository) SetReaction(ctx context.Context, eventID, userID uuid.UUID, action string, active *bool) (*ReactionState, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	want := func(current bool) bool {
		if active != nil {
			return *active
		}
		return !current
	}

	switch action {
	case "like", "dislike":
		var current string
		err := tx.QueryRow(ctx, `
			SELECT COALESCE((SELECT reaction FROM event_reactions
				WHERE event_id = $1 AND user_id = $2), '')`,
			eventID, userID).Scan(&current)
		if err != nil {
			return nil, migration008Err(err)
		}
		if want(current == action) {
			_, err = tx.Exec(ctx, `
				INSERT INTO event_reactions (user_id, event_id, reaction)
				VALUES ($1, $2, $3)
				ON CONFLICT (user_id, event_id)
				DO UPDATE SET reaction = EXCLUDED.reaction, updated_at = now()`,
				userID, eventID, action)
		} else {
			// Turning this reaction off only clears it when it is the
			// current one; "unlike" must not erase a dislike.
			_, err = tx.Exec(ctx, `
				DELETE FROM event_reactions
				WHERE user_id = $1 AND event_id = $2 AND reaction = $3`,
				userID, eventID, action)
		}
		if err != nil {
			return nil, migration008Err(err)
		}
	case "share":
		var shared bool
		err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM event_shares WHERE event_id = $1 AND user_id = $2)`,
			eventID, userID).Scan(&shared)
		if err != nil {
			return nil, migration008Err(err)
		}
		if want(shared) && !shared {
			if _, err := tx.Exec(ctx, `
				INSERT INTO event_shares (user_id, event_id) VALUES ($1, $2)
				ON CONFLICT DO NOTHING`, userID, eventID); err != nil {
				return nil, migration008Err(err)
			}
			if _, err := tx.Exec(ctx, `
				UPDATE events SET share_count = share_count + 1 WHERE id = $1`,
				eventID); err != nil {
				return nil, migration008Err(err)
			}
		} else if !want(shared) && shared {
			if _, err := tx.Exec(ctx, `
				DELETE FROM event_shares WHERE user_id = $1 AND event_id = $2`,
				userID, eventID); err != nil {
				return nil, migration008Err(err)
			}
			if _, err := tx.Exec(ctx, `
				UPDATE events SET share_count = GREATEST(share_count - 1, 0) WHERE id = $1`,
				eventID); err != nil {
				return nil, migration008Err(err)
			}
		}
	case "bookmark":
		var bookmarked bool
		err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM user_bookmarks
				WHERE target_type = 'event' AND target_id = $1 AND user_id = $2)`,
			eventID, userID).Scan(&bookmarked)
		if err != nil {
			return nil, migration008Err(err)
		}
		if want(bookmarked) {
			_, err = tx.Exec(ctx, `
				INSERT INTO user_bookmarks (user_id, target_type, target_id)
				VALUES ($1, 'event', $2) ON CONFLICT DO NOTHING`, userID, eventID)
		} else {
			_, err = tx.Exec(ctx, `
				DELETE FROM user_bookmarks
				WHERE user_id = $1 AND target_type = 'event' AND target_id = $2`,
				userID, eventID)
		}
		if err != nil {
			return nil, migration008Err(err)
		}
	default:
		return nil, errors.New("event: unknown reaction action")
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, migration008Err(err)
	}
	return r.ReactionStateFor(ctx, eventID, &userID)
}

// ---------- HTTP handlers ----------

func viewerIDPtr(r *http.Request) *uuid.UUID {
	if id, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID); ok {
		return &id
	}
	return nil
}

func writeReactionError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrMigration008) {
		httputil.ErrorCode(w, http.StatusNotImplemented, "MIGRATION_REQUIRED",
			"event reactions need migrations/008_journey2.sql to be run on the database first")
		return
	}
	httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
}

// resolveEvent reads the {id}/{slug} path param (either spelling) and
// loads the event, writing the 404 itself.
func (h *Handler) resolveEvent(w http.ResponseWriter, r *http.Request) *Event {
	ref := chi.URLParam(r, "id")
	if ref == "" {
		ref = chi.URLParam(r, "slug")
	}
	e, err := h.Events.FindByIDOrSlug(r.Context(), ref)
	if err != nil {
		httputil.Error(w, http.StatusNotFound, "event not found")
		return nil
	}
	return e
}

// GetReactions backs GET /events/{slug}/reactions (OptionalAuth):
// totals for everyone, the caller's own state when signed in.
func (h *Handler) GetReactions(w http.ResponseWriter, r *http.Request) {
	e := h.resolveEvent(w, r)
	if e == nil {
		return
	}
	st, err := h.Events.ReactionStateFor(r.Context(), e.ID, viewerIDPtr(r))
	if err != nil {
		writeReactionError(w, err)
		return
	}
	httputil.JSON(w, http.StatusOK, st)
}

type reactionRequest struct {
	Reaction string `json:"reaction"` // like | dislike | share | bookmark
	Action   string `json:"action"`   // alias of reaction
	Active   *bool  `json:"active"`   // omitted = toggle
}

// PostReaction backs POST /events/{id}/reactions
// {reaction:"like"|"dislike"|"share"|"bookmark", active?:bool}.
// Without active it toggles; with active it sets that exact state.
func (h *Handler) PostReaction(w http.ResponseWriter, r *http.Request) {
	var req reactionRequest
	if err := httputil.DecodeLenient(r, &req); err != nil {
		httputil.Error(w, http.StatusBadRequest, "invalid request body")
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Reaction))
	if action == "" {
		action = strings.ToLower(strings.TrimSpace(req.Action))
	}
	h.applyReaction(w, r, action, req.Active)
}

// SetReactionAction backs the convenience spellings
// POST|DELETE /events/{id}/like|dislike|share|bookmark:
// POST sets the state on (idempotent), DELETE sets it off.
func (h *Handler) SetReactionAction(action string, active bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.applyReaction(w, r, action, &active)
	}
}

func (h *Handler) applyReaction(w http.ResponseWriter, r *http.Request, action string, active *bool) {
	switch action {
	case "like", "dislike", "share", "bookmark":
	default:
		httputil.Error(w, http.StatusBadRequest, "reaction must be like, dislike, share or bookmark")
		return
	}
	userID, ok := r.Context().Value(middleware.ContextKeyUserID).(uuid.UUID)
	if !ok {
		httputil.Error(w, http.StatusUnauthorized, "authentication required")
		return
	}
	e := h.resolveEvent(w, r)
	if e == nil {
		return
	}
	st, err := h.Events.SetReaction(r.Context(), e.ID, userID, action, active)
	if err != nil {
		writeReactionError(w, err)
		return
	}
	httputil.JSON(w, http.StatusOK, st)
}

// Entitlement backs GET /events/{slug}/entitlement (OptionalAuth):
// the has_pass/entitled check on its own, by event id or slug, so a
// screen can gate its CTA without loading the whole detail. Guests
// get has_pass=false (entitled only for a free event).
func (h *Handler) Entitlement(w http.ResponseWriter, r *http.Request) {
	e := h.resolveEvent(w, r)
	if e == nil {
		return
	}
	extras, err := h.Events.DetailExtras(r.Context(), e.ID, viewerIDPtr(r))
	if err != nil {
		httputil.Error(w, http.StatusInternalServerError, "something went wrong, please try again")
		return
	}
	httputil.JSON(w, http.StatusOK, map[string]interface{}{
		"event_id":   e.ID,
		"slug":       e.Slug,
		"status":     e.Status,
		"starts_at":  e.StartsAt,
		"ends_at":    e.EndsAt,
		"room_id":    extras.RoomID,
		"has_pass":   extras.HasPass,
		"entitled":   extras.Entitled,
		"is_free":    extras.IsFree,
		"joined":     extras.Joined,
		"waitlisted": extras.Joined,
		"bookmarked": extras.Bookmarked,
	})
}
