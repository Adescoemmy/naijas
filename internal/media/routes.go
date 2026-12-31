package media

import (
	"github.com/go-chi/chi/v5"

	appmw "naija-stream-auth/internal/middleware"
	"naija-stream-auth/internal/token"
)

func RegisterRoutes(r chi.Router, h *Handler, jwtManager *token.JWTManager) {
	// Public browsing (see discovery routes). OptionalAuth: guests
	// browse everything; signed-in callers additionally get personal
	// recommendations on /music and liked=true on track detail.
	r.With(appmw.OptionalAuth(jwtManager)).Get("/music", h.ListMusic)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/music/trending", h.TrendingTracks)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/music/new-releases", h.NewReleaseTracks)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/music/latest-albums", h.LatestAlbums)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/music/genres", h.ListGenres)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/music/genres/{genre}", h.GenreDetail)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/music/artists", h.ListArtists)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/music/playlists", h.ListPublicPlaylists)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/music/search", h.MusicSearch)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/music/recommendations", h.Recommendations)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/tracks", h.ListTracks)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/tracks/{id}", h.TrackDetail)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/tracks/{id}/related", h.RelatedTracks)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/albums", h.ListAlbums)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/videos", h.ListVideos)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/videos/{id}", h.VideoDetail)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/albums/{id}", h.AlbumDetail)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/playlists", h.ListPublicPlaylists)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/playlists/{id}", h.PlaylistDetail)

	// Signed file playback. OptionalAuth: public/unlisted assets play
	// for guests, subscribers-only assets check the subscription (and
	// the owner may preview drafts) inside the handler. The signed
	// URL points straight at R2/S3, so the browser's Range requests
	// (seeking) are served by storage, never proxied through here.
	r.With(appmw.OptionalAuth(jwtManager)).Get("/media/tracks/{id}/playback", h.TrackPlayback)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/media/videos/{id}/playback", h.VideoPlayback)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/videos/{id}/playback", h.VideoPlayback)
	r.With(appmw.OptionalAuth(jwtManager)).Get("/media/{id}/playback", h.Playback)
	r.With(appmw.RequireAuth(jwtManager)).Post("/tracks/{id}/play", h.PlayTrack)
	r.With(appmw.RequireAuth(jwtManager)).Post("/media/tracks/{id}/play", h.PlayTrack)
	r.With(appmw.RequireAuth(jwtManager)).Post("/media/videos/{id}/play", h.PlayVideo)

	r.Group(func(r chi.Router) {
		r.Use(appmw.RequireAuth(jwtManager))
		// Liked songs (saved_tracks, same state as /me/saved).
		r.Post("/tracks/{id}/like", h.LikeTrack)
		r.Delete("/tracks/{id}/like", h.UnlikeTrack)
		// Video/replay likes (saved_tracks, count on detail/list)
		// and the strict signed download.
		r.Post("/videos/{id}/like", h.LikeVideo)
		r.Delete("/videos/{id}/like", h.UnlikeVideo)
		r.Post("/media/videos/{id}/like", h.LikeVideo)
		r.Delete("/media/videos/{id}/like", h.UnlikeVideo)
		r.Post("/media/{id}/like", h.LikeMedia)
		r.Delete("/media/{id}/like", h.UnlikeMedia)
		r.Post("/videos/{id}/download", h.DownloadVideo)
		r.Post("/media/videos/{id}/download", h.DownloadVideo)
		r.Post("/media/{id}/download", h.DownloadVideo)
		r.Get("/me/liked-songs", h.LikedSongs)
		r.Get("/me/recently-played", h.RecentlyPlayed)
		r.Get("/me/playlists", h.MyPlaylists)
		r.Post("/playlists", h.CreatePlaylist)
		r.Patch("/playlists/{id}", h.UpdatePlaylist)
		r.Delete("/playlists/{id}", h.DeletePlaylist)
		r.Patch("/playlists/{id}/tracks", h.SetPlaylistTracks)
		r.Put("/media/{id}/progress", h.UpdateProgress)
		r.Get("/me/library", h.Library)
		r.Get("/me/saved", h.ListSaved)
		r.Post("/me/saved/{id}", h.ToggleSaved)
		r.Get("/me/history", h.ListHistory)
		r.Delete("/me/history", h.ClearHistory)
		r.Delete("/me/history/{id}", h.DeleteHistoryItem)
		r.Post("/downloads/license", h.IssueDownloadLicense)
	})
}
