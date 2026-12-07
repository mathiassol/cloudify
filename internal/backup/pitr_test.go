package backup

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

func TestBinlogPosition(t *testing.T) {
	dir := t.TempDir()
	for name, head := range map[string]string{
		"mysql8.sql":  "-- MySQL dump\n--\n-- Position to start replication or point-in-time recovery from\n--\n\n-- CHANGE REPLICATION SOURCE TO SOURCE_LOG_FILE='binlog.000004', SOURCE_LOG_POS=157;\n",
		"mariadb.sql": "-- MariaDB dump\n-- CHANGE MASTER TO MASTER_LOG_FILE='mysql-bin.000002', MASTER_LOG_POS=342;\n",
	} {
		p := filepath.Join(dir, name)
		_ = os.WriteFile(p, []byte(head+"CREATE TABLE t (i int);\n"), 0o600)
		f, pos, err := binlogPosition(p)
		if err != nil || f == "" || pos == 0 {
			t.Errorf("%s: %q %d %v", name, f, pos, err)
		}
	}
	p := filepath.Join(dir, "none.sql")
	_ = os.WriteFile(p, []byte("CREATE TABLE t (i int);\n"), 0o600)
	if _, _, err := binlogPosition(p); err == nil {
		t.Error("a dump without a position was accepted")
	}
}

func TestPITRPick(t *testing.T) {
	base := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	snaps := []Snapshot{{ID: "a", Time: base}, {ID: "b", Time: base.Add(2 * time.Hour)}, {ID: "c", Time: base.Add(4 * time.Hour)}}
	for target, want := range map[time.Duration]string{3 * time.Hour: "b", 2*time.Hour + 30*time.Second: "b", 10 * time.Hour: "c", 0: "a", -time.Minute: ""} {
		got := pitrPick(snaps, base.Add(target))
		if (got == nil && want != "") || (got != nil && got.ID != want) {
			t.Errorf("target +%v: got %v, want %q", target, got, want)
		}
	}
}

func TestHostPathOf(t *testing.T) {
	p := pods.Pod{Name: "db", Volumes: []rt.Volume{{Name: "pg", Path: "/var/lib/postgresql"}, {Name: "data", Path: "/var/lib/postgresql/data"}, {Name: "x", Path: "/x", From: "other"}}}
	if got := hostPathOf("/srv/pods", p, "/var/lib/postgresql/data"); got != filepath.Join("/srv/pods", "db", "volumes", "data") {
		t.Errorf("deepest volume not chosen: %s", got)
	}
	if got := hostPathOf("/srv/pods", p, "/var/lib/postgresql/16/main"); got != filepath.Join("/srv/pods", "db", "volumes", "pg", "16", "main") {
		t.Errorf("sub path: %s", got)
	}
	if got := hostPathOf("/srv/pods", p, "/x/y"); got != "" {
		t.Errorf("borrowed volume used: %s", got)
	}
}
