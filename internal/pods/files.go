package pods

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pkg/sftp"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// FileInfo describes a file in a pod.
type FileInfo struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	Dir     bool      `json:"dir"`
	Size    int64     `json:"size"`
	Mode    string    `json:"mode"`
	ModTime time.Time `json:"modTime"`
	Link    bool      `json:"link,omitempty"`
	// Virtual marks volume mount points shown while the pod is stopped.
	Virtual bool `json:"virtual,omitempty"`
}

// podFS is a confined view of a pod's filesystem.
type podFS interface {
	List(p string) ([]FileInfo, error)
	Stat(p string) (FileInfo, error)
	Open(p string) (io.ReadCloser, error)
	Write(p string, r io.Reader) error
	Mkdir(p string) error
	Remove(p string) error
	Rename(from, to string) error
	Close() error
}

// clean normalises a user path to an absolute slash path.
func clean(p string) string { return path.Clean("/" + strings.ReplaceAll(p, "\\", "/")) }

// rel converts an absolute pod path into an os.Root relative name.
func rel(p string) string {
	r := strings.TrimPrefix(clean(p), "/")
	if r == "" {
		return "."
	}
	return r
}

func info(name, p string, fi fs.FileInfo) FileInfo {
	return FileInfo{Name: name, Path: p, Dir: fi.IsDir(), Size: fi.Size(), Mode: fi.Mode().String(), ModTime: fi.ModTime().UTC(),
		Link: fi.Mode()&fs.ModeSymlink != 0}
}

// rootFS confines operations to a directory using os.Root, which rejects
// any path (including via symlinks) that escapes the root.
type rootFS struct{ root *os.Root }

func newRootFS(dir string) (*rootFS, error) {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &rootFS{root: r}, nil
}

func (f *rootFS) Close() error { return f.root.Close() }

func (f *rootFS) List(p string) ([]FileInfo, error) {
	d, err := f.root.Open(rel(p))
	if err != nil {
		return nil, err
	}
	defer d.Close()
	entries, err := d.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	out := make([]FileInfo, 0, len(entries))
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil {
			continue
		}
		item := info(e.Name(), path.Join(clean(p), e.Name()), fi)
		if item.Link {
			if st, err := f.root.Stat(rel(item.Path)); err == nil {
				item.Dir = st.IsDir()
			}
		}
		out = append(out, item)
	}
	return out, nil
}

func (f *rootFS) Stat(p string) (FileInfo, error) {
	fi, err := f.root.Stat(rel(p))
	if err != nil {
		return FileInfo{}, err
	}
	return info(path.Base(clean(p)), clean(p), fi), nil
}

func (f *rootFS) Open(p string) (io.ReadCloser, error) { return f.root.Open(rel(p)) }

func (f *rootFS) Write(p string, r io.Reader) error {
	name := rel(p)
	if name == "." {
		return errors.New("invalid path")
	}
	parent := path.Dir(name)
	if err := f.root.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmp := name + ".cfy-upload"
	out, err := f.root.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, r); err != nil {
		out.Close()
		_ = f.root.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if old, err := f.root.Stat(name); err == nil {
		_ = f.root.Chmod(tmp, old.Mode().Perm())
	}
	f.matchOwner(tmp, parent)
	return f.root.Rename(tmp, name)
}

// matchOwner chowns name to the owner of dir so files uploaded as root stay
// usable by non-root workloads (e.g. a Minecraft server running as uid 1000).
func (f *rootFS) matchOwner(name, dir string) {
	if st, err := f.root.Stat(dir); err == nil {
		if uid, gid, ok := owner(st); ok {
			_ = f.root.Lchown(name, uid, gid)
		}
	}
}

func (f *rootFS) Mkdir(p string) error {
	name := rel(p)
	if err := f.root.MkdirAll(name, 0o755); err != nil {
		return err
	}
	f.matchOwner(name, path.Dir(name))
	return nil
}

