package snapshots

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// TestPathOnlyNames: archive paths are built from names only; anything a
// peer or a record could use to leave the snapshot folder is refused.
func TestPathOnlyNames(t *testing.T) {
	m := &Module{dir: t.TempDir()}
	p, err := m.path("web", "01jabc")
	if err != nil || p != filepath.Join(m.dir, "web", "01jabc.tar.zst") {
		t.Fatalf("valid names: %q %v", p, err)
	}
	for _, c := range [][2]string{
		{"..", "x"}, {"../etc", "x"}, {"web", "../../x"}, {"web", `..\..\x`},
		{"web", "a/b"}, {"", "x"}, {"web", ""}, {"Web", "x"}, {"web", "."},
	} {
		if p, err := m.path(c[0], c[1]); err == nil {
			t.Errorf("path(%q, %q) = %q, want an error", c[0], c[1], p)
		}
	}
}

func specJSON(t *testing.T, p pods.Pod) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestPrepareRefusesBadRecords: a snapshot record (it may come from the
// server a pod moves from) whose names could lead out of the pod's folder
// is refused before anything is removed or written.
func TestPrepareRefusesBadRecords(t *testing.T) {
	tmp := t.TempDir()
	m := &Module{dir: filepath.Join(tmp, "snapshots"), podDir: filepath.Join(tmp, "pods")}
	victim := filepath.Join(tmp, "victim")
	write(t, filepath.Join(victim, "keep"), []byte("x"))
	// The archive is here, so only the names stand between a bad record
	// and the removal of its volumes (pods/web/volumes/../../../victim).
	write(t, filepath.Join(m.dir, "web", "01jabc.tar.zst"), nil)

	good := pods.Pod{}
	good.Name = "web"
	escape := good
	escape.Volumes = []rt.Volume{{Name: "../../../victim", Path: "/data"}}
	other := good
	other.Name = "../victim"

	for name, s := range map[string]Snapshot{
		"pod":    {ID: "01jabc", Pod: "../victim", Spec: specJSON(t, good)},
		"id":     {ID: "../x", Pod: "web", Spec: specJSON(t, good)},
		"volume": {ID: "01jabc", Pod: "web", Spec: specJSON(t, escape)},
		"spec":   {ID: "01jabc", Pod: "web", Spec: specJSON(t, other)},
	} {
		if _, err := m.prepare(context.Background(), s); err == nil {
			t.Errorf("%s: prepare accepted %+v", name, s)
		}
	}
	if _, err := os.Stat(filepath.Join(victim, "keep")); err != nil {
		t.Fatal("a folder outside the pod's was touched:", err)
	}
}

// TestDiscardSkipsBadNames: discarding a failed move never removes a
// folder named by an unchecked entry.
func TestDiscardSkipsBadNames(t *testing.T) {
	tmp := t.TempDir()
	m := &Module{dir: filepath.Join(tmp, "snapshots"), podDir: filepath.Join(tmp, "pods")}
	victim := filepath.Join(tmp, "victim")
	write(t, filepath.Join(victim, "keep"), []byte("x"))
	// m.pods is nil: reaching the lookup for this entry would panic.
	m.discard([]Snapshot{{ID: "01jabc", Pod: "../victim"}, {ID: "../../victim", Pod: "web/.."}})
	if _, err := os.Stat(filepath.Join(victim, "keep")); err != nil {
		t.Fatal("discard removed a folder outside the pods' folder:", err)
	}
}

// TestPromoteRefusesBadName: starting a held copy needs a pod name.
func TestPromoteRefusesBadName(t *testing.T) {
	tmp := t.TempDir()
	m := &Module{repDir: filepath.Join(tmp, "replication"), podDir: filepath.Join(tmp, "pods")}
	// A copy's metadata where the path leads (held/../../x): without the
	// check Promote reads it and goes on to the (nil) pods module.
	write(t, filepath.Join(tmp, "x", "current", "meta.json"), []byte(`{"pod":"x"}`))
	_, err := m.Promote(context.Background(), "../../x", "test", true)
	if err == nil {
		t.Fatal("Promote accepted a path as a pod name")
	}
}
