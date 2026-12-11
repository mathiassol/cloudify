package hardware

import (
	"strings"
	"testing"
)

func TestShimMismatch(t *testing.T) {
	v2 := []string{"github.com/containerd/containerd/api", "github.com/containerd/containerd/v2"}
	old := []string{"github.com/containerd/containerd"}
	cases := []struct {
		deps []string
		ver  string
		bad  bool
	}{
		{v2, "containerd github.com/containerd/containerd 1.7.24~ds1 1.7.24~ds1-6+b1", true},
		{old, "containerd github.com/containerd/containerd 1.6.20~ds1 1.6.20~ds1-1+deb12u1", true}, // 1.6: no current gVisor
		{v2, "containerd github.com/containerd/containerd/v2 v2.1.5 abc", false},
		{old, "containerd github.com/containerd/containerd 1.7.24~ds1 x", false},
		{v2, "", false}, // unknown: do not guess
	}
	for _, c := range cases {
		got := shimMismatch(c.deps, c.ver)
		if (got != "") != c.bad {
			t.Errorf("%v %q: %q", c.deps, c.ver, got)
		}
		if c.bad && !strings.Contains(got, GVisorPin) && !strings.Contains(got, "1.7 or newer") {
			t.Errorf("no fix in %q", got)
		}
	}
}
