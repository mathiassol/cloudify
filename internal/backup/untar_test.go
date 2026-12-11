package backup

import (
	"archive/tar"
	"os"
	"path/filepath"
	"testing"
)

// TestUntarSymlinkStaysInside: a symlink in the pod's base backup must not
// let a later entry (or the recovery settings) land outside the data folder.
func TestUntarSymlinkStaysInside(t *testing.T) {
	tmp := t.TempDir()
	outside := filepath.Join(tmp, "outside")
	data := filepath.Join(tmp, "data")
	for _, d := range []string{outside, data} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(tmp, "probe")); err != nil {
		t.Skip("symlinks are not available here:", err)
	}
	file := filepath.Join(tmp, "base.tar")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	add := func(h *tar.Header, body string) {
		h.Size = int64(len(body))
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	add(&tar.Header{Name: "ok/PG_VERSION", Typeflag: tar.TypeReg, Mode: 0o600}, "17")
	add(&tar.Header{Name: "x", Typeflag: tar.TypeSymlink, Linkname: outside}, "")
	add(&tar.Header{Name: "postgresql.auto.conf", Typeflag: tar.TypeSymlink, Linkname: filepath.Join(outside, "conf")}, "")
	add(&tar.Header{Name: "x/evil", Typeflag: tar.TypeReg, Mode: 0o644}, "evil")
	tw.Close()
	f.Close()

	root, err := os.OpenRoot(data)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, _, err := untar(file, root); err == nil {
		t.Error("writing through a link that leaves the folder should fail")
	}
	if _, err := os.Stat(filepath.Join(outside, "evil")); err == nil {
		t.Fatal("an entry was written outside the data folder")
	}
	if b, err := os.ReadFile(filepath.Join(data, "ok", "PG_VERSION")); err != nil || string(b) != "17" {
		t.Errorf("regular entry: %q %v", b, err)
	}
	// The recovery settings are appended through the root too: a link out of
	// the folder is refused.
	if f, err := root.OpenFile("postgresql.auto.conf", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		f.Close()
		t.Fatal("appending through a link out of the folder should fail")
	}
	if _, err := os.Stat(filepath.Join(outside, "conf")); err == nil {
		t.Fatal("the settings file was created outside the data folder")
	}
}
