package pods

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/hardware"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

func TestFilesPathEscape(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("nope"), 0o644)
	os.MkdirAll(filepath.Join(dir, "data"), 0o755)
	os.WriteFile(filepath.Join(dir, "data", "ok.txt"), []byte("hi"), 0o644)
	if runtime.GOOS != "windows" {
		os.Symlink(outside, filepath.Join(dir, "data", "evil"))
	}
	fsys, err := newRootFS(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer fsys.Close()
	// ".." is normalised away and stays inside the root.
	f, err := fsys.Open("/../../data/ok.txt")
	if err != nil {
		t.Fatalf("normalised path failed: %v", err)
	}
	b, _ := io.ReadAll(f)
	f.Close()
	if string(b) != "hi" {
		t.Fatalf("got %q", b)
	}
	if runtime.GOOS != "windows" {
		if _, err := fsys.Open("/data/evil/secret.txt"); err == nil {
			t.Fatal("symlink escape allowed")
		}
		if err := fsys.Write("/data/evil/pwn.txt", strings.NewReader("x")); err == nil {
			t.Fatal("write through escaping symlink allowed")
		}
		if _, err := os.Stat(filepath.Join(outside, "pwn.txt")); err == nil {
			t.Fatal("file written outside root")
		}
	}
	if err := fsys.Remove("/"); err == nil {
		t.Fatal("removing root allowed")
	}
	if err := fsys.Write("/data/new/dir/file.txt", strings.NewReader("content")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "data", "new", "dir", "file.txt")); string(b) != "content" {
		t.Fatalf("write: %q", b)
	}
}

func TestVolumesFS(t *testing.T) {
	podDir := t.TempDir()
	v, err := newVolumesFS(podDir, []rt.Volume{{Name: "data", Path: "/data"}, {Name: "cfg", Path: "/etc/app"}})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	root, err := v.List("/")
	if err != nil || len(root) != 2 {
		t.Fatalf("root listing: %v %v", root, err)
	}
	if err := v.Write("/data/world/level.dat", strings.NewReader("lvl")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(podDir, "volumes", "data", "world", "level.dat")); string(b) != "lvl" {
		t.Fatal("volume write landed in wrong place")
	}
	if _, err := v.List("/usr"); err == nil {
		t.Fatal("non-volume path accessible")
	}
	if err := v.Rename("/data/world/level.dat", "/etc/app/x"); err == nil {
		t.Fatal("cross-volume rename allowed")
	}
}

func node(id string, memMB int, online bool, vm bool) nodes.Node {
	n := nodes.Node{ID: id, Name: id, Hardware: hardware.Info{MemoryMB: memMB, Runtimes: hardware.Runtimes{Container: true, Sandbox: true, VM: vm}}}
	if online {
		n.LastSeen = time.Now()
	}
	return n
}

func TestSchedulerPrefersFreeMemory(t *testing.T) {
	ns := []nodes.Node{node("a", 16000, true, false), node("b", 32000, true, false), node("c", 64000, false, false)}
	got, err := Pick(Spec{Isolation: rt.IsolationContainer}, ns, map[string]int{"b": 20000}, time.Now())
	if err != nil || got != "a" {
		t.Fatalf("got %s %v (b has 12000 free after reservations, a 16000, c offline)", got, err)
	}
}

func TestSchedulerVMNeedsKVM(t *testing.T) {
	ns := []nodes.Node{node("a", 64000, true, false), node("b", 8000, true, true)}
	got, err := Pick(Spec{Isolation: rt.IsolationVM}, ns, nil, time.Now())
	if err != nil || got != "b" {
		t.Fatalf("got %s %v", got, err)
	}
	if _, err := Pick(Spec{Isolation: rt.IsolationVM, Node: "a"}, ns, nil, time.Now()); err == nil {
		t.Fatal("explicit non-KVM node accepted for vm")
	}
	if _, err := Pick(Spec{Isolation: rt.IsolationVM}, ns[:1], nil, time.Now()); err == nil {
		t.Fatal("expected no_node")
	}
}

func TestSpecNormalize(t *testing.T) {
	s := Spec{Name: "MC", Image: "itzg/minecraft-server", Volumes: []rt.Volume{{Path: "/data/"}}, Ports: []rt.Port{{Port: 25565}}}
	if err := s.Normalize(); err != nil {
		t.Fatal(err)
	}
	if s.Name != "mc" || s.Volumes[0].Name != "data" || s.Volumes[0].Path != "/data" || s.Ports[0].Protocol != "tcp" || s.Restart != RestartAlways {
		t.Fatalf("%+v", s)
	}
	bad := []Spec{
		{Name: "a_b", Image: "x"},
		{Name: "ok", Image: "x", Volumes: []rt.Volume{{Name: "r", Path: "/"}}},
		{Name: "ok", Image: "x", Ports: []rt.Port{{Port: 70000}}},
		{Name: "ok"},
		{Name: "ok", Image: "x", Isolation: "docker"},
	}
	for _, b := range bad {
		if err := b.Normalize(); err == nil {
			t.Errorf("accepted invalid spec %+v", b)
		}
	}
	vm := Spec{Name: "vm1", Isolation: rt.IsolationVM}
	if err := vm.Normalize(); err != nil || vm.Image != "ubuntu-24.04" || vm.MemoryMB != 2048 || vm.DiskGB != 20 {
		t.Fatalf("vm defaults: %+v %v", vm, err)
	}
}
