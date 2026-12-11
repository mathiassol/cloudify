package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// TestHostPathOfStaysInVolume: the path comes from the pod (PGDATA, or the
// folder its database reports); ".." in it never leads out of the volume.
func TestHostPathOfStaysInVolume(t *testing.T) {
	p := pods.Pod{Name: "db", Volumes: []rt.Volume{{Name: "pg", Path: "/var/lib/postgresql"}, {Name: "../../evil", Path: "/evil"}}}
	for _, in := range []string{
		"/var/lib/postgresql/../../../etc", "/var/lib/postgresql/data/../../../../etc",
		"/var/lib/postgresql/..", "var/lib/postgresql/data", "", "/evil/x",
	} {
		if got := hostPathOf("/srv/pods", p, in); got != "" {
			t.Errorf("hostPathOf(%q) = %q, want none", in, got)
		}
	}
	// Resolved as in the pod: still inside the volume.
	if got := hostPathOf("/srv/pods", p, "/var/lib/postgresql/data/../16/main/"); got != filepath.Join("/srv/pods", "db", "volumes", "pg", "16", "main") {
		t.Errorf("cleaned sub path: %q", got)
	}
}

// TestPlainName: binary log names come from the pod's database.
func TestPlainName(t *testing.T) {
	for s, want := range map[string]bool{
		"mysql-bin.000001": true, "binlog.000004": true,
		"": false, ".": false, "..": false, "../x": false, "a/b": false, `..\x`: false, "/etc/passwd": false,
	} {
		if got := plainName(s); got != want {
			t.Errorf("plainName(%q) = %v", s, got)
		}
	}
}

// TestCopyFileStaysInRoots: a change-log file is read and written through
// roots; a link in the pod's volume or a ".." in a name cannot reach the
// server's files.
func TestCopyFileStaysInRoots(t *testing.T) {
	tmp := t.TempDir()
	vols, out, host := filepath.Join(tmp, "volumes"), filepath.Join(tmp, "pitr"), filepath.Join(tmp, "host")
	for _, d := range []string{filepath.Join(vols, "data"), out, host} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(vols, "data", "bin.000001"), []byte("log"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(host, "secret"), []byte("HOST"), 0o600); err != nil {
		t.Fatal(err)
	}
	from, err := os.OpenRoot(vols)
	if err != nil {
		t.Fatal(err)
	}
	defer from.Close()
	to, err := os.OpenRoot(out)
	if err != nil {
		t.Fatal(err)
	}
	defer to.Close()
	if err := copyFile(from, filepath.Join("data", "bin.000001"), to, "bin.000001"); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "bin.000001")); err != nil || string(b) != "log" {
		t.Fatalf("copy: %q %v", b, err)
	}
	if err := copyFile(from, filepath.Join("..", "host", "secret"), to, "x"); err == nil {
		t.Error("read a file outside the volumes")
	}
	if err := copyFile(from, filepath.Join("data", "bin.000001"), to, filepath.Join("..", "host", "secret")); err == nil {
		t.Error("wrote a file outside the change-log folder")
	}
	if b, _ := os.ReadFile(filepath.Join(host, "secret")); string(b) != "HOST" {
		t.Fatalf("host file changed: %q", b)
	}
	if err := os.Symlink(host, filepath.Join(vols, "data", "link")); err != nil {
		t.Log("symlinks are not available here:", err)
		return
	}
	if err := copyFile(from, filepath.Join("data", "link", "secret"), to, "y"); err == nil {
		t.Error("followed a link out of the volumes")
	}
}

// TestRestoreRefusesBadTarget: the target becomes the pod's folder.
func TestRestoreRefusesBadTarget(t *testing.T) {
	m := &Module{} // no stores: getting past the check would panic
	if err := m.restore(context.Background(), &Run{}, RestoreInput{Pod: "db"}, "../../x"); err == nil {
		t.Fatal("restore accepted a path as the pod name")
	}
}
