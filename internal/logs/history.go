package logs

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/cluster"
)

// A pod that moves to another server takes its stored logs along: the new
// server pulls them from the old one before the pod starts there, and the
// old server drops its copy once the pod is no longer assigned to it.

// PeerRoutes serves a pod's stored logs to the server it is moving to.
func (m *Module) PeerRoutes(r chi.Router) {
	r.Get("/peer/logs/{pod}", func(w http.ResponseWriter, r *http.Request) {
		pod := chi.URLParam(r, "pod")
		if !api.ValidName(pod) {
			http.Error(w, "bad pod", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/x-tar")
		tw := tar.NewWriter(w)
		for _, d := range days(m.podDir(pod)) {
			if err := addDay(tw, d); err != nil {
				m.log.Warn("send logs", "pod", pod, "file", d.Path, "err", err)
				return
			}
		}
		_ = tw.Close()
	})
}

func addDay(tw *tar.Writer, d dayFile) error {
	f, err := os.Open(d.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: filepath.Base(d.Path), Mode: 0o600, Size: fi.Size(), ModTime: fi.ModTime()}); err != nil {
		return err
	}
	_, err = io.CopyN(tw, f, fi.Size())
	return err
}

// PullPodHistory copies a pod's stored logs from the server it moves from.
// An older server without the route leaves the history behind.
func (m *Module) PullPodHistory(ctx context.Context, pod, from string) error {
	// The name may come from the server the pod moves from (its spec).
	if !api.ValidName(pod) {
		return fmt.Errorf("logs: invalid pod name %q", pod)
	}
	cl, _ := m.c.Module("cluster").(*cluster.Module)
	if cl == nil || from == "" || from == m.c.NodeID {
		return nil
	}
	resp, err := cl.PeerDo(ctx, from, http.MethodGet, "/peer/logs/"+pod, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("logs: peer returned %d", resp.StatusCode)
	}
	dir := m.podDir(pod)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tr := tar.NewReader(resp.Body)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Base(hdr.Name)
		if hdr.Typeflag != tar.TypeReg || !isDayFile(name) {
			continue
		}
		if err := prependFile(filepath.Join(dir, name), tr); err != nil {
			return err
		}
	}
}

// isDayFile reports whether name is a stored day ("2006-01-02.log[.gz]").
func isDayFile(name string) bool {
	for _, suf := range []string{".log", ".log.gz"} {
		if len(name) == len(dayLayout)+len(suf) && name[len(dayLayout):] == suf {
			_, err := time.Parse(dayLayout, name[:len(dayLayout)])
			return err == nil
		}
	}
	return false
}

// prependFile writes src in front of whatever dst holds (the older days come
// from the old server). Plain logs concatenate; so do gzip files, as a gzip
// file may hold several members.
func prependFile(dst string, src io.Reader) error {
	tmp := dst + ".part"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, src); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if old, err := os.Open(dst); err == nil {
		_, err = io.Copy(f, old)
		old.Close()
		if err != nil {
			f.Close()
			os.Remove(tmp)
			return err
		}
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
