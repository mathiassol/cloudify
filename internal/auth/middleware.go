package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
)

// SessionCookie is the browser session cookie name.
const SessionCookie = "cfy_session"

// CSRFHeader must be present on cookie-authenticated mutating requests.
const CSRFHeader = "X-Cloudify"

// replicationGrace is how long a freshly minted session is trusted on a node
// that has not yet received the session document.
const replicationGrace = 60 * time.Second

// restrictedAllowed lists API paths usable before mandatory 2FA enrolment.
var restrictedAllowed = []string{
	"/api/v1/auth/me", "/api/v1/auth/logout", "/api/v1/auth/totp/", "/api/v1/auth/passkeys",
}

// Authenticate implements core.Authenticator.
func (m *Module) Authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := m.resolve(w, r)
		if err != nil {
			api.Fail(w, err)
			return
		}
		if p != nil {
			if p.Restricted && !allowedRestricted(r.URL.Path) {
				api.Fail(w, api.E(http.StatusForbidden, "enroll_2fa_required", "set up two-factor authentication to continue"))
				return
			}
			r = r.WithContext(authz.With(r.Context(), p))
		}
		next.ServeHTTP(w, r)
	})
}

func allowedRestricted(path string) bool {
	if !strings.HasPrefix(path, "/api/") {
		return true // console assets
	}
	for _, a := range restrictedAllowed {
		if strings.HasPrefix(path, a) {
			return true
		}
	}
	// Signing in again with a provider (it replaces the restricted session).
	if rest, ok := strings.CutPrefix(path, "/api/v1/auth/sso/"); ok {
		return strings.HasSuffix(rest, "/start") || strings.HasSuffix(rest, "/callback")
	}
	return false
}

func (m *Module) resolve(w http.ResponseWriter, r *http.Request) (*authz.Principal, error) {
	if tok := api.Bearer(r); tok != "" {
		return m.resolvePAT(tok)
	}
	if tok := r.URL.Query().Get("access_token"); tok != "" && isWebSocket(r) {
		// Browsers cannot set headers on WebSocket upgrades; CLI may pass the PAT here.
		return m.resolvePAT(tok)
	}
	c, err := r.Cookie(SessionCookie)
	if err != nil || c.Value == "" {
		return nil, nil
	}
	t, err := m.verify("s", c.Value)
	if err != nil {
		m.clearCookie(w, r)
		return nil, nil
	}
	sess, sok, _ := m.sessions.Get(t.Subject)
	switch {
	case sok && (sess.Revoked || m.now().After(sess.ExpiresAt)):
		m.clearCookie(w, r)
		return nil, nil
	case !sok && m.now().Sub(time.Unix(t.Issued, 0)) > replicationGrace:
		m.clearCookie(w, r)
		return nil, nil
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions && !isWebSocket(r) {
		if r.Header.Get(CSRFHeader) == "" {
			return nil, api.E(http.StatusForbidden, "csrf", "missing %s header", CSRFHeader)
		}
	}
	u, ok, _ := m.users.Get(t.UserID)
	if !ok || u.Disabled {
		return nil, nil
	}
	if sok {
		m.touchSession(sess)
	}
	p := m.principalFor(&u)
	p.SessionID = t.Subject
	if ssoSession(t) {
		// The identity provider checked the second factor.
		p.Restricted = false
	}
	return p, nil
}

func isWebSocket(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

// PATPrefix prefixes personal access tokens.
const PATPrefix = "cfy_pat_"

func (m *Module) resolvePAT(tok string) (*authz.Principal, error) {
	if !strings.HasPrefix(tok, PATPrefix) {
		return nil, api.ErrUnauthorized
	}
	rest := tok[len(PATPrefix):]
	i := strings.IndexByte(rest, '_')
	if i <= 0 {
		return nil, api.ErrUnauthorized
	}
	id, secret := rest[:i], rest[i+1:]
	pat, ok, _ := m.pats.Get(id)
	if !ok || pat.Revoked || subtle.ConstantTimeCompare([]byte(pat.Hash), []byte(sha(secret))) != 1 {
		return nil, api.ErrUnauthorized
	}
	if pat.ExpiresAt != nil && m.now().After(*pat.ExpiresAt) {
		return nil, api.E(http.StatusUnauthorized, "token_expired", "access token expired")
	}
	u, ok, _ := m.users.Get(pat.UserID)
	if !ok || u.Disabled {
		return nil, api.ErrUnauthorized
	}
	p := m.principalFor(&u)
	p.TokenID = pat.ID
	p.Restricted = false // tokens can only be created by fully enrolled sessions
	if len(pat.Grants) > 0 {
		// Token restriction: intersect by keeping token grants the user holds.
		var gs []authz.Grant
		for _, g := range pat.Grants {
			if p.Can(g.Action, g.Resource) {
				gs = append(gs, g)
			}
		}
		p.Grants, p.Owner = gs, false
	}
	if m.now().Sub(pat.LastUsedAt) > 5*time.Minute {
		_ = m.pats.Patch(pat.ID, map[string]any{"lastUsedAt": m.now().UTC()})
	}
	return p, nil
}

// touchSession updates lastSeen at most every 5 minutes to limit churn.
func (m *Module) touchSession(s Session) {
	m.lastSeenMu.Lock()
	last := m.lastSeen[s.ID]
	if m.now().Sub(last) < 5*time.Minute {
		m.lastSeenMu.Unlock()
		return
	}
	m.lastSeen[s.ID] = m.now()
	m.lastSeenMu.Unlock()
	if m.now().Sub(s.LastSeenAt) > 5*time.Minute {
		_ = m.sessions.Patch(s.ID, map[string]any{"lastSeenAt": m.now().UTC()})
	}
}

func (m *Module) setCookie(w http.ResponseWriter, r *http.Request, value string, exp time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookie, Value: value, Path: "/", Expires: exp,
		HttpOnly: true, Secure: m.secure(r), SameSite: http.SameSiteStrictMode,
	})
}

