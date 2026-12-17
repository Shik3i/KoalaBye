package api

import (
	"database/sql"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/koalastuff/koalabye/internal/apitoken"
	"github.com/koalastuff/koalabye/internal/auth"
	"github.com/koalastuff/koalabye/internal/db"
	"github.com/koalastuff/koalabye/internal/web"
)

const (
	// tokenRateLimit is the number of requests a single key may make per minute.
	tokenRateLimit = 120
	// failureRateLimit is the number of failed authentications allowed per client IP per minute.
	failureRateLimit = 10
	rateWindow       = time.Minute
	// lastUsedInterval bounds how often last_used_at is written per key.
	lastUsedInterval = time.Hour
)

// Authenticator validates bearer API keys for the /api/v1 group. It never
// reads cookies, runs outside the session/CSRF middleware, and resolves the
// owning user (including instance roles) fresh from the database per request.
type Authenticator struct {
	queries        *db.Querier
	tokenLimiter   *web.RateLimiter
	failureLimiter *web.RateLimiter
	trustedProxies []netip.Prefix

	touchMu     sync.Mutex
	lastTouched map[string]time.Time
	lastSweep   time.Time
	now         func() time.Time
}

func NewAuthenticator(queries *db.Querier, trustedProxies []netip.Prefix) *Authenticator {
	return &Authenticator{
		queries:        queries,
		tokenLimiter:   web.NewRateLimiter(tokenRateLimit, rateWindow),
		failureLimiter: web.NewRateLimiter(failureRateLimit, rateWindow),
		trustedProxies: trustedProxies,
		lastTouched:    make(map[string]time.Time),
		now:            time.Now,
	}
}

// shouldTouch reports whether last_used_at for the key identified by publicID
// is due for a write, recording the decision so requests inside the interval
// skip SQLite entirely.
func (a *Authenticator) shouldTouch(publicID string, now time.Time) bool {
	a.touchMu.Lock()
	defer a.touchMu.Unlock()
	if now.Sub(a.lastSweep) >= lastUsedInterval {
		a.lastSweep = now
		for key, seen := range a.lastTouched {
			if now.Sub(seen) >= lastUsedInterval {
				delete(a.lastTouched, key)
			}
		}
	}
	if last, ok := a.lastTouched[publicID]; ok && now.Sub(last) < lastUsedInterval {
		return false
	}
	a.lastTouched[publicID] = now
	return true
}

// forgetTouch drops a recorded touch so a failed last_used_at write is retried
// on the next request.
func (a *Authenticator) forgetTouch(publicID string) {
	a.touchMu.Lock()
	delete(a.lastTouched, publicID)
	a.touchMu.Unlock()
}

// RequireAPIKey authenticates "Authorization: Bearer <key>" and stores the
// owning user with auth.WithUser so existing permission helpers work unchanged.
func (a *Authenticator) RequireAPIKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		presented, ok := bearerToken(r.Header.Get("Authorization"))
		if !ok || !apitoken.WellFormed(presented) {
			a.reject(w, r)
			return
		}
		// Once a client IP exhausted its failure budget, answer 429 before any
		// token hashing or database lookup so failed attempts cannot generate
		// unbounded backend work.
		if a.failureLimiter.Blocked(web.ClientIP(r, a.trustedProxies)) {
			writeRateLimited(w)
			return
		}
		token, user, err := a.queries.GetAPITokenByHash(r.Context(), apitoken.Hash(presented))
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				a.reject(w, r)
				return
			}
			writeError(w, http.StatusInternalServerError, codeInternal, messageInternal)
			return
		}
		now := a.now().UTC()
		if token.RevokedAt.Valid || user.DisabledAt.Valid || tokenExpired(token.ExpiresAt, now) {
			a.reject(w, r)
			return
		}
		if !a.tokenLimiter.Allow(token.PublicID) {
			writeRateLimited(w)
			return
		}
		if a.shouldTouch(token.PublicID, now) {
			if err := a.queries.TouchAPITokenLastUsed(r.Context(), token.ID, now.Format(time.RFC3339Nano)); err != nil {
				// Forget the attempt so the next request retries the write
				// instead of suppressing it for a full interval.
				a.forgetTouch(token.PublicID)
			}
		}
		next.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), user)))
	})
}

// reject records a failed authentication attempt for the client IP and returns
// a single generic 401 (or 429 once the failure budget is exhausted).
func (a *Authenticator) reject(w http.ResponseWriter, r *http.Request) {
	if !a.failureLimiter.Allow(web.ClientIP(r, a.trustedProxies)) {
		writeRateLimited(w)
		return
	}
	writeUnauthorized(w)
}

func bearerToken(header string) (string, bool) {
	parts := strings.Fields(header)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", false
	}
	return parts[1], true
}

// tokenExpired treats an unparsable expiry as expired (deny by default).
func tokenExpired(expiresAt sql.NullString, now time.Time) bool {
	if !expiresAt.Valid {
		return false
	}
	expires, err := time.Parse(time.RFC3339Nano, expiresAt.String)
	if err != nil {
		return true
	}
	return !now.Before(expires)
}
