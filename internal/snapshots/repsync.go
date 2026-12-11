package snapshots

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Continuous replication copies a pod's volumes to a peer as a stream of
// changes. Files are compared by size, modification time and inode; changed
// files are read in 1 MiB chunks and only chunks whose hash differs from what
// the peer has are sent. The source remembers what the peer holds (the
// manifest) so a cycle needs no round trips.
//
// The stream is a sequence of frames: a 4-byte big-endian header length, a
// JSON header, then header.N bytes of payload. A file is sent as a "file"
// header, its changed chunks ("chunk" frames, in order), then "end".

const chunkSize = 1 << 20

type hash16 [16]byte

// repEntry is what the peer holds for one path.
type repEntry struct {
	Kind   byte // 'f' file, 'd' directory, 'l' symlink
	Mode   uint32
	UID    int
	GID    int
	Size   int64
	MTime  int64
	Ino    uint64
	Link   string
	Chunks []hash16
	// Racy: modified so close to when it was read that a later write in the
	// same timestamp tick could hide; always re-read.
	Racy bool
}

// repManifest is the source's record of the peer's copy.
type repManifest struct {
	Holder string
	Gen    int64
	Files  map[string]*repEntry
}

func (m *Module) manifestPath(pod string) string {
	return filepath.Join(m.repDir, "src", pod+".gob")
}

func (m *Module) loadManifest(pod string) *repManifest {
	man := &repManifest{Files: map[string]*repEntry{}}
	f, err := os.Open(m.manifestPath(pod))
	if err != nil {
		return man
	}
	defer f.Close()
	if gob.NewDecoder(bufio.NewReader(f)).Decode(man) != nil || man.Files == nil {
		return &repManifest{Files: map[string]*repEntry{}}
	}
	return man
}

func (m *Module) saveManifest(pod string, man *repManifest) error {
	p := m.manifestPath(pod)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.Create(p + ".part")
	if err != nil {
		return err
	}
	bw := bufio.NewWriter(f)
	if err := gob.NewEncoder(bw).Encode(man); err != nil {
		f.Close()
		return err
	}
	if err := bw.Flush(); err != nil {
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

func (man *repManifest) clone() *repManifest {
	c := &repManifest{Holder: man.Holder, Gen: man.Gen, Files: make(map[string]*repEntry, len(man.Files))}
	for k, v := range man.Files {
		e := *v
		c.Files[k] = &e
	}
	return c
}

// frameHeader describes one frame of the change stream.
type frameHeader struct {
	Op    string `json:"op"` // file, chunk, end, dir, link, del
	Path  string `json:"path,omitempty"`
	Mode  uint32 `json:"mode,omitempty"`
	UID   int    `json:"uid,omitempty"`
	GID   int    `json:"gid,omitempty"`
	MTime int64  `json:"mtime,omitempty"`
	Size  int64  `json:"size,omitempty"`
	Link  string `json:"link,omitempty"`
	I     int    `json:"i,omitempty"` // chunk index
	N     int    `json:"n,omitempty"` // payload bytes after the header
}

type frameWriter struct {
	w    io.Writer
	sent int64
}

func (fw *frameWriter) frame(h frameHeader, payload []byte) error {
	h.N = len(payload)
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(b)))
	if _, err := fw.w.Write(l[:]); err != nil {
		return err
	}
	if _, err := fw.w.Write(b); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := fw.w.Write(payload); err != nil {
			return err
		}
	}
	fw.sent += int64(4 + len(b) + len(payload))
	return nil
}

func readFrame(r io.Reader, buf []byte) (frameHeader, []byte, error) {
	var h frameHeader
	var l [4]byte
	if _, err := io.ReadFull(r, l[:]); err != nil {
		return h, nil, err
	}
	n := binary.BigEndian.Uint32(l[:])
	if n > 1<<20 {
		return h, nil, errors.New("frame header too large")
	}
	hb := make([]byte, n)
	if _, err := io.ReadFull(r, hb); err != nil {
		return h, nil, err
	}
	if err := json.Unmarshal(hb, &h); err != nil {
		return h, nil, err
	}
	if h.N < 0 || h.N > chunkSize {
		return h, nil, errors.New("frame payload too large")
	}
	if cap(buf) < h.N {
		buf = make([]byte, h.N)
	}
	buf = buf[:h.N]
	if _, err := io.ReadFull(r, buf); err != nil {
		return h, nil, err
	}
	return h, buf, nil
}