func (m *Module) clearCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: m.secure(r), SameSite: http.SameSiteStrictMode})
}

// ---- passwords (argon2id) ----

const (
	argonTime    = 2
	argonMemory  = 64 * 1024
	argonThreads = 2
	argonKeyLen  = 32
)

// HashPassword returns an encoded argon2id hash.
func HashPassword(pw string) string {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		panic(err)
	}
	key := argon2.IDKey([]byte(pw), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key))
}

// CheckPassword verifies pw against an encoded hash.
func CheckPassword(encoded, pw string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var mem, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &mem, &t, &p); err != nil {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil {
		return false
	}
	got := argon2.IDKey([]byte(pw), salt, t, mem, p, uint32(len(want)))
	return subtle.ConstantTimeCompare(got, want) == 1
}

// dummyHash is used to equalise timing for unknown usernames.
var dummyHash = HashPassword("cloudify-timing-equaliser")

// ValidatePassword enforces the password policy.
func ValidatePassword(pw string) error {
	if len(pw) < 10 {
		return api.BadRequest("password must be at least 10 characters")
	}
	if len(pw) > 256 {
		return api.BadRequest("password too long")
	}
	return nil
}

// ---- login throttling ----

type throttle struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string][]time.Time
}

func newThrottle(max int, window time.Duration) *throttle {
	return &throttle{max: max, window: window, hits: map[string][]time.Time{}}
}

func (t *throttle) blocked(key string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune(key, now)
	return len(t.hits[key]) >= t.max
}

func (t *throttle) fail(key string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.prune(key, now)
	t.hits[key] = append(t.hits[key], now)
}

func (t *throttle) reset(key string) {
	t.mu.Lock()
	delete(t.hits, key)
	t.mu.Unlock()
}

func (t *throttle) prune(key string, now time.Time) {
	h := t.hits[key]
	i := 0
	for i < len(h) && now.Sub(h[i]) > t.window {
		i++
	}
	if i == len(h) {
		delete(t.hits, key)
	} else {
		t.hits[key] = h[i:]
	}
}

var errThrottled = api.E(http.StatusTooManyRequests, "too_many_attempts", "too many failed attempts, try again in a few minutes")

func jsonUnmarshal(b []byte, v any) error {
	if len(b) == 0 {
		return errors.New("empty")
	}
	return json.Unmarshal(b, v)
}

// secure reports whether cookies should carry the Secure flag: always over
// HTTPS (including behind Cloudflare), never on plain-HTTP LAN/dev access.
func (m *Module) secure(r *http.Request) bool {
	return strings.HasPrefix(BaseURL(r), "https://")
}
