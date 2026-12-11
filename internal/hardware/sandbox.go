package hardware

import (
	"context"
	"debug/buildinfo"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// GVisorPin is the last gVisor release whose containerd shim works with
// containerd 1.x. From 20261005 on the shim is built on containerd 2's shim
// library (shim protocol 3), which containerd 1.6 and 1.7 (Debian 12 and 13;
// Ubuntu ships containerd 2) cannot start: every sandbox pod fails.
const GVisorPin = "20260928"

// sandboxMismatch returns why gVisor cannot run here, or "".
func sandboxMismatch(ctx context.Context) string {
	shim, err := exec.LookPath("containerd-shim-runsc-v1")
	if err != nil {
		return ""
	}
	bi, err := buildinfo.ReadFile(shim)
	if err != nil {
		return "" // older builds carry no module list; they work with containerd 1.x
	}
	var deps []string
	for _, d := range bi.Deps {
		deps = append(deps, d.Path)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "containerd", "--version").Output()
	return shimMismatch(deps, string(out))
}

// shimMismatch decides from the shim's Go modules and `containerd --version`.
func shimMismatch(shimDeps []string, containerdVersion string) string {
	needsV2 := false
	for _, d := range shimDeps {
		if d == "github.com/containerd/containerd/v2" {
			needsV2 = true
		}
	}
	if !needsV2 {
		return ""
	}
	major, ver := containerdMajor(containerdVersion)
	if major == 0 || major >= 2 {
		return ""
	}
	return "the installed gVisor needs containerd 2, this server has containerd " + ver +
		": install gVisor " + GVisorPin + " (see Troubleshooting in the documentation)"
}

// containerdMajor parses "containerd github.com/containerd/containerd 1.7.24~ds1 ..."
// (or "... v2.1.5 ...") into its major version.
func containerdMajor(s string) (int, string) {
	for _, f := range strings.Fields(s) {
		v := strings.TrimPrefix(f, "v")
		if dot := strings.IndexByte(v, '.'); dot > 0 {
			if n, err := strconv.Atoi(v[:dot]); err == nil {
				return n, f
			}
		}
	}
	return 0, ""
}