// diffPass walks the given roots under base and writes every difference
// from man to fw, updating man to match what was sent. Each root (a volume)
// is walked and read through an os.Root: the pod may swap a folder for a
// link to / mid-walk, and nothing outside its volume may be sent.
func diffPass(base string, roots []string, man *repManifest, fw *frameWriter) error {
	start := time.Now()
	seen := map[string]bool{}
	buf := make([]byte, chunkSize)
	for _, root := range roots {
		if _, err := os.Lstat(filepath.Join(base, filepath.FromSlash(root))); err != nil {
			continue
		}
		vol, err := os.OpenRoot(filepath.Join(base, filepath.FromSlash(root)))
		if err != nil {
			return err
		}
		err = fs.WalkDir(vol.FS(), ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil // removed while walking: picked up next time
				}
				return err
			}
			name := filepath.FromSlash(p)
			rel := root
			if p != "." {
				rel = root + "/" + p
			}
			fi, err := vol.Lstat(name)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			seen[rel] = true
			uid, gid, ino := fileIDs(fi)
			mode := uint32(fi.Mode().Perm() | fi.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky))
			old := man.Files[rel]
			switch {
			case fi.IsDir():
				if old != nil && old.Kind == 'd' && old.Mode == mode && old.UID == uid && old.GID == gid {
					return nil
				}
				if old != nil && old.Kind != 'd' {
					if err := fw.frame(frameHeader{Op: "del", Path: rel}, nil); err != nil {
						return err
					}
				}
				man.Files[rel] = &repEntry{Kind: 'd', Mode: mode, UID: uid, GID: gid}
				return fw.frame(frameHeader{Op: "dir", Path: rel, Mode: mode, UID: uid, GID: gid}, nil)
			case fi.Mode()&fs.ModeSymlink != 0:
				target, err := vol.Readlink(name)
				if err != nil {
					return nil
				}
				if old != nil && old.Kind == 'l' && old.Link == target && old.UID == uid && old.GID == gid {
					return nil
				}
				if old != nil && old.Kind == 'd' {
					if err := deleteUnder(man, rel, fw); err != nil {
						return err
					}
				}
				man.Files[rel] = &repEntry{Kind: 'l', Link: target, UID: uid, GID: gid}
				return fw.frame(frameHeader{Op: "link", Path: rel, Link: target, UID: uid, GID: gid}, nil)
			case fi.Mode().IsRegular():
				mt := fi.ModTime().UnixNano()
				if old != nil && old.Kind == 'f' && !old.Racy && old.Size == fi.Size() && old.MTime == mt && old.Ino == ino &&
					old.Mode == mode && old.UID == uid && old.GID == gid {
					return nil
				}
				if old != nil && old.Kind == 'd' {
					if err := deleteUnder(man, rel, fw); err != nil {
						return err
					}
					old = nil
				}
				if old != nil && old.Kind != 'f' {
					old = nil
				}
				e, err := sendFile(vol, name, rel, fi, mode, uid, gid, ino, old, buf, fw)
				if err != nil {
					if errors.Is(err, fs.ErrNotExist) {
						return nil
					}
					return err
				}
				e.Racy = time.Unix(0, e.MTime).After(start.Add(-2 * time.Second))
				man.Files[rel] = e
				return nil
			default:
				return nil // sockets, devices and pipes are not copied
			}
		})
		vol.Close()
		if err != nil {
			return err
		}
	}
	// Whatever the peer holds that is gone here, deepest first.
	var gone []string
	for p := range man.Files {
		if !seen[p] && underAny(p, roots) {
			gone = append(gone, p)
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(gone)))
	for _, p := range gone {
		if _, ok := man.Files[p]; !ok {
			continue
		}
		if err := fw.frame(frameHeader{Op: "del", Path: p}, nil); err != nil {
			return err
		}
		delete(man.Files, p)
	}
	return nil
}

func underAny(p string, roots []string) bool {
	for _, r := range roots {
		if p == r || strings.HasPrefix(p, r+"/") {
			return true
		}
	}
	// A volume that is no longer part of the pod.
	return strings.HasPrefix(p, "volumes/")
}

// deleteUnder removes a directory (and everything the manifest has under
// it) on the peer, for a path that is now a file or symlink.
func deleteUnder(man *repManifest, rel string, fw *frameWriter) error {
	for p := range man.Files {
		if strings.HasPrefix(p, rel+"/") {
			delete(man.Files, p)
		}
	}
	delete(man.Files, rel)
	return fw.frame(frameHeader{Op: "del", Path: rel}, nil)
}

// sendFile streams the chunks of a file that differ from what the peer has
// (old, nil for a new file). A file whose content and attributes turn out
// unchanged sends nothing (a "racy" file is often re-read for nothing).
func sendFile(vol *os.Root, name, rel string, fi os.FileInfo, mode uint32, uid, gid int, ino uint64, old *repEntry, buf []byte, fw *frameWriter) (*repEntry, error) {
	f, err := vol.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	e := &repEntry{Kind: 'f', Mode: mode, UID: uid, GID: gid, Size: fi.Size(), MTime: fi.ModTime().UnixNano(), Ino: ino}
	var prev []hash16
	if old != nil {
		prev = old.Chunks
	}
	started := false
	start := func() error {
		if started {
			return nil
		}
		started = true
		return fw.frame(frameHeader{Op: "file", Path: rel, Mode: mode, UID: uid, GID: gid, MTime: e.MTime, Size: e.Size}, nil)
	}
	var size int64
	for i := 0; ; i++ {
		n, err := io.ReadFull(f, buf)
		if n > 0 {
			sum := sha256.Sum256(buf[:n])
			var h hash16
			copy(h[:], sum[:16])
			e.Chunks = append(e.Chunks, h)
			size += int64(n)
			if i >= len(prev) || prev[i] != h {
				if err := start(); err != nil {
					return nil, err
				}
				if err := fw.frame(frameHeader{Op: "chunk", I: i}, buf[:n]); err != nil {
					return nil, err
				}
			}
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	// The file may have grown or shrunk while it was read: record what was sent.
	e.Size = size
	if old == nil || size != old.Size || mode != old.Mode || uid != old.UID || gid != old.GID {
		if err := start(); err != nil {
			return nil, err
		}
	}
	if started {
		if err := fw.frame(frameHeader{Op: "end", Size: size}, nil); err != nil {
			return nil, err
		}
	}
	return e, nil
}

// cleanRel validates a path from the change stream: relative, inside a
// volume, without "..".
func cleanRel(p string) (string, error) {
	c := path.Clean(p)
	if c != p || !strings.HasPrefix(c, "volumes/") || strings.Contains(c, "..") || strings.HasPrefix(c, "/") {
		return "", fmt.Errorf("bad path %q", p)
	}
	return c, nil
}
