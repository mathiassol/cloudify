package rt

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestNoFollowHelpers(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret")
	_ = os.WriteFile(secret, []byte("host file\n"), 0o600)
	vol := filepath.Join(dir, "vol")
	_ = os.Mkdir(vol, 0o755)

	// A regular file in the place of the console pipe is refused.
	plain := filepath.Join(dir, "stdin")
	_ = os.WriteFile(plain, nil, 0o644)
	if _, err := OpenPipe(plain); !errors.Is(err, ErrNotPipe) {
		t.Fatalf("console pipe: %v", err)
	}

	if runtime.GOOS == "windows" {
		t.Skip("pods run on Linux servers; Windows has no O_NOFOLLOW")
	}
	link := filepath.Join(dir, "console.log")
	if err := os.Symlink(secret, link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if _, err := OpenNoFollow(link, os.O_RDONLY, 0); err == nil {
		t.Fatal("a log link was followed")
	}
	if err := AppendFile(link, plain); err == nil {
		t.Fatal("appended through a link")
	}
	if _, err := OpenPipe(link); err == nil {
		t.Fatal("a console link was followed")
	}

	// The install marker replaces a link the pod left under its name.
	if err := os.Symlink(secret, filepath.Join(vol, InstalledMarker)); err != nil {
		t.Fatal(err)
	}
	if err := WriteInstalledMarker(vol, []byte("done\n")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(secret); string(b) != "host file\n" {
		t.Fatalf("the marker was written through a link: %q", b)
	}
	if fi, err := os.Lstat(filepath.Join(vol, InstalledMarker)); err != nil || !fi.Mode().IsRegular() || !Installed(vol) {
		t.Fatalf("marker: %v %v", fi, err)
	}
}
