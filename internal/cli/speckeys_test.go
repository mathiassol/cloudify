package cli

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mathiassol/cloudify/internal/pods"
)

// Commands that change one setting send the whole spec back, so a field
// missing from specKeys would be wiped on every such edit.
func TestSpecKeysCoverSpec(t *testing.T) {
	have := map[string]bool{}
	for _, k := range specKeys {
		have[k] = true
	}
	skip := map[string]bool{"node": true, "start": true} // not kept on edit by design
	typ := reflect.TypeOf(pods.Spec{})
	for i := 0; i < typ.NumField(); i++ {
		name := strings.Split(typ.Field(i).Tag.Get("json"), ",")[0]
		if name == "" || name == "-" || skip[name] {
			continue
		}
		if !have[name] {
			t.Errorf("spec field %q is not in specKeys: edits from the CLI would drop it", name)
		}
	}
}
