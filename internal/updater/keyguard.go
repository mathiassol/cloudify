package updater

import (
	"fmt"

	"github.com/mathiassol/cloudify/internal/update"
)

// KeyRotationSince is the first release with master key generations. Older
// binaries read keys/master.key only: after a rotation they cannot open what
// is sealed with the new key and accept the old key's signatures again, so no
// server may switch to one.
// ("-0" admits that release's pre-releases.)
const KeyRotationSince = "0.1.31-0"

// Busy describes a running update ("" = none): a plan in progress, or a
// server health-checking a new version or rolling back. Key rotations wait
// for it (a server that rolls back could not use a new key).
func (m *Module) Busy() string {
	if p := m.activePlan(); p != nil {
		return "update plan " + p.ID
	}
	for _, ni := range m.nodeInfos() {
		if ni.Phase == update.PhaseProbation || ni.Phase == update.PhaseRollingBack {
			return "a server is " + ni.Phase
		}
	}
	return ""
}

// keyRotationGuard refuses plans that would break a rotated cluster: none
// while a rotation is in progress, and none that puts a server on a version
// without key rotation once the key was rotated. versions maps each server
// in the plan (by name) to the version it would run.
func keyRotationGuard(rotated bool, busy string, versions map[string]string) error {
	if busy != "" {
		return fmt.Errorf("%s; update after it finishes", busy)
	}
	if !rotated {
		return nil
	}
	for name, v := range versions {
		if v != "" && update.Compare(v, KeyRotationSince) < 0 {
			return fmt.Errorf("%s would run %s, which cannot use the cluster's rotated master key (needs %s or later)", name, v, KeyRotationSince)
		}
	}
	return nil
}
