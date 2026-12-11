package snapshots

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// The server holding a replica keeps it under replication/held/<pod>:
//
//	current/    the last complete copy (volumes/<name>/...)
//	next/       the copy being built: a hard-linked clone of current that
//	            changed files replace (never modify in place, current shares
//	            the inodes)
//
// Each copy holds its generation (gen) and the pod spec and sealed secrets
// of that generation (meta.json) next to volumes/, so they always match.
//
// Commit swaps next into current, so current is always one consistent
// point in time.

// ReplicaMeta is stored with each replica generation.
type ReplicaMeta struct {
	Pod      string            `json:"pod"`
	Source   string            `json:"source"`
	Gen      int64             `json:"gen"`
	TakenAt  time.Time         `json:"takenAt"`
	Spec     json.RawMessage   `json:"spec"`
	Secrets  []json.RawMessage `json:"secrets,omitempty"`
	Bytes    int64             `json:"bytes"`
	Isolated bool              `json:"isolated,omitempty"`
}

func (m *Module) heldDir(pod string) string { return filepath.Join(m.repDir, "held", pod) }

func (m *Module) heldGen(pod string) int64 {
	b, err := os.ReadFile(filepath.Join(m.heldDir(pod), "current", "gen"))
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return n
}

func (m *Module) heldMeta(pod string) (ReplicaMeta, bool) {
	var meta ReplicaMeta
	b, err := os.ReadFile(filepath.Join(m.heldDir(pod), "current", "meta.json"))
	if err != nil || json.Unmarshal(b, &meta) != nil {
		return meta, false
	}
	return meta, true
}

// beginReplica prepares next. It continues from current when the source's
// generation matches; otherwise it starts empty (fresh tells the source to
// send everything).
func (m *Module) beginReplica(pod string, gen int64) (fresh bool, err error) {
	dir := m.heldDir(pod)
	next := filepath.Join(dir, "next")
	if err := os.RemoveAll(next); err != nil {
		return false, err
	}
	if err := os.MkdirAll(next, 0o700); err != nil {
		return false, err
	}
	if gen == 0 || gen != m.heldGen(pod) {
		return true, nil
	}
	if _, err := os.Stat(filepath.Join(dir, "current", "volumes")); err != nil {
		return false, nil // a copy of a pod whose volumes were empty
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false, err
	}
	defer root.Close()
	return false, linkTree(root, filepath.Join("current", "volumes"), filepath.Join("next", "volumes"))
}

// linkTree clones src into dst (both inside root) with hard links
// (directories and symlinks are recreated). The copy holds the pod's links:
// working through root means none of them is ever followed out.
func linkTree(root *os.Root, src, dst string) error {
	return fs.WalkDir(root.FS(), filepath.ToSlash(src), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		from := filepath.FromSlash(p)
		rel, _ := filepath.Rel(src, from)
		t := filepath.Join(dst, rel)
		fi, err := root.Lstat(from)
		if err != nil {
			return err
		}
		uid, gid, _ := fileIDs(fi)
		switch {
		case fi.IsDir():
			if err := root.MkdirAll(t, 0o700); err != nil {
				return err
			}
			_ = root.Chmod(t, fi.Mode().Perm()|fi.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky))
			lchown(root, t, uid, gid)
		case fi.Mode()&fs.ModeSymlink != 0:
			l, err := root.Readlink(from)
			if err != nil {
				return err
			}
			if err := root.Symlink(l, t); err != nil {
				return err
			}
			lchown(root, t, uid, gid)
		case fi.Mode().IsRegular():
			return root.Link(from, t)
		}
		return nil
	})
}

