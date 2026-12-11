// Package core wires the store, event bus, HTTP router and modules together.
package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/store"
)

// Module is a pluggable unit of functionality.
type Module interface {
	Name() string
	// Init wires dependencies; no goroutines yet.
	Init(c *Core) error
	// Start begins background work.
	Start(ctx context.Context) error
	// Stop releases resources.
	Stop(ctx context.Context) error
}

// RouteProvider modules mount HTTP routes under /api/v1. The router already
// runs the authentication middleware, so handlers can read authz.From(ctx).
type RouteProvider interface {
	Routes(r chi.Router)
}

// PublicRouteProvider modules mount routes on the root router (no /api/v1
// prefix), e.g. /join/{token} or /dl/*.
type PublicRouteProvider interface {
	PublicRoutes(r chi.Router)
}

// GrantProvider modules declare grantable actions.
type GrantProvider interface {
	Grants() []authz.Def
}

// Authenticator resolves the caller and stores an authz.Principal in the
// request context (or leaves it empty for anonymous requests).
type Authenticator interface {
	Authenticate(next http.Handler) http.Handler
}

// Core is the shared runtime handed to every module.
type Core struct {
	Cfg    Config
	Store  *store.Store
	Bus    *Bus
	Log    *slog.Logger
	NodeID string
	// Keys holds the cluster master key (sealing secrets, signing tokens).
	Keys *keyring.Keyring

	modules []Module
	byName  map[string]Module
	auth    Authenticator
	// front wraps the root handler (ingress host routing).
	front   []func(http.Handler) http.Handler
	root    chi.Router
	servers []*http.Server
	mu      sync.Mutex
	started bool
}

// New creates a core around an opened store.
func New(cfg Config, st *store.Store, log *slog.Logger) *Core {
	if log == nil {
		log = slog.Default()
	}
	return &Core{Cfg: cfg, Store: st, Bus: NewBus(), Log: log, NodeID: cfg.NodeID, byName: map[string]Module{}}
}

// Register adds modules in start order.
func (c *Core) Register(ms ...Module) {
	for _, m := range ms {
		c.modules = append(c.modules, m)
		c.byName[m.Name()] = m
	}
}

// Module returns a registered module by name.
func (c *Core) Module(name string) Module { return c.byName[name] }

// Modules returns registered modules in order.
func (c *Core) Modules() []Module { return c.modules }

// SetAuthenticator installs the request authenticator (auth module).
func (c *Core) SetAuthenticator(a Authenticator) { c.auth = a }

// Auditor records security-relevant actions (implemented by the auth module).
type Auditor interface {
	Audit(r *http.Request, action, target string, details map[string]any)
}

// Audit records an action in the audit log when an auditor is installed.
func (c *Core) Audit(r *http.Request, action, target string, details map[string]any) {
	if a, ok := c.auth.(Auditor); ok {
		a.Audit(r, action, target, details)
	}
}

// WrapFront adds a middleware around the whole HTTP handler (applied in order).
func (c *Core) WrapFront(mw func(http.Handler) http.Handler) { c.front = append(c.front, mw) }

// Init initialises all modules and builds the router.
func (c *Core) Init() error {
	for _, m := range c.modules {
		if err := m.Init(c); err != nil {
			return fmt.Errorf("init %s: %w", m.Name(), err)
		}
		if gp, ok := m.(GrantProvider); ok {
			authz.Register(gp.Grants()...)
		}
	}
	c.root = c.buildRouter()
	return nil
}

func (c *Core) buildRouter() chi.Router {
	r := chi.NewRouter()
	// No RealIP: it believes X-Forwarded-For from anyone. api.ClientIP
	// believes those headers only from a local or cluster proxy.
	r.Use(middleware.Recoverer, securityHeaders)
	r.Route("/api/v1", func(api chi.Router) {
		api.NotFound(jsonNotFound)
		api.MethodNotAllowed(jsonMethodNotAllowed)
		if c.auth != nil {
			api.Use(c.auth.Authenticate)
		}
		for _, m := range c.modules {
			if rp, ok := m.(RouteProvider); ok {
				rp.Routes(api)
			}
		}
	})
	r.Group(func(pub chi.Router) {
		if c.auth != nil {
			pub.Use(c.auth.Authenticate)
		}
		for _, m := range c.modules {
			if pp, ok := m.(PublicRouteProvider); ok {
				pp.PublicRoutes(pub)
			}
		}
	})
	return r
}

// Handler returns the root HTTP handler including front wrappers.
func (c *Core) Handler() http.Handler {
	var h http.Handler = c.root
	for i := len(c.front) - 1; i >= 0; i-- {
		h = c.front[i](h)
	}
	return h
}

// Router exposes the root router (tests).
func (c *Core) Router() chi.Router { return c.root }

// Start starts all modules then the ingress HTTP server.
func (c *Core) Start(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, m := range c.modules {
		if err := m.Start(ctx); err != nil {
			return fmt.Errorf("start %s: %w", m.Name(), err)
		}
	}
	if c.Cfg.Listen != "" {
		ln, err := net.Listen("tcp", c.Cfg.Listen)
		if err != nil {
			return fmt.Errorf("listen %s: %w", c.Cfg.Listen, err)
		}
		c.Serve(ln, c.Handler())
		c.Log.Info("http listening", "addr", ln.Addr().String())
	}
	c.started = true
	return nil
}

// Serve runs an HTTP server on ln until Stop.
func (c *Core) Serve(ln net.Listener, h http.Handler) *http.Server {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 15 * time.Second}
	c.servers = append(c.servers, srv)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			c.Log.Error("http server", "err", err)
		}
	}()
	return srv
}

// Stop shuts servers then modules down in reverse order.
func (c *Core) Stop(ctx context.Context) {
	for _, s := range c.servers {
		_ = s.Shutdown(ctx)
	}
	for i := len(c.modules) - 1; i >= 0; i-- {
		if err := c.modules[i].Stop(ctx); err != nil {
			c.Log.Warn("stop module", "module", c.modules[i].Name(), "err", err)
		}
	}
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

func jsonNotFound(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"no such API endpoint"}}`))
}

func jsonMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusMethodNotAllowed)
	_, _ = w.Write([]byte(`{"error":{"code":"method_not_allowed","message":"method not allowed"}}`))
}
