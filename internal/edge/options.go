package edge

import (
	"crypto/subtle"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/mathiassol/cloudify/internal/api"
)

// Endpoint options (HTTP endpoints):
//
//   - Path: several endpoints can share a hostname, each serving a path
//     prefix (/api to one pod, everything else to another); StripPath
//     removes the prefix before the request reaches the pod.
//   - Redirect: the endpoint sends visitors to another address instead of a
//     pod (www.example.dev → https://example.dev), keeping the path.
//   - HTTPSOnly: plain HTTP requests are redirected to HTTPS.
//   - Headers: response headers added to every answer (security headers,
//     cache control). An empty value removes the header.
//   - Auth: a user name and password (stored as a bcrypt hash) the browser
//     asks for.
//   - AllowIPs: only these addresses or networks get through.
//   - Access: Cloudflare Access in front (sign-in by email), see access.go.

// BasicAuth protects an endpoint with a user name and password.
type BasicAuth struct {
	User string `json:"user"`
	Hash string `json:"hash"` // bcrypt
}

// Options are the HTTP settings of an endpoint (input form: a password
// instead of its hash).
type Options struct {
	Path      *string            `json:"path,omitempty"`
	StripPath *bool              `json:"stripPath,omitempty"`
	Redirect  *string            `json:"redirect,omitempty"`
	HTTPSOnly *bool              `json:"httpsOnly,omitempty"`
	Headers   *map[string]string `json:"headers,omitempty"`
	AuthUser  *string            `json:"authUser,omitempty"`
	// AuthPassword sets the password; "" with AuthUser "" turns it off.
	AuthPassword *string   `json:"authPassword,omitempty"`
	AllowIPs     *[]string `json:"allowIps,omitempty"`
	AccessEmails *[]string `json:"accessEmails,omitempty"`
}

// normalizePath makes "api/" into "/api" ("" and "/" mean everything).
func normalizePath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" || p == "/" {
		return "", nil
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	p = strings.TrimRight(p, "/")
	u, err := url.Parse(p)
	if err != nil || u.Path != p || strings.ContainsAny(p, "?#*") || strings.Contains(p, "//") || strings.Contains(p, "/../") {
		return "", api.BadRequest("path %q is not a plain URL path like /api", p)
	}
	return p, nil
}

// applyOptions validates and copies options onto an endpoint.
func applyOptions(ep *Endpoint, o Options) error {
	httpOnly := o.Path != nil || o.StripPath != nil || o.Redirect != nil || o.HTTPSOnly != nil || o.Headers != nil ||
		o.AuthUser != nil || o.AuthPassword != nil || o.AccessEmails != nil
	if ep.Kind != KindHTTP && httpOnly {
		return api.BadRequest("paths, redirects, headers, passwords and Cloudflare Access are for HTTP endpoints; TCP and UDP endpoints take an IP allowlist only")
	}
	if o.Path != nil {
		p, err := normalizePath(*o.Path)
		if err != nil {
			return err
		}
		ep.Path = p
	}
	if o.StripPath != nil {
		ep.StripPath = *o.StripPath
	}
	if o.Redirect != nil {
		r := strings.TrimSpace(*o.Redirect)
		if r != "" {
			u, err := url.Parse(r)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
				return api.BadRequest("redirect must be an address like https://example.dev (optionally with a path)")
			}
			if strings.EqualFold(u.Host, ep.Host) && strings.TrimRight(u.Path, "/") == ep.Path {
				return api.BadRequest("an endpoint cannot redirect to itself")
			}
			r = strings.TrimRight(r, "/")
		}
		ep.Redirect = r
	}
	if o.HTTPSOnly != nil {
		ep.HTTPSOnly = *o.HTTPSOnly
	}
	if o.Headers != nil {
		h := map[string]string{}
		for k, v := range *o.Headers {
			k = http.CanonicalHeaderKey(strings.TrimSpace(k))
			if k == "" || strings.ContainsAny(k, " :\r\n") || strings.ContainsAny(v, "\r\n") {
				return api.BadRequest("header %q is not valid", k)
			}
			switch strings.ToLower(k) {
			case "content-length", "transfer-encoding", "connection", "set-cookie":
				return api.BadRequest("header %s cannot be set on an endpoint", k)
			}
			h[k] = v
		}
		if len(h) == 0 {
			h = nil
		}
		ep.Headers = h
	}
	if o.AuthUser != nil || o.AuthPassword != nil {
		user, pass := "", ""
		if o.AuthUser != nil {
			user = strings.TrimSpace(*o.AuthUser)
		} else if ep.Auth != nil {
			user = ep.Auth.User
		}
		if o.AuthPassword != nil {
			pass = *o.AuthPassword
		}
		switch {
		case user == "" && (o.AuthPassword == nil || pass == ""):
			ep.Auth = nil
		case user == "" || strings.Contains(user, ":"):
			return api.BadRequest("the user name must not be empty or contain ':'")
		case o.AuthPassword == nil && ep.Auth != nil:
			ep.Auth.User = user // rename, same password
		case len(pass) < 8:
			return api.BadRequest("the password needs at least 8 characters")
		default:
			hash, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
			if err != nil {
				return err
			}
			ep.Auth = &BasicAuth{User: user, Hash: string(hash)}
		}
	}
	if o.AllowIPs != nil {
		var out []string
		for _, s := range *o.AllowIPs {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			if _, _, err := net.ParseCIDR(s); err != nil {
				ip := net.ParseIP(s)
				if ip == nil {
					return api.BadRequest("%q is not an IP address or network (like 203.0.113.0/24)", s)
				}
				if ip.To4() != nil {
					s += "/32"
				} else {
					s += "/128"
				}
			}
			out = append(out, s)
		}
		sort.Strings(out)
		ep.AllowIPs = out
	}
	if o.AccessEmails != nil {
		var out []string
		for _, e := range *o.AccessEmails {
			e = strings.ToLower(strings.TrimSpace(e))
			if e == "" {
				continue
			}
			if !strings.Contains(e, "@") || strings.ContainsAny(e, " ,;") {
				return api.BadRequest("%q is not an email address or @domain", e)
			}
			out = append(out, e)
		}
		sort.Strings(out)
		ep.AccessEmails = out
	}
	if ep.Redirect == "" && ep.Pod == "" {
		return api.BadRequest("an endpoint needs a pod or a redirect")
	}
	return nil
}