func (f *rootFS) Remove(p string) error {
	if rel(p) == "." {
		return errors.New("refusing to delete the root directory")
	}
	return f.root.RemoveAll(rel(p))
}

func (f *rootFS) Rename(from, to string) error {
	if rel(from) == "." || rel(to) == "." {
		return errors.New("invalid path")
	}
	return f.root.Rename(rel(from), rel(to))
}

// volumesFS exposes only persistent volumes, mapped at their mount paths.
// Used when the pod is stopped or its rootfs is not host-accessible.
type volumesFS struct {
	mounts map[string]*rootFS // mount path -> fs
}

func newVolumesFS(podDir string, vols []rt.Volume) (*volumesFS, error) {
	v := &volumesFS{mounts: map[string]*rootFS{}}
	for _, vol := range vols {
		dir := filepath.Join(podDir, "volumes", vol.Name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		r, err := newRootFS(dir)
		if err != nil {
			v.Close()
			return nil, err
		}
		v.mounts[clean(vol.Path)] = r
	}
	return v, nil
}

func (v *volumesFS) Close() error {
	for _, r := range v.mounts {
		r.Close()
	}
	return nil
}

// resolve finds the volume containing p and the path inside it.
func (v *volumesFS) resolve(p string) (*rootFS, string, error) {
	p = clean(p)
	best := ""
	for mp := range v.mounts {
		if (p == mp || strings.HasPrefix(p, mp+"/")) && len(mp) > len(best) {
			best = mp
		}
	}
	if best == "" {
		return nil, "", errors.New("only volumes are accessible while the pod is stopped (start the pod to browse everything)")
	}
	inner := "/" + strings.TrimPrefix(strings.TrimPrefix(p, best), "/")
	return v.mounts[best], inner, nil
}

// virtualChildren lists mount path components directly under dir.
func (v *volumesFS) virtualChildren(dir string) []FileInfo {
	dir = clean(dir)
	seen := map[string]bool{}
	var out []FileInfo
	for mp := range v.mounts {
		if !strings.HasPrefix(mp, strings.TrimSuffix(dir, "/")+"/") {
			continue
		}
		rest := strings.TrimPrefix(mp, strings.TrimSuffix(dir, "/")+"/")
		child := strings.SplitN(rest, "/", 2)[0]
		if child == "" || seen[child] {
			continue
		}
		seen[child] = true
		out = append(out, FileInfo{Name: child, Path: path.Join(dir, child), Dir: true, Mode: "drwxr-xr-x", Virtual: true})
	}
	return out
}

func (v *volumesFS) List(p string) ([]FileInfo, error) {
	if fsys, inner, err := v.resolve(p); err == nil {
		items, err := fsys.List(inner)
		for i := range items {
			items[i].Path = path.Join(clean(p), items[i].Name)
		}
		return items, err
	}
	if kids := v.virtualChildren(p); len(kids) > 0 {
		return kids, nil
	}
	_, _, err := v.resolve(p)
	return nil, err
}

func (v *volumesFS) Stat(p string) (FileInfo, error) {
	fsys, inner, err := v.resolve(p)
	if err != nil {
		if len(v.virtualChildren(p)) > 0 {
			return FileInfo{Name: path.Base(clean(p)), Path: clean(p), Dir: true, Virtual: true}, nil
		}
		return FileInfo{}, err
	}
	fi, err := fsys.Stat(inner)
	fi.Path = clean(p)
	return fi, err
}

func (v *volumesFS) Open(p string) (io.ReadCloser, error) {
	fsys, inner, err := v.resolve(p)
	if err != nil {
		return nil, err
	}
	return fsys.Open(inner)
}

func (v *volumesFS) Write(p string, r io.Reader) error {
	fsys, inner, err := v.resolve(p)
	if err != nil {
		return err
	}
	return fsys.Write(inner, r)
}

func (v *volumesFS) Mkdir(p string) error {
	fsys, inner, err := v.resolve(p)
	if err != nil {
		return err
	}
	return fsys.Mkdir(inner)
}

func (v *volumesFS) Remove(p string) error {
	fsys, inner, err := v.resolve(p)
	if err != nil {
		return err
	}
	return fsys.Remove(inner)
}

func (v *volumesFS) Rename(from, to string) error {
	a, ai, err := v.resolve(from)
	if err != nil {
		return err
	}
	b, bi, err := v.resolve(to)
	if err != nil {
		return err
	}
	if a != b {
		return errors.New("cannot move files between volumes")
	}
	return a.Rename(ai, bi)
}

// sftpFS accesses a VM guest over SFTP.
type sftpFS struct {
	c      *sftp.Client
	closer io.Closer
}

func (s *sftpFS) Close() error { s.c.Close(); return s.closer.Close() }

func (s *sftpFS) List(p string) ([]FileInfo, error) {
	entries, err := s.c.ReadDir(clean(p))
	if err != nil {
		return nil, err
	}
	out := make([]FileInfo, 0, len(entries))
	for _, e := range entries {
		out = append(out, info(e.Name(), path.Join(clean(p), e.Name()), e))
	}
	return out, nil
}

func (s *sftpFS) Stat(p string) (FileInfo, error) {
	fi, err := s.c.Stat(clean(p))
	if err != nil {
		return FileInfo{}, err
	}
	return info(path.Base(clean(p)), clean(p), fi), nil
}

func (s *sftpFS) Open(p string) (io.ReadCloser, error) { return s.c.Open(clean(p)) }

func (s *sftpFS) Write(p string, r io.Reader) error {
	p = clean(p)
	if err := s.c.MkdirAll(path.Dir(p)); err != nil {
		return err
	}
	f, err := s.c.Create(p + ".cfy-upload")
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		_ = s.c.Remove(p + ".cfy-upload")
		return err
	}
	f.Close()
	return s.c.PosixRename(p+".cfy-upload", p)
}

