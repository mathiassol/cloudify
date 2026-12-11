package snapshots

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

// linkFixture makes a pod folder whose data volume holds a link to a host
// folder with a secret in it. It skips where links cannot be made.
func linkFixture(t *testing.T) (pod, secret string) {
	t.Helper()
	tmp := t.TempDir()
	pod, secret = filepath.Join(tmp, "pod"), filepath.Join(tmp, "host")
	write(t, filepath.Join(secret, "key"), []byte("HOSTSECRET"))
	write(t, filepath.Join(pod, "volumes", "data", "ok.txt"), []byte("fine"))
	if err := os.Symlink(secret, filepath.Join(pod, "volumes", "data", "out")); err != nil {
		t.Skip("symlinks are not available here:", err)
	}
	return pod, secret
}

// TestAddTreeKeepsLinks: a link in a volume is archived as a link; what it
// points to never ends up in the snapshot.
func TestAddTreeKeepsLinks(t *testing.T) {
	pod, secret := linkFixture(t)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := addTree(tw, filepath.Join(pod, "volumes", "data"), "volumes/data"); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	if bytes.Contains(buf.Bytes(), []byte("HOSTSECRET")) {
		t.Fatal("a host file was archived")
	}
	tr := tar.NewReader(&buf)
	found := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Name == "volumes/data/out" && h.Typeflag == tar.TypeSymlink && h.Linkname == secret {
			found = true
		}
		if strings.HasPrefix(h.Name, "volumes/data/out/") {
			t.Fatalf("archived through the link: %s", h.Name)
		}
	}
	if !found {
		t.Fatal("the link itself is missing")
	}

	// The replica stream does the same.
	var stream bytes.Buffer
	zw, _ := zstd.NewWriter(&stream)
	man := &repManifest{Files: map[string]*repEntry{}}
	if err := diffPass(pod, []string{"volumes/data"}, man, &frameWriter{w: zw}); err != nil {
		t.Fatal(err)
	}
	zw.Close()
	if man.Files["volumes/data/out"] == nil || man.Files["volumes/data/out"].Kind != 'l' || man.Files["volumes/data/out/key"] != nil {
		t.Fatalf("replica manifest: %+v", man.Files)
	}
}

// TestExtractLinkThenFile: an archive with a link and then an entry under
// it must not write outside the pod's folder.
func TestExtractLinkThenFile(t *testing.T) {
	tmp := t.TempDir()
	outside := filepath.Join(tmp, "outside")
	_ = os.MkdirAll(outside, 0o755)
	if err := os.Symlink(outside, filepath.Join(tmp, "probe")); err != nil {
		t.Skip("symlinks are not available here:", err)
	}
	archive := filepath.Join(tmp, "s.tar.zst")
	f, _ := os.Create(archive)
	zw, _ := zstd.NewWriter(f)
	tw := tar.NewWriter(zw)
	_ = tw.WriteHeader(&tar.Header{Name: "volumes/data/x", Typeflag: tar.TypeSymlink, Linkname: outside})
	_ = tw.WriteHeader(&tar.Header{Name: "volumes/data/x/evil", Typeflag: tar.TypeReg, Mode: 0o644, Size: 4})
	_, _ = tw.Write([]byte("evil"))
	tw.Close()
	zw.Close()
	f.Close()
	if err := extract(archive, filepath.Join(tmp, "pod")); err == nil {
		t.Error("writing through a link should fail")
	}
	if _, err := os.Stat(filepath.Join(outside, "evil")); err == nil {
		t.Fatal("an entry was written outside the pod's folder")
	}
}

// TestApplyLinkThenFile: a change stream that makes a link and then writes
// under it must not write outside the replica.
func TestApplyLinkThenFile(t *testing.T) {
	m := &Module{repDir: t.TempDir()}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(m.repDir, "probe")); err != nil {
		t.Skip("symlinks are not available here:", err)
	}
	if _, err := m.beginReplica("web", 0); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"dir", "file", "link"} {
		var buf bytes.Buffer
		zw, _ := zstd.NewWriter(&buf)
		fw := &frameWriter{w: zw}
		_ = fw.frame(frameHeader{Op: "link", Path: "volumes/data/x", Link: outside}, nil)
		switch op {
		case "dir":
			_ = fw.frame(frameHeader{Op: "dir", Path: "volumes/data/x/evil", Mode: 0o755}, nil)
		case "file":
			_ = fw.frame(frameHeader{Op: "file", Path: "volumes/data/x/evil", Mode: 0o644, Size: 4}, nil)
			_ = fw.frame(frameHeader{Op: "chunk", I: 0}, []byte("evil"))
			_ = fw.frame(frameHeader{Op: "end", Size: 4}, nil)
		case "link":
			_ = fw.frame(frameHeader{Op: "link", Path: "volumes/data/x/evil", Link: "/"}, nil)
		}
		zw.Close()
		if err := m.applyReplica("web", &buf); err == nil {
			t.Errorf("%s under a link accepted", op)
		}
		if _, err := os.Lstat(filepath.Join(outside, "evil")); err == nil {
			t.Fatalf("%s written outside the replica", op)
		}
	}
}