// clientIP is the visitor's address: what Cloudflare reports for requests
// through the tunnel (which arrive from this server itself), otherwise the
// connection's address.
func clientIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip != nil && ip.IsLoopback() {
		if v := net.ParseIP(strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))); v != nil {
			return v
		}
	}
	return ip
}

// viaHTTPS reports whether the visitor used HTTPS.
func viaHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	ip := clientIPRaw(r)
	if ip != nil && ip.IsLoopback() {
		// Through the tunnel: Cloudflare says what the visitor used.
		if v := r.Header.Get("CF-Visitor"); v != "" {
			return strings.Contains(v, `"https"`)
		}
		return r.Header.Get("X-Forwarded-Proto") != "http"
	}
	return false
}

func clientIPRaw(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return net.ParseIP(host)
}

func allowed(list []string, ip net.IP) bool {
	if len(list) == 0 {
		return true
	}
	if ip == nil {
		return false
	}
	for _, s := range list {
		if _, n, err := net.ParseCIDR(s); err == nil && n.Contains(ip) {
			return true
		}
	}
	return false
}

// failedAuth slows down password guessing per visitor address.
var failedAuth = newThrottle(10, time.Minute)

// guard applies an endpoint's access rules and redirects. It returns false
// when it has answered the request itself.
func guard(w http.ResponseWriter, r *http.Request, ep Endpoint) bool {
	if !allowed(ep.AllowIPs, clientIP(r)) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return false
	}
	if ep.HTTPSOnly && !viaHTTPS(r) {
		u := *r.URL
		u.Scheme, u.Host = "https", r.Host
		http.Redirect(w, r, u.String(), http.StatusMovedPermanently)
		return false
	}
	if ep.Auth != nil {
		ip := clientIP(r).String()
		user, pass, ok := r.BasicAuth()
		if !failedAuth.allow(ip) {
			http.Error(w, "Too many attempts; try again in a minute", http.StatusTooManyRequests)
			return false
		}
		good := ok && subtle.ConstantTimeCompare([]byte(user), []byte(ep.Auth.User)) == 1 &&
			bcrypt.CompareHashAndPassword([]byte(ep.Auth.Hash), []byte(pass)) == nil
		if !good {
			if ok {
				failedAuth.hit(ip)
			}
			w.Header().Set("WWW-Authenticate", `Basic realm="`+ep.Host+`", charset="UTF-8"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return false
		}
		r.Header.Del("Authorization") // the app does not see the password
	}
	if ep.Redirect != "" {
		rest := r.URL.Path
		if ep.Path != "" {
			rest = strings.TrimPrefix(rest, ep.Path)
		}
		target := ep.Redirect + rest
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusMovedPermanently)
		return false
	}
	return true
}

// withHeaders wraps a response writer so endpoint headers are added.
type headerWriter struct {
	http.ResponseWriter
	headers map[string]string
	done    bool
}

func (h *headerWriter) set() {
	if h.done {
		return
	}
	h.done = true
	for k, v := range h.headers {
		if v == "" {
			h.ResponseWriter.Header().Del(k)
		} else {
			h.ResponseWriter.Header().Set(k, v)
		}
	}
}

func (h *headerWriter) WriteHeader(code int) { h.set(); h.ResponseWriter.WriteHeader(code) }
func (h *headerWriter) Write(b []byte) (int, error) {
	h.set()
	return h.ResponseWriter.Write(b)
}
func (h *headerWriter) Flush() {
	h.set()
	if f, ok := h.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
func (h *headerWriter) Unwrap() http.ResponseWriter { return h.ResponseWriter }

// stripPrefix removes an endpoint's path prefix from a request.
func stripPrefix(r *http.Request, prefix string) *http.Request {
	if prefix == "" {
		return r
	}
	r2 := r.Clone(r.Context())
	p := strings.TrimPrefix(r.URL.Path, prefix)
	if p == "" || p[0] != '/' {
		p = "/" + p
	}
	r2.URL.Path = p
	r2.URL.RawPath = ""
	r2.Header.Set("X-Forwarded-Prefix", prefix)
	return r2
}

// matchPath reports whether a request path falls under an endpoint's prefix.
func matchPath(prefix, p string) bool {
	return prefix == "" || p == prefix || strings.HasPrefix(p, prefix+"/")
}

// throttle counts events per key in a sliding window.
type throttle struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[string][]time.Time
}

func newThrottle(max int, window time.Duration) *throttle {
	return &throttle{max: max, window: window, hits: map[string][]time.Time{}}
}

func (t *throttle) prune(key string, now time.Time) []time.Time {
	l := t.hits[key]
	i := 0
	for i < len(l) && now.Sub(l[i]) > t.window {
		i++
	}
	l = l[i:]
	if len(l) == 0 {
		delete(t.hits, key)
	} else {
		t.hits[key] = l
	}
	return l
}

func (t *throttle) allow(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.prune(key, time.Now())) < t.max
}

func (t *throttle) hit(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	t.hits[key] = append(t.prune(key, now), now)
	if len(t.hits) > 10000 { // bound memory under a flood of addresses
		for k := range t.hits {
			t.prune(k, now)
		}
	}
}
