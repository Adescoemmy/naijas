package upload

import (
	"github.com/go-chi/chi/v5"

	appmw "naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/token"
)

// RegisterRoutes mounts the creator upload endpoints behind the same
// RequireAuth + RequireCreator gate as the rest of Creator Studio:
// presign (validate + PUT URL), confirm (HEAD-verify the landed
// object) and file delete for unregistered uploads. Registered as
// full paths (not a /creator Route group) so they can't clash with
// creator.RegisterRoutes' own /creator group. creatorRepo is the
// middleware.CreatorChecker interface (satisfied by creator.Repository)
// so this package doesn't import creator.
func RegisterRoutes(r chi.Router, h *Handler, jwtManager *token.JWTManager, creatorRepo appmw.CreatorChecker) {
	r.With(appmw.RequireAuth(jwtManager), appmw.RequireCreator(creatorRepo)).
		Post("/creator/uploads/presign", h.Presign)
	r.With(appmw.RequireAuth(jwtManager), appmw.RequireCreator(creatorRepo)).
		Post("/creator/uploads/confirm", h.Confirm)
	r.With(appmw.RequireAuth(jwtManager), appmw.RequireCreator(creatorRepo)).
		Delete("/creator/uploads", h.DeleteFile)

	// Generic image uploads for any signed-in user (avatar, banner,
	// playlist cover): same presign/confirm/delete, image kinds
	// only. The object key still lands under the caller's own
	// uploads/<user-id>/ prefix, so attach checks work identically.
	imageHandler := &Handler{Service: h.Service, PresignTTL: h.PresignTTL, ImageOnly: true}
	r.With(appmw.RequireAuth(jwtManager)).Post("/uploads/presign", imageHandler.Presign)
	r.With(appmw.RequireAuth(jwtManager)).Post("/uploads/confirm", imageHandler.Confirm)
	r.With(appmw.RequireAuth(jwtManager)).Delete("/uploads", imageHandler.DeleteFile)
}
