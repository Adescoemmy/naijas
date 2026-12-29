package upload

import (
	"path"
	"strings"
)

// Upload kinds. A presign is always for one kind, and the kind decides
// which content types are allowed and how big the file may be — a
// poster presign can never be used to park a 2 GiB video, and a music
// presign can never accept an image.
const (
	KindAudio  = "audio"  // music track file
	KindVideo  = "video"  // on-demand video file
	KindPoster = "poster" // cover art / poster image
)

// Default per-kind size caps. Config can lower (or raise) them via
// STORAGE_MAX_AUDIO_BYTES / STORAGE_MAX_VIDEO_BYTES /
// STORAGE_MAX_POSTER_BYTES; see internal/config.
const (
	DefaultMaxAudioBytes  int64 = 200 << 20 // 200 MiB
	DefaultMaxVideoBytes  int64 = 2 << 30   // 2 GiB
	DefaultMaxPosterBytes int64 = 20 << 20  // 20 MiB
)

// allowedTypes maps kind -> content-type -> accepted file extensions.
// An allowlist (not "anything audio/*") so creators can't park
// executables or archives in the bucket, and the extension must agree
// with the declared type so "track.mp3" can't arrive as video/mp4.
var allowedTypes = map[string]map[string][]string{
	KindAudio: {
		"audio/mpeg":   {".mp3"},
		"audio/wav":    {".wav"},
		"audio/x-wav":  {".wav"},
		"audio/mp4":    {".m4a", ".mp4"},
		"audio/aac":    {".aac", ".m4a"},
		"audio/ogg":    {".ogg", ".oga", ".opus"},
		"audio/flac":   {".flac"},
		"audio/x-flac": {".flac"},
	},
	KindVideo: {
		"video/mp4":        {".mp4", ".m4v"},
		"video/quicktime":  {".mov"},
		"video/webm":       {".webm"},
		"video/x-matroska": {".mkv"},
	},
	KindPoster: {
		"image/jpeg": {".jpg", ".jpeg"},
		"image/png":  {".png"},
		"image/webp": {".webp"},
		"image/gif":  {".gif"},
	},
}

// NormalizeKind maps studio wording onto a kind. "" means "infer from
// the content type" and is valid input to ValidatePresign.
func NormalizeKind(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "", true
	case "audio", "music", "track", "song":
		return KindAudio, true
	case "video", "vod":
		return KindVideo, true
	case "poster", "cover", "image", "artwork", "thumbnail":
		return KindPoster, true
	}
	return "", false
}

// KindForContentType infers the kind from an allowed content type.
func KindForContentType(contentType string) (string, bool) {
	contentType = normalizeContentType(contentType)
	for kind, types := range allowedTypes {
		if _, ok := types[contentType]; ok {
			return kind, true
		}
	}
	return "", false
}

func normalizeContentType(raw string) string {
	// Browsers send bare types for files, but strip parameters anyway
	// ("audio/mpeg; codecs=...") so comparisons stay exact.
	ct := strings.ToLower(strings.TrimSpace(raw))
	if i := strings.Index(ct, ";"); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	return ct
}

// Limits carries the per-kind caps (zero = default for that kind).
type Limits struct {
	AudioBytes  int64
	VideoBytes  int64
	PosterBytes int64
}

func (l Limits) capFor(kind string) int64 {
	switch kind {
	case KindAudio:
		if l.AudioBytes > 0 {
			return l.AudioBytes
		}
		return DefaultMaxAudioBytes
	case KindVideo:
		if l.VideoBytes > 0 {
			return l.VideoBytes
		}
		return DefaultMaxVideoBytes
	case KindPoster:
		if l.PosterBytes > 0 {
			return l.PosterBytes
		}
		return DefaultMaxPosterBytes
	}
	return 0
}

// ValidationError is a client-facing presign/confirm rejection with a
// stable machine code the frontend can branch on.
type ValidationError struct {
	Code     string
	Message  string
	TooLarge bool
}

func (e *ValidationError) Error() string { return e.Message }

// ValidateDeclared checks a presign request: kind, content type,
// filename extension and declared size must all agree. It returns the
// resolved kind and the cap that applied.
func (l Limits) ValidateDeclared(kind, filename, contentType string, sizeBytes int64) (string, int64, error) {
	kind, ok := NormalizeKind(kind)
	if !ok {
		return "", 0, &ValidationError{Code: "INVALID_KIND", Message: "kind must be audio, video or poster"}
	}
	contentType = normalizeContentType(contentType)
	inferred, ok := KindForContentType(contentType)
	if !ok {
		return "", 0, &ValidationError{Code: "UNSUPPORTED_FILE_TYPE",
			Message: "content_type must be an allowed audio, video or image type"}
	}
	if kind == "" {
		kind = inferred
	} else if kind != inferred {
		return "", 0, &ValidationError{Code: "KIND_TYPE_MISMATCH",
			Message: "file type does not match the selected content kind"}
	}

	ext := strings.ToLower(path.Ext(strings.ReplaceAll(filename, "\\", "/")))
	exts := allowedTypes[kind][contentType]
	extOK := false
	for _, allowed := range exts {
		if ext == allowed {
			extOK = true
			break
		}
	}
	if !extOK {
		return "", 0, &ValidationError{Code: "EXTENSION_MISMATCH",
			Message: "file extension does not match its content type"}
	}

	limit := l.capFor(kind)
	if sizeBytes <= 0 {
		return "", 0, &ValidationError{Code: "INVALID_SIZE", Message: "size_bytes must be positive"}
	}
	if sizeBytes > limit {
		return "", 0, &ValidationError{Code: "FILE_TOO_LARGE", TooLarge: true,
			Message: "file exceeds the size limit for its type"}
	}
	return kind, limit, nil
}

// ValidateActual checks what HEAD reported after the PUT: the real
// size must fit the kind cap and the stored type must still be an
// allowed type for the kind (and equal the declared type when known).
// This is the enforcement a presigned PUT cannot do on its own.
func (l Limits) ValidateActual(kind, declaredType, actualType string, actualSize int64) error {
	if actualSize <= 0 {
		return &ValidationError{Code: "UPLOAD_EMPTY", Message: "uploaded file is empty"}
	}
	if actualSize > l.capFor(kind) {
		return &ValidationError{Code: "FILE_TOO_LARGE", TooLarge: true,
			Message: "uploaded file exceeds the size limit for its type"}
	}
	actualType = normalizeContentType(actualType)
	if _, ok := allowedTypes[kind][actualType]; !ok {
		return &ValidationError{Code: "UNSUPPORTED_FILE_TYPE",
			Message: "uploaded file type is not allowed for this content kind"}
	}
	if declaredType != "" && normalizeContentType(declaredType) != actualType {
		return &ValidationError{Code: "TYPE_MISMATCH",
			Message: "uploaded file type does not match the presigned type"}
	}
	return nil
}

// MediaTypeForKind maps an upload kind onto media_assets.media_type
// ("" for posters, which are artwork, not catalog assets).
func MediaTypeForKind(kind string) string {
	switch kind {
	case KindAudio:
		return "track"
	case KindVideo:
		return "video"
	}
	return ""
}

// KindForMediaType is the reverse mapping for content registration.
func KindForMediaType(mediaType string) string {
	switch mediaType {
	case "track":
		return KindAudio
	case "video", "replay":
		return KindVideo
	}
	return ""
}
