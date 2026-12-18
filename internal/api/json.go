package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
)

// Stable machine-readable error codes for every /api/v1 response.
const (
	codeUnauthorized   = "unauthorized"
	codeForbidden      = "forbidden"
	codeNotFound       = "not_found"
	codeInvalidRequest = "invalid_request"
	codeRateLimited    = "rate_limited"
	codeInternal       = "internal"
)

// Error messages are deliberately generic so failed authentication never
// reveals whether a token exists, was revoked, or belongs to a disabled user.
const (
	messageUnauthorized   = "Authentication required."
	messageForbidden      = "You do not have permission to access this resource."
	messageNotFound       = "Not found."
	messageInvalidRequest = "The request is invalid."
	messageRateLimited    = "Too many requests. Try again later."
	messageInternal       = "An internal error occurred."
)

type errorEnvelope struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Recoverer converts handler panics into the JSON error envelope instead of
// chi's plain-text 500 so API clients always receive JSON.
func Recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			recovered := recover()
			if recovered == nil {
				return
			}
			if recovered == http.ErrAbortHandler {
				panic(recovered)
			}
			slog.Error("api handler panic", "panic", fmt.Sprint(recovered), "stack", string(debug.Stack()))
			writeError(w, http.StatusInternalServerError, codeInternal, messageInternal)
		}()
		next.ServeHTTP(w, r)
	})
}

// writeJSON writes a JSON response with the API headers every endpoint shares.
func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if payload == nil {
		return
	}
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		slog.Error("encode api response", "error", err)
	}
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorEnvelope{Error: errorDetail{Code: code, Message: message}})
}

func writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	writeError(w, http.StatusUnauthorized, codeUnauthorized, messageUnauthorized)
}

func writeRateLimited(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "60")
	writeError(w, http.StatusTooManyRequests, codeRateLimited, messageRateLimited)
}
