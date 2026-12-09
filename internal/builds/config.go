package builds

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/projectconf"
)

// DefaultConfigFile is the project file a config repository applies.
const DefaultConfigFile = "cloudify.yaml"

// applyConfig applies the repository's project file, with the permissions
// of the person who connected the repository (checked now, not then).
func (m *Module) applyConfig(ctx context.Context, d *Deploy, repo Repo, src string) error {
	if m.config == nil {
		return errors.New("this server cannot apply project files")
	}
	path := repo.Path
	if path == "" {
		path = DefaultConfigFile
	}
	d.Kind = KindConfig
	_, _ = m.deploys.PatchLive(d.ID, map[string]any{"kind": KindConfig})
	b, err := os.ReadFile(filepath.Join(src, filepath.FromSlash(path)))
	if err != nil {
		return fmt.Errorf("no project file at %s (set the path)", path)
	}
	f, err := projectconf.Parse(b)
	if err != nil {
		return err
	}
	if m.users == nil {
		return errors.New("accounts are not available")
	}
	p, ok := m.users.PrincipalForUser(repo.CreatedBy)
	if !ok {
		return errors.New("the person who connected this repository no longer has an account; connect it again")
	}
	m.step(d, StateDeploying, "Applying "+path+" to project "+f.Project)
	res, err := m.config.Apply(ctx, p, f, projectconf.Options{Prune: repo.Prune, By: repo.CreatedBy})
	if res != nil {
		if len(res.Changes) == 0 {
			m.logf(d.ID, "Nothing to change: the project matches the file.\n")
		}
		for _, c := range res.Changes {
			m.logf(d.ID, "  %s %s %s %s\n", c.Action, c.Kind, c.Name, c.Detail)
		}
		for _, w := range res.Warnings {
			m.logf(d.ID, "  warning: %s\n", w)
		}
	}
	if err != nil {
		return err
	}
	m.logf(d.ID, "✓ Applied %d change(s) to project %s\n", len(res.Changes), f.Project)
	m.finish(*d, StateLive, "")
	go m.reportStatus(repo, *d, "success", "Applied")
	m.supersede(d.Repo, d.ID)
	m.c.RaiseAlert(core.Alert{Kind: "deploy.ok", Key: "deploy:" + d.Repo, Resolved: true, Resource: "project:" + f.Project,
		Title: "Deploys of " + d.Repo + " work again", Link: "/repos/" + d.Repo})
	return nil
}
