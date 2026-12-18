// Package apitokens serves the account UI for personal API keys: listing,
// creating (with the plaintext key shown exactly once), and revoking. These
// routes live inside the session + CSRF protected group.
package apitokens

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/koalastuff/koalabye/internal/apitoken"
	"github.com/koalastuff/koalabye/internal/audit"
	"github.com/koalastuff/koalabye/internal/auth"
	"github.com/koalastuff/koalabye/internal/config"
	"github.com/koalastuff/koalabye/internal/db"
	"github.com/koalastuff/koalabye/internal/ids"
	"github.com/koalastuff/koalabye/internal/web"
	"github.com/koalastuff/koalabye/templates"
)

const (
	maxTokenNameLength = 100
	defaultExpiryDays  = 365
	// maxActiveTokensPerUser bounds non-revoked keys per account so the table
	// and the account page stay small and predictable.
	maxActiveTokensPerUser = 20
)

type Handler struct {
	cfg   config.Config
	q     *db.Querier
	csrf  *auth.CSRF
	audit *audit.Logger
}

func New(cfg config.Config, queries *db.Querier, csrf *auth.CSRF, auditLogger *audit.Logger) *Handler {
	return &Handler{cfg: cfg, q: queries, csrf: csrf, audit: auditLogger}
}

func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	h.render(w, r, http.StatusOK, "", "")
}

func (h *Handler) render(w http.ResponseWriter, r *http.Request, status int, rawToken, errorKey string) {
	user, _ := auth.UserFromContext(r.Context())
	tokens, err := h.q.ListAPITokensByUser(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "could not load API keys", http.StatusInternalServerError)
		return
	}
	// The create response carries a plaintext credential once; never let a
	// browser or intermediary cache this page.
	w.Header().Set("Cache-Control", "no-store")
	web.Render(w, r, status, templates.AccountTokens(h.cfg.InstanceName, user, tokens, time.Now().UTC(), rawToken, errorKey))
}

// Create generates a new key. The plaintext key is rendered exactly once in
// the POST response; it is never stored, flashed, cookie-set, logged, or
// redirected anywhere.
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	if r.ParseForm() != nil || h.csrf.Validate(r) != nil {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" || len([]rune(name)) > maxTokenNameLength {
		h.render(w, r, http.StatusUnprocessableEntity, "", "tokens.error.name")
		return
	}
	activeKeys, err := h.q.CountActiveAPITokens(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "could not create API key", http.StatusInternalServerError)
		return
	}
	if activeKeys >= maxActiveTokensPerUser {
		h.render(w, r, http.StatusUnprocessableEntity, "", "tokens.error.limit")
		return
	}
	plaintext, err := apitoken.Generate()
	if err != nil {
		http.Error(w, "could not create API key", http.StatusInternalServerError)
		return
	}
	publicID, err := ids.New("tok")
	if err != nil {
		http.Error(w, "could not create API key", http.StatusInternalServerError)
		return
	}
	now := time.Now().UTC()
	expiryDays := expiryDays(r.FormValue("expires_in"))
	expiresAt := ""
	if expiryDays > 0 {
		expiresAt = now.AddDate(0, 0, expiryDays).Format(time.RFC3339Nano)
	}
	if _, err := h.q.CreateAPIToken(r.Context(), db.CreateAPITokenInput{
		PublicID: publicID, UserID: user.ID, Name: name,
		TokenHash: apitoken.Hash(plaintext), TokenPrefix: apitoken.DisplayPrefix(plaintext),
		CreatedAt: now.Format(time.RFC3339Nano), ExpiresAt: expiresAt,
	}); err != nil {
		http.Error(w, "could not create API key", http.StatusInternalServerError)
		return
	}
	h.audit.RecordWithMetadata(r.Context(), user.ID, "api_token.created", "api_token", publicID, tokenMetadata(name, expiresAt))
	h.render(w, r, http.StatusOK, plaintext, "")
}

// Revoke revokes one of the signed-in user's own keys. Keys owned by another
// user are indistinguishable from unknown keys and return 404.
func (h *Handler) Revoke(w http.ResponseWriter, r *http.Request) {
	user, _ := auth.UserFromContext(r.Context())
	if r.ParseForm() != nil || h.csrf.Validate(r) != nil {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	publicID := chi.URLParam(r, "tokenPublicID")
	token, newlyRevoked, err := h.q.RevokeAPIToken(r.Context(), user.ID, publicID)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "could not revoke API key", http.StatusInternalServerError)
		return
	}
	if newlyRevoked {
		expiresAt := ""
		if token.ExpiresAt.Valid {
			expiresAt = token.ExpiresAt.String
		}
		h.audit.RecordWithMetadata(r.Context(), user.ID, "api_token.revoked", "api_token", publicID, tokenMetadata(token.Name, expiresAt))
	}
	http.Redirect(w, r, "/app/account/tokens", http.StatusSeeOther)
}

// expiryDays maps the expires_in selection to days; 0 means "never". Unknown
// values fall back to the documented 365-day default.
func expiryDays(value string) int {
	switch value {
	case "30":
		return 30
	case "90":
		return 90
	case "365":
		return defaultExpiryDays
	case "never":
		return 0
	default:
		return defaultExpiryDays
	}
}

// tokenMetadata contains only the key name and expiry, never the key or hash.
func tokenMetadata(name, expiresAt string) map[string]any {
	if expiresAt == "" {
		return map[string]any{"name": name, "expires_at": nil}
	}
	return map[string]any{"name": name, "expires_at": expiresAt}
}
