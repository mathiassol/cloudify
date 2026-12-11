package snapshots

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// CopyData fills pod dst's own volumes with a copy of src's, taken while
// src is briefly paused (consistent like a power cut). Both pods must be on
// the same server; dst should be stopped. Runs on that server, forwarding
// there when called elsewhere.
func (m *Module) CopyData(ctx context.Context, src, dst string) error {
	sp, ok := m.pods.Get(src)
	if !ok {
		return fmt.Errorf("%s: %w", src, api.ErrNotFound)
	}
	// A pod just created elsewhere reaches this server a moment later.
	dp, ok := m.pods.Get(dst)
	for i := 0; !ok && i < 60; i++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
		dp, ok = m.pods.Get(dst)
	}
	if !ok {
		return fmt.Errorf("%s: %w", dst, api.ErrNotFound)
	}
	if sp.Node != dp.Node {
		return errors.New("both pods must be on the same server")
	}
	if sp.Node != m.c.NodeID {
		if m.cluster == nil {
			return errors.New("server unreachable")
		}
		q := url.Values{"src": {src}, "dst": {dst}}
		resp, err := m.cluster.PeerDo(ctx, sp.Node, http.MethodPost, "/peer/snapshots/copy?"+q.Encode(), nil)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return errors.New("that server runs an older Cloudify; update it first")
		}
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			return errors.New(strings.TrimSpace(string(b)))
		}
		return nil
	}
	if dp.Status.Phase == pods.PhaseRunning || dp.Status.Phase == pods.PhaseStarting {
		return fmt.Errorf("%s is running; stop it first", dst)
	}
	s, err := m.TakeLocal(ctx, src, "copy to "+dst, true)
	if err != nil {
		return err
	}
	s.Locations = []string{m.c.NodeID}
	defer m.deleteSnapshot(context.Background(), *s)
	base := filepath.Join(m.podDir, dst)
	for _, v := range dp.Volumes {
		if v.From == "" {
			_ = os.RemoveAll(filepath.Join(base, "volumes", v.Name))
		}
	}
	if dp.Isolation == rt.IsolationVM {
		_ = os.Remove(filepath.Join(base, "vm", "disk.qcow2"))
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return err
	}
	archive, err := m.path(src, s.ID)
	if err != nil {
		return err
	}
	if err := extract(archive, base); err != nil {
		return fmt.Errorf("unpack: %w", err)
	}
	m.log.Info("pod data copied", "from", src, "to", dst, "bytes", s.Size)
	return nil
}

func (m *Module) copyPeerRoutes(r chi.Router) {
	r.Post("/peer/snapshots/copy", func(w http.ResponseWriter, r *http.Request) {
		src, dst := r.URL.Query().Get("src"), r.URL.Query().Get("dst")
		if !api.ValidName(src) || !api.ValidName(dst) {
			http.Error(w, "bad pod", http.StatusBadRequest)
			return
		}
		if p, ok := m.pods.Get(src); !ok || p.Node != m.c.NodeID {
			http.Error(w, src+" is not on this server", http.StatusConflict)
			return
		}
		if err := m.CopyData(r.Context(), src, dst); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
}
