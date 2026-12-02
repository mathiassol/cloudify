// Package console serves the embedded web console (single page app).
package console

import (
	"context"
	"embed"
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/core"
)

//go:embed all:dist
var dist embed.FS

// Module serves the SPA for every non-API path.
type Module struct {
	files fs.FS
	index []byte
}

// New returns the console module.
func New() *Module { return &Module{} }

func (m *Module) Name() string { return "console" }

func (m *Module) Init(c *core.Core) error {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		return err
	}
	m.files = sub
	m.index, _ = fs.ReadFile(sub, "index.html")
	return nil
}

func (m *Module) Start(context.Context) error { return nil }
func (m *Module) Stop(context.Context) error  { return nil }

// PublicRoutes mounts the SPA catch-all.
func (m *Module) PublicRoutes(r chi.Router) {
	r.Get("/*", m.serve)
}

const csp = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; " +
	"font-src 'self' data:; connect-src 'self' ws: wss:; worker-src 'self' blob:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

func (m *Module) serve(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		http.NotFound(w, r)
		return
	}
	p := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if p != "" && p != "index.html" {
		if f, err := m.files.Open(p); err == nil {
			st, _ := f.Stat()
			f.Close()
			if st != nil && !st.IsDir() {
				if strings.HasPrefix(p, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				http.ServeFileFS(w, r, m.files, p)
				return
			}
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Security-Policy", csp)
	if len(m.index) == 0 {
		_, _ = w.Write([]byte(placeholder))
		return
	}
	_, _ = w.Write(m.index)
}

const placeholder = `<!doctype html><html><head><meta charset="utf-8"><title>Cloudify</title></head>
<body style="font-family:system-ui;background:#f7f7f8;color:#1b1b20;display:grid;place-items:center;height:100vh;margin:0">
<div><h1 style="font-weight:600">Cloudify</h1><p>Console assets are not built. Run <code>make web</code>.</p></div></body></html>`