// applyReplica applies a (zstd-compressed) change stream to next.
func (m *Module) applyReplica(pod string, body io.Reader) error {
	next := filepath.Join(m.heldDir(pod), "next")
	if _, err := os.Stat(next); err != nil {
		return errors.New("no replication cycle in progress")
	}
	// The stream mirrors the pod's files, links included: every write goes
	// through a root so no later entry can be written through a link.
	root, err := os.OpenRoot(next)
	if err != nil {
		return err
	}
	defer root.Close()
	zr, err := zstd.NewReader(body)
	if err != nil {
		return err
	}
	defer zr.Close()
	buf := make([]byte, chunkSize)
	var cur *fileBuild
	defer func() {
		if cur != nil {
			cur.abort()
		}
	}()
	for {
		h, payload, err := readFrame(zr, buf)
		if errors.Is(err, io.EOF) {
			if cur != nil {
				return errors.New("stream ended inside a file")
			}
			return nil
		}
		if err != nil {
			return err
		}
		switch h.Op {
		case "chunk":
			if cur == nil {
				return errors.New("chunk outside a file")
			}
			if err := cur.chunk(h.I, payload); err != nil {
				return err
			}
			continue
		case "end":
			if cur == nil {
				return errors.New("end outside a file")
			}
			err := cur.finish(h.Size)
			cur = nil
			if err != nil {
				return err
			}
			continue
		}
		if cur != nil {
			return errors.New("file not ended")
		}
		rel, err := cleanRel(h.Path)
		if err != nil {
			return err
		}
		t := filepath.FromSlash(rel)
		switch h.Op {
		case "dir":
			if fi, err := root.Lstat(t); err == nil && !fi.IsDir() {
				_ = root.Remove(t)
			}
			if err := root.MkdirAll(t, 0o700); err != nil {
				return err
			}
			_ = root.Chmod(t, fs.FileMode(h.Mode).Perm()|fs.FileMode(h.Mode)&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky))
			lchown(root, t, h.UID, h.GID)
		case "link":
			_ = root.RemoveAll(t)
			if err := root.MkdirAll(filepath.Dir(t), 0o700); err != nil {
				return err
			}
			if err := root.Symlink(h.Link, t); err != nil {
				return err
			}
			lchown(root, t, h.UID, h.GID)
		case "del":
			if err := root.RemoveAll(t); err != nil {
				return err
			}
		case "file":
			if cur, err = newFileBuild(root, t, h); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unknown op %q", h.Op)
		}
	}
}

// fileBuild writes a new version of a file: changed chunks from the stream,
// the rest from the previous version.
type fileBuild struct {
	root    *os.Root
	path    string // inside root
	tmpName string // inside root
	h       frameHeader
	tmp     *os.File
	base    *os.File // previous version (may be nil)
	next    int      // next chunk index to write
	buf     []byte
}

func newFileBuild(root *os.Root, t string, h frameHeader) (*fileBuild, error) {
	if err := root.MkdirAll(filepath.Dir(t), 0o700); err != nil {
		return nil, err
	}
	fb := &fileBuild{root: root, path: t, h: h, buf: make([]byte, chunkSize)}
	if fi, err := root.Lstat(t); err == nil {
		if fi.Mode().IsRegular() {
			if fb.base, err = root.Open(t); err != nil {
				return nil, err
			}
		} else if err := root.RemoveAll(t); err != nil {
			return nil, err
		}
	}
	for i := 0; ; i++ {
		fb.tmpName = filepath.Join(filepath.Dir(t), ".cfy-rep-"+strconv.FormatUint(rand.Uint64(), 36))
		tmp, err := root.OpenFile(fb.tmpName, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			fb.tmp = tmp
			return fb, nil
		}
		if !errors.Is(err, fs.ErrExist) || i == 9 {
			fb.abort()
			return nil, err
		}
	}
}

