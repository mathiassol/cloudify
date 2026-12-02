package updater

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/mathiassol/cloudify/internal/update"
)

// PrepareStart runs before the daemon opens its state: when this (old)
// version is coming back from a rollback that needs a database restore, the
// pre-update backup replaces the state database. Peers resync anything newer.
func PrepareStart(dataDir, myVersion string) error {
	l := update.NewLayout(dataDir)
	j := l.LoadJournal()
	if j == nil || j.DBBackup == "" || j.From != update.Normalize(myVersion) {
		return nil
	}
	if j.Phase != update.PhaseRollingBack && j.Phase != update.PhaseProbation {
		return nil
	}
	if _, err := os.Stat(j.DBBackup); err != nil {
		return nil
	}
	db := filepath.Join(dataDir, "state.db")
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(db + suffix)
	}
	if err := os.Rename(db, db+".failed-update"); err != nil && !os.IsNotExist(err) {
		return err
	}
	b, err := os.ReadFile(j.DBBackup)
	if err != nil {
		return err
	}
	if err := os.WriteFile(db, b, 0o600); err != nil {
		return err
	}
	j.DBBackup = "" // restored once
	return l.SaveJournal(j)
}

// RunGuard is executed by the previous version's binary a few minutes after
// a switch. If the new version never committed (crash loop or hang), it
// switches back and restarts the service.
func RunGuard(dataDir string) error {
	l := update.NewLayout(dataDir)
	j := l.LoadJournal()
	if j == nil || j.Phase != update.PhaseProbation {
		return nil // committed or already rolled back
	}
	if time.Now().Before(j.Deadline) {
		return nil
	}
	j.Phase = update.PhaseRollingBack
	j.Reason = fmt.Sprintf("%s did not become healthy within %s (it crashed or hung); the guard restored %s", j.To, j.Deadline.Sub(j.StartedAt).Round(time.Second), j.From)
	if err := l.SaveJournal(j); err != nil {
		return err
	}
	if err := l.Switch(j.From); err != nil {
		return err
	}
	return exec.Command("systemctl", "restart", "cloudifyd").Run()
}
