package builds

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// principal returns the current permissions of a user (nil if gone).
func (m *Module) principal(userID string) *authz.Principal {
	if m.users == nil || userID == "" {
		return nil
	}
	p, ok := m.users.PrincipalForUser(userID)
	if !ok {
		return nil
	}
	return p
}

// peers are the other servers that are online.
func (m *Module) peers() []string {
	if m.nodes == nil || m.cluster == nil {
		return nil
	}
	var out []string
	for _, n := range m.nodes.List() {
		if n.ID != m.c.NodeID && m.nodes.IsOnline(n.ID) && m.cluster.Connected(n.ID) {
			out = append(out, n.ID)
		}
	}
	return out
}

// distribute copies a deploy's images to every other server, so the app can
// run (or be moved) anywhere, then removes images no deploy keeps.
func (m *Module) distribute(repo, deploy string, images map[string]string) {
	jobs, ok := m.pm.JobRuntime()
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	for _, node := range m.peers() {
		for _, ref := range images {
			pr, pw := io.Pipe()
			go func() { pw.CloseWithError(jobs.ExportImage(ctx, ref, pw)) }()
			resp, err := m.cluster.PeerDo(ctx, node, http.MethodPut, "/peer/images?ref="+url.QueryEscape(ref), pr)
			_ = pr.Close()
			if err != nil {
				m.log.Warn("image copy failed", "image", ref, "peer", node, "err", err)
				continue
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				m.log.Warn("image copy refused", "image", ref, "peer", node, "status", resp.StatusCode)
			}
		}
	}
	m.gc(ctx, repo)
}

// kept lists the images a repo keeps: those of its newest successful deploys
// and of deploys still in progress.
func (m *Module) kept(repo string) map[string]bool {
	all, _ := m.deploys.FindBy("repo", repo)
	sortNewest(all)
	r, _, _ := m.repos.Get(repo)
	envs := map[string]bool{r.Environment: true}
	if p, ok := m.pm.GetProject(repo); ok {
		for _, e := range p.Environments {
			envs[e] = true
		}
	}
	keep := map[string]bool{}
	good := map[string]int{} // per environment
	for _, d := range all {
		env := d.Environment
		if env == "" {
			env = r.Environment
		}
		ok := !d.Done()
		if !ok && envs[env] && (d.State == StateLive || d.State == StateSuperseded) && good[env] < KeepImages {
			good[env]++
			ok = true
		}
		if ok {
			for _, ref := range d.Images {
				keep[ref] = true
			}
		}
	}
	return keep
}

// gc removes a repo's images no deploy keeps, here and on the other servers.
func (m *Module) gc(ctx context.Context, repo string) {
	jobs, ok := m.pm.JobRuntime()
	if !ok {
		return
	}
	keep := m.kept(repo)
	all, _ := m.deploys.FindBy("repo", repo)
	for _, d := range all {
		for _, ref := range d.Images {
			if keep[ref] {
				continue
			}
			_ = jobs.RemoveImage(ctx, ref)
			for _, node := range m.peers() {
				if resp, err := m.cluster.PeerDo(ctx, node, http.MethodDelete, "/peer/images?ref="+url.QueryEscape(ref), nil); err == nil {
					_ = resp.Body.Close()
				}
			}
		}
	}
}

// Fetch makes sure a cluster-built image is on this server, copying it from a
// server that has it (pods.LocalImages).
func (m *Module) Fetch(ctx context.Context, ref string) error {
	jobs, ok := m.pm.JobRuntime()
	if !ok {
		return fmt.Errorf("no container runtime")
	}
	if jobs.HasImage(ctx, ref) {
		return nil
	}
	candidates := []string{}
	if all, err := m.deploys.List(); err == nil {
		for _, d := range all {
			for _, r := range d.Images {
				if r == ref && d.Node != m.c.NodeID {
					candidates = append(candidates, d.Node)
				}
			}
		}
	}
	candidates = append(candidates, m.peers()...)
	tried := map[string]bool{}
	var last error = fmt.Errorf("no server has it (it may have been removed as an old build; deploy again)")
	for _, node := range candidates {
		if tried[node] || node == m.c.NodeID || m.cluster == nil {
			continue
		}
		tried[node] = true
		fctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
		resp, err := m.cluster.PeerDo(fctx, node, http.MethodGet, "/peer/images?ref="+url.QueryEscape(ref), nil)
		if err != nil {
			cancel()
			last = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			cancel()
			continue
		}
		_, err = jobs.ImportImage(fctx, resp.Body, ref)
		resp.Body.Close()
		cancel()
		if err == nil {
			m.log.Info("image fetched from a peer", "image", ref, "peer", node)
			return nil
		}
		last = err
	}
	return last
}

// PeerRoutes moves images between servers.
func (m *Module) PeerRoutes(r chi.Router) {
	valid := func(w http.ResponseWriter, r *http.Request) (string, rt.Jobs, bool) {
		ref := r.URL.Query().Get("ref")
		jobs, ok := m.pm.JobRuntime()
		if !strings.HasPrefix(ref, rt.LocalImagePrefix) || strings.ContainsAny(ref, " \n") || !ok {
			http.Error(w, "bad image", http.StatusBadRequest)
			return "", nil, false
		}
		return ref, jobs, true
	}
	r.Put("/peer/images", func(w http.ResponseWriter, r *http.Request) {
		ref, jobs, ok := valid(w, r)
		if !ok {
			return
		}
		if jobs.HasImage(r.Context(), ref) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
			return
		}
		if _, err := jobs.ImportImage(r.Context(), r.Body, ref); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	r.Get("/peer/images", func(w http.ResponseWriter, r *http.Request) {
		ref, jobs, ok := valid(w, r)
		if !ok {
			return
		}
		if !jobs.HasImage(r.Context(), ref) {
			http.Error(w, "not here", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/x-tar")
		_ = jobs.ExportImage(r.Context(), ref, w)
	})
	r.Delete("/peer/images", func(w http.ResponseWriter, r *http.Request) {
		ref, jobs, ok := valid(w, r)
		if !ok {
			return
		}
		_ = jobs.RemoveImage(r.Context(), ref)
		w.WriteHeader(http.StatusOK)
	})
}

// sweep removes cluster-built images on this server that no pod uses and no
// repo keeps (left behind by removed repos or a server that was offline).
func (m *Module) sweep(ctx context.Context) {
	jobs, ok := m.pm.JobRuntime()
	if !ok {
		return
	}
	lister, ok := jobs.(rt.LocalImageLister)
	if !ok {
		return
	}
	local, err := lister.ListLocalImages(ctx)
	if err != nil || len(local) == 0 {
		return
	}
	used := map[string]bool{}
	for _, p := range m.pm.List() {
		used[p.Image] = true
	}
	repos, _ := m.repos.List()
	for _, r := range repos {
		for ref := range m.kept(r.ID) {
			used[ref] = true
		}
	}
	for _, ref := range local {
		if !used[ref] {
			if err := jobs.RemoveImage(ctx, ref); err == nil {
				m.log.Info("removed an unused built image", "image", ref)
			}
		}
	}
}