// copyBase copies unchanged chunks [fb.next, upto) from the previous version.
func (fb *fileBuild) copyBase(upto int, size int64) error {
	for ; fb.next < upto; fb.next++ {
		off := int64(fb.next) * chunkSize
		n := int64(chunkSize)
		if size >= 0 && off+n > size {
			n = size - off
		}
		if n <= 0 {
			break
		}
		if fb.base == nil {
			return fmt.Errorf("%s: chunk %d missing and no previous version", fb.h.Path, fb.next)
		}
		got, err := fb.base.ReadAt(fb.buf[:n], off)
		if int64(got) != n {
			return fmt.Errorf("%s: previous version too short at chunk %d: %v", fb.h.Path, fb.next, err)
		}
		if _, err := fb.tmp.WriteAt(fb.buf[:n], off); err != nil {
			return err
		}
	}
	return nil
}

func (fb *fileBuild) chunk(i int, data []byte) error {
	if i < fb.next {
		return errors.New("chunks out of order")
	}
	if err := fb.copyBase(i, -1); err != nil {
		return err
	}
	if _, err := fb.tmp.WriteAt(data, int64(i)*chunkSize); err != nil {
		return err
	}
	fb.next = i + 1
	return nil
}

func (fb *fileBuild) finish(size int64) error {
	chunks := int((size + chunkSize - 1) / chunkSize)
	if err := fb.copyBase(chunks, size); err != nil {
		fb.abort()
		return err
	}
	if err := fb.tmp.Truncate(size); err != nil {
		fb.abort()
		return err
	}
	if err := fb.tmp.Close(); err != nil {
		fb.abort()
		return err
	}
	if fb.base != nil {
		fb.base.Close()
	}
	name := fb.tmpName
	_ = fb.root.Chmod(name, fs.FileMode(fb.h.Mode).Perm()|fs.FileMode(fb.h.Mode)&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky))
	lchown(fb.root, name, fb.h.UID, fb.h.GID)
	mt := time.Unix(0, fb.h.MTime)
	_ = fb.root.Chtimes(name, mt, mt)
	return fb.root.Rename(name, fb.path)
}

func (fb *fileBuild) abort() {
	if fb.tmp != nil {
		fb.tmp.Close()
		_ = fb.root.Remove(fb.tmpName)
	}
	if fb.base != nil {
		fb.base.Close()
	}
}

// commitReplica makes next the current copy.
func (m *Module) commitReplica(pod string, meta ReplicaMeta) error {
	dir := m.heldDir(pod)
	next := filepath.Join(dir, "next")
	if _, err := os.Stat(next); err != nil {
		return errors.New("no replication cycle in progress")
	}
	b, _ := json.Marshal(meta)
	if err := writeFileSync(filepath.Join(next, "meta.json"), b); err != nil {
		return err
	}
	if err := writeFileSync(filepath.Join(next, "gen"), []byte(strconv.FormatInt(meta.Gen, 10))); err != nil {
		return err
	}
	cur, old := filepath.Join(dir, "current"), filepath.Join(dir, "old")
	_ = os.RemoveAll(old)
	if _, err := os.Stat(cur); err == nil {
		if err := os.Rename(cur, old); err != nil {
			return err
		}
	}
	if err := os.Rename(next, cur); err != nil {
		return err
	}
	return os.RemoveAll(old)
}

// dropReplica deletes a held replica.
func (m *Module) dropReplica(pod string) error { return os.RemoveAll(m.heldDir(pod)) }

// recoverHeld finishes a commit interrupted between its two renames.
func (m *Module) recoverHeld() {
	ents, _ := os.ReadDir(filepath.Join(m.repDir, "held"))
	for _, e := range ents {
		dir := filepath.Join(m.repDir, "held", e.Name())
		cur, old := filepath.Join(dir, "current"), filepath.Join(dir, "old")
		if _, err := os.Stat(cur); err != nil {
			if _, err := os.Stat(old); err == nil {
				_ = os.Rename(old, cur) // the swap never completed: keep the previous copy
			}
		}
		_ = os.RemoveAll(old)
	}
}

func writeFileSync(p string, b []byte) error {
	f, err := os.Create(p + ".part")
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	f.Close()
	return os.Rename(p+".part", p)
}
