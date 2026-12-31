package auth

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/store"
)

// Identity is the authenticated caller attached to the request context.
type Identity struct {
	Kind       string // "session" | "apikey"
	UserID     int64
	Username   string
	Role       string
	APIKeyID   int64
	APIKeyName string
	SessionID  string
	Email      string
	AuthSource string
	Bootstrap  bool
}

type ctxKey struct{}

// IdentitySlot lets an outer middleware (request logging) observe the
// identity resolved by Middleware.
type IdentitySlot struct{ Identity *Identity }

type slotKey struct{}

// WithIdentitySlot stores a slot in the context before auth runs.
func WithIdentitySlot(ctx context.Context, slot *IdentitySlot) context.Context {
	return context.WithValue(ctx, slotKey{}, slot)
}

// WithIdentity attaches an identity to a context.
func WithIdentity(ctx context.Context, id *Identity) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

// FromContext returns the identity attached by Middleware, or nil.
func FromContext(ctx context.Context) *Identity {
	if v, ok := ctx.Value(ctxKey{}).(*Identity); ok {
		return v
	}
	return nil
}

var (
	ErrUnauthorized = errors.New("unauthorized")
	ErrForbidden    = errors.New("forbidden")
)

// Authenticator resolves identities from API keys and session cookies.
type Authenticator struct {
	DB  *store.DB
	Cfg *config.Settings
	// Now overrides time.Now for tests.
	Now func() time.Time
}

func (a *Authenticator) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Authenticator) nowStr() string { return a.now().UTC().Format(store.TimeFormat) }

// CookieName returns the configured session cookie name.
func (a *Authenticator) CookieName() string {
	if a.Cfg != nil && a.Cfg.Auth.CookieName != "" {
		return a.Cfg.Auth.CookieName
	}
	return "librarry_session"
}

// CookieSecure reports the configured Secure cookie flag.
func (a *Authenticator) CookieSecure() bool {
	return a.Cfg != nil && a.Cfg.Auth.CookieSecure
}

// SessionTTL returns the configured session lifetime.
func (a *Authenticator) SessionTTL() time.Duration {
	if a.Cfg != nil && a.Cfg.Auth.SessionTTL > 0 {
		return a.Cfg.Auth.SessionTTL
	}
	return 720 * time.Hour
}

// BootstrapKey returns the configured bootstrap admin key.
func (a *Authenticator) BootstrapKey() string {
	if a.Cfg == nil {
		return ""
	}
	return a.Cfg.API.APIKey
}

// PresentAPIKey extracts a key from x-api-key or Authorization: Bearer.
func PresentAPIKey(r *http.Request) string {
	if k := strings.TrimSpace(r.Header.Get("x-api-key")); k != "" {
		return k
	}
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authz) > 7 && strings.EqualFold(authz[:7], "Bearer ") {
		return strings.TrimSpace(authz[7:])
	}
	return ""
}

// Authenticate resolves the request identity, or ErrUnauthorized.
func (a *Authenticator) Authenticate(r *http.Request) (*Identity, error) {
	ctx := r.Context()
	if key := PresentAPIKey(r); key != "" {
		return a.authenticateKey(ctx, key)
	}
	if c, err := r.Cookie(a.CookieName()); err == nil && c.Value != "" {
		return a.authenticateSession(ctx, c.Value)
	}
	return nil, ErrUnauthorized
}

func (a *Authenticator) authenticateKey(ctx context.Context, key string) (*Identity, error) {
	if boot := a.BootstrapKey(); boot != "" && ConstantTimeEqual(key, boot) {
		return &Identity{Kind: "apikey", Role: "admin", Username: "apikey:bootstrap", Bootstrap: true}, nil
	}
	row, err := a.DB.APIKeyByHash(ctx, SHA256Hex(key))
	if err != nil {
		return nil, ErrUnauthorized
	}
	if !row.Enabled {
		return nil, ErrUnauthorized
	}
	if row.ExpiresAt != nil && *row.ExpiresAt != "" && *row.ExpiresAt <= a.nowStr() {
		return nil, ErrUnauthorized
	}
	// Update last_used_at at most once per minute.
	now := a.now()
	if row.LastUsedAt == nil {
		_ = a.DB.TouchAPIKeyLastUsed(ctx, row.ID, a.nowStr())
	} else if t, perr := time.Parse(store.TimeFormat, *row.LastUsedAt); perr != nil || now.Sub(t) >= time.Minute {
		_ = a.DB.TouchAPIKeyLastUsed(ctx, row.ID, a.nowStr())
	}
	return &Identity{
		Kind:       "apikey",
		APIKeyID:   row.ID,
		APIKeyName: row.Name,
		Username:   "apikey:" + row.Name,
		Role:       row.Role,
		AuthSource: "apikey",
	}, nil
}

func (a *Authenticator) authenticateSession(ctx context.Context, token string) (*Identity, error) {
	hash := SHA256Hex(token)
	sess, err := a.DB.SessionByTokenHash(ctx, hash)
	if err != nil {
		return nil, ErrUnauthorized
	}
	now := a.nowStr()
	if sess.RevokedAt != nil {
		return nil, ErrUnauthorized
	}
	if sess.ExpiresAt <= now {
		_ = a.DB.DeleteSessionByHash(ctx, hash)
		return nil, ErrUnauthorized
	}
	user, err := a.DB.GetUser(ctx, sess.UserID)
	if err != nil || user.Disabled {
		return nil, ErrUnauthorized
	}
	_ = a.DB.TouchSession(ctx, sess.ID)
	return &Identity{
		Kind:       "session",
		UserID:     user.ID,
		Username:   user.Username,
		Role:       user.Role,
		SessionID:  sess.ID,
		Email:      user.Email,
		AuthSource: user.AuthSource,
	}, nil
}

// Middleware requires a valid identity and attaches it to the context.
func (a *Authenticator) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := a.Authenticate(r)
		if err != nil {
			// The API package installs an error handler; it emits the envelope.
			writeUnauthorized(w, r)
			return
		}
		if slot, ok := r.Context().Value(slotKey{}).(*IdentitySlot); ok {
			slot.Identity = id
		}
		next.ServeHTTP(w, r.WithContext(WithIdentity(r.Context(), id)))
	})
}

// RequireAdmin rejects non-admin identities with ErrForbidden.
func RequireAdmin(id *Identity) error {
	if id == nil {
		return ErrUnauthorized
	}
	if id.Role != "admin" {
		return ErrForbidden
	}
	return nil
}

// ClientIP extracts the source IP from a request.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil {
		return host
	}
	return r.RemoteAddr
}

// RetryAfterHeader formats the Retry-After value.
func RetryAfterHeader(seconds int) string { return strconv.Itoa(seconds) }

// writeUnauthorized is replaced by the api package via RegisterUnauthorizedWriter.
var unauthorizedWriter func(w http.ResponseWriter, r *http.Request)

// RegisterUnauthorizedWriter lets the api package supply the JSON error envelope.
func RegisterUnauthorizedWriter(fn func(http.ResponseWriter, *http.Request)) {
	unauthorizedWriter = fn
}

func writeUnauthorized(w http.ResponseWriter, r *http.Request) {
	if unauthorizedWriter != nil {
		unauthorizedWriter(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":"authentication required","status":401}}`))
}