func (s *sftpFS) Mkdir(p string) error { return s.c.MkdirAll(clean(p)) }

func (s *sftpFS) Remove(p string) error {
	if clean(p) == "/" {
		return errors.New("refusing to delete the root directory")
	}
	return s.c.RemoveAll(clean(p))
}

func (s *sftpFS) Rename(from, to string) error { return s.c.PosixRename(clean(from), clean(to)) }

// openFS picks the best filesystem view for a local pod.
func (m *Module) openFS(ctx context.Context, p *Pod, rtm rt.Runtime) (podFS, error) {
	if p.Isolation == rt.IsolationVM {
		if sp, ok := rtm.(interface {
			SFTP(context.Context, string) (*sftp.Client, io.Closer, error)
		}); ok {
			c, closer, err := sp.SFTP(ctx, p.Name)
			if err != nil {
				return nil, api.E(http.StatusConflict, "unavailable", "%v", err)
			}
			return &sftpFS{c: c, closer: closer}, nil
		}
	}
	if root, err := rtm.RootFS(ctx, p.Name); err == nil {
		if fsys, err := newRootFS(root); err == nil {
			return fsys, nil
		}
	}
	if len(p.Volumes) == 0 {
		return nil, api.E(http.StatusConflict, "unavailable", "pod is not running and has no volumes")
	}
	return newVolumesFS(filepath.Join(m.podDir, p.Name), p.Volumes)
}

func (m *Module) withFS(w http.ResponseWriter, r *http.Request, fn func(*Pod, podFS) error) error {
	p, err := m.getPod(r)
	if err != nil {
		return err
	}
	rtm, handled, err := m.runtimeFor(w, r, p)
	if handled || err != nil {
		return err
	}
	fsys, err := m.openFS(r.Context(), p, rtm)
	if err != nil {
		return err
	}
	defer fsys.Close()
	return fn(p, fsys)
}

func fsErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return api.E(http.StatusNotFound, "not_found", "no such file or directory")
	case errors.Is(err, fs.ErrPermission):
		return api.E(http.StatusForbidden, "permission_denied", "permission denied")
	case strings.Contains(err.Error(), "escapes from parent") || strings.Contains(err.Error(), "path escapes"):
		return api.E(http.StatusBadRequest, "path_escape", "path leaves the pod filesystem")
	default:
		var ae *api.Err
		if errors.As(err, &ae) {
			return ae
		}
		return api.E(http.StatusBadRequest, "fs_error", "%v", err)
	}
}

func (m *Module) handleFilesList(w http.ResponseWriter, r *http.Request) error {
	p := clean(r.URL.Query().Get("path"))
	return m.withFS(w, r, func(_ *Pod, fsys podFS) error {
		items, err := fsys.List(p)
		if err != nil {
			return fsErr(err)
		}
		sort.Slice(items, func(i, j int) bool {
			if items[i].Dir != items[j].Dir {
				return items[i].Dir
			}
			return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
		})
		if items == nil {
			items = []FileInfo{}
		}
		_, isVol := fsys.(*volumesFS)
		api.OK(w, map[string]any{"path": p, "entries": items, "volumesOnly": isVol})
		return nil
	})
}

func (m *Module) handleFileDownload(w http.ResponseWriter, r *http.Request) error {
	p := clean(r.URL.Query().Get("path"))
	return m.withFS(w, r, func(_ *Pod, fsys podFS) error {
		st, err := fsys.Stat(p)
		if err != nil {
			return fsErr(err)
		}
		if st.Dir {
			return api.BadRequest("path is a directory")
		}
		f, err := fsys.Open(p)
		if err != nil {
			return fsErr(err)
		}
		defer f.Close()
		ct := mime.TypeByExtension(path.Ext(p))
		if ct == "" || r.URL.Query().Get("download") == "1" {
			ct = "application/octet-stream"
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Content-Length", fmt.Sprint(st.Size))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "sandbox")
		if r.URL.Query().Get("download") == "1" {
			w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(p)}))
		}
		_, _ = io.Copy(w, f)
		return nil
	})
}

// MaxUpload caps a single uploaded file.
const MaxUpload = 8 << 30

func (m *Module) handleFileUpload(w http.ResponseWriter, r *http.Request) error {
	p := clean(r.URL.Query().Get("path"))
	if p == "/" {
		return api.BadRequest("path is required")
	}
	return m.withFS(w, r, func(_ *Pod, fsys podFS) error {
		if err := fsys.Write(p, http.MaxBytesReader(w, r.Body, MaxUpload)); err != nil {
			return fsErr(err)
		}
		st, _ := fsys.Stat(p)
		api.OK(w, map[string]any{"file": st})
		return nil
	})
}

type pathReq struct {
	Path string `json:"path"`
	From string `json:"from"`
	To   string `json:"to"`
}

func (m *Module) handleMkdir(w http.ResponseWriter, r *http.Request) error {
	var req pathReq
	if err := api.Decode(r, &req); err != nil {
		return err
	}
	return m.withFS(w, r, func(_ *Pod, fsys podFS) error {
		if err := fsys.Mkdir(req.Path); err != nil {
			return fsErr(err)
		}
		api.OK(w, map[string]any{"ok": true})
		return nil
	})
}

func (m *Module) handleRename(w http.ResponseWriter, r *http.Request) error {
	var req pathReq
	if err := api.Decode(r, &req); err != nil {
		return err
	}
	return m.withFS(w, r, func(_ *Pod, fsys podFS) error {
		if err := fsys.Rename(req.From, req.To); err != nil {
			return fsErr(err)
		}
		api.OK(w, map[string]any{"ok": true})
		return nil
	})
}

func (m *Module) handleFileDelete(w http.ResponseWriter, r *http.Request) error {
	p := clean(r.URL.Query().Get("path"))
	return m.withFS(w, r, func(_ *Pod, fsys podFS) error {
		if err := fsys.Remove(p); err != nil {
			return fsErr(err)
		}
		api.OK(w, map[string]any{"ok": true})
		return nil
	})
}
