package httputil

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
)

// JSON writes any value as a JSON response with the given status code.
func JSON(w http.ResponseWriter, status int, payload interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// Error writes a consistent error shape: {"error": "message"}.
// 5xx responses are logged so the terminal shows more than the
// access-log line; handlers with the real error should prefer
// ServerError, which logs the exact cause.
func Error(w http.ResponseWriter, status int, message string) {
	if status >= 500 {
		log.Printf("%d %s", status, message)
	}
	JSON(w, status, map[string]string{"error": message})
}

// ServerError logs the exact error with method and path, then
// answers the generic message — the client never sees internals,
// but the backend terminal shows e.g.
// "500 GET /api/v1/home: scan error ...".
func ServerError(w http.ResponseWriter, r *http.Request, err error) {
	log.Printf("500 %s %s: %v", r.Method, r.URL.Path, err)
	JSON(w, http.StatusInternalServerError, map[string]string{"error": "something went wrong, please try again"})
}

// ErrorCode writes {"error": "message", "code": "SOME_CODE"} — use this for
// the specific error codes the frontend spec expects (SESSION_EXPIRED,
// NO_PASS, INSUFFICIENT_COINS, CREATOR_REQUIRED, STREAM_LOCKED, etc.)
// rather than a bare message the frontend would have to pattern-match on.
func ErrorCode(w http.ResponseWriter, status int, code, message string) {
	JSON(w, status, map[string]string{"error": message, "code": code})
}

// ErrorCodeWithAction is ErrorCode plus an action_url, e.g. CREATOR_REQUIRED
// pointing the frontend at "/studio/apply".
func ErrorCodeWithAction(w http.ResponseWriter, status int, code, message, actionURL string) {
	JSON(w, status, map[string]string{"error": message, "code": code, "action_url": actionURL})
}

// Message writes a consistent success shape: {"message": "..."}.
func Message(w http.ResponseWriter, status int, message string) {
	JSON(w, status, map[string]string{"message": message})
}

// Decode parses the request body into dst, returning a 400-friendly error
// if the JSON is malformed. Strict: unknown fields are rejected and so
// is anything after the first JSON value, so a body cannot smuggle a
// second object past a handler that only reads the first.
func Decode(r *http.Request, dst interface{}) error {
	defer r.Body.Close()
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	return rejectTrailing(decoder)
}

// DecodeLenient is Decode without DisallowUnknownFields, for studio/FE
// form endpoints where the client may send extra fields the API ignores
// rather than rejecting the whole request. Trailing data is still
// rejected.
func DecodeLenient(r *http.Request, dst interface{}) error {
	defer r.Body.Close()
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	return rejectTrailing(decoder)
}

func rejectTrailing(decoder *json.Decoder) error {
	var extra interface{}
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("httputil: unexpected data after JSON body")
		}
		return err
	}
	return nil
}
