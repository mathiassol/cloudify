package recovery

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/update"
	"github.com/mathiassol/cloudify/internal/version"
)

// Module serves recovery files.
type Module struct{ c *core.Core }

// New returns the module.
func New() *Module { return &Module{} }

func (m *Module) Name() string                { return "recovery" }
func (m *Module) Init(c *core.Core) error     { m.c = c; return nil }
func (m *Module) Start(context.Context) error { return nil }
func (m *Module) Stop(context.Context) error  { return nil }
func (m *Module) Bundle() (*Bundle, error)    { return Build(m.c, update.Normalize(version.Version)) }
func (m *Module) Routes(r chi.Router) {
	r.With(authz.Authenticated).Post("/recovery/file", api.Handler(m.handleFile))
}

// OwnerOnly refuses callers that are not an owner. Everything that exposes
// the cluster's keys goes through it: the recovery file itself, and anything
// that writes a copy of it somewhere or reveals the key a copy is sealed with.
func OwnerOnly(r *http.Request, what string) error {
	if p := authz.From(r.Context()); p == nil || !p.Owner {
		return api.E(http.StatusForbidden, "owner_only", "only an owner can %s: it gives access to the cluster's keys", what)
	}
	return nil
}

// handleFile returns the encrypted recovery file. It holds the cluster's
// keys, so only owners may download it, and every download is audited.
func (m *Module) handleFile(w http.ResponseWriter, r *http.Request) error {
	if err := OwnerOnly(r, "download the recovery file"); err != nil {
		return err
	}
	var in struct {
		Passphrase string `json:"passphrase"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if len(in.Passphrase) < MinPassphrase {
		return api.BadRequest("the passphrase must be at least %d characters", MinPassphrase)
	}
	b, err := m.Bundle()
	if err != nil {
		return err
	}
	data, err := Seal(b, in.Passphrase)
	if err != nil {
		return err
	}
	m.c.Audit(r, "recovery.file.download", "*", map[string]any{"documents": len(b.Docs)})
	name := "cloudify-recovery-" + time.Now().UTC().Format("2006-01-02") + ".cfy"
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
	return nil
}
