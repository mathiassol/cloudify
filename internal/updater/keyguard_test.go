package updater

import (
	"strings"
	"testing"
)

func TestKeyRotationGuard(t *testing.T) {
	cases := []struct {
		name     string
		rotated  bool
		busy     string
		versions map[string]string
		refuse   string
	}{
		{"never rotated: downgrade allowed", false, "", map[string]string{"a": "0.1.20"}, ""},
		{"rotation running: no plan", false, "a master key rotation to generation 2 is distributing", map[string]string{"a": "0.1.40"}, "update after it finishes"},
		{"rotated: update to a newer release", true, "", map[string]string{"a": "0.1.31", "b": "0.2.0"}, ""},
		{"rotated: pre-release of the first rotating release", true, "", map[string]string{"a": "0.1.31-rc.1"}, ""},
		{"rotated: rollback to a release without rotation", true, "", map[string]string{"a": "0.1.31", "b": "0.1.30"}, "b would run 0.1.30"},
		{"rotated: dev build", true, "", map[string]string{"a": "dev"}, "a would run dev"},
	}
	for _, c := range cases {
		err := keyRotationGuard(c.rotated, c.busy, c.versions)
		switch {
		case c.refuse == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.refuse != "" && (err == nil || !strings.Contains(err.Error(), c.refuse)):
			t.Errorf("%s: want refusal %q, got %v", c.name, c.refuse, err)
		}
	}
}
