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
// containerd 1.7. From 20261005 on the shim is built on containerd 2's shim
// library (shim protocol 3), which containerd 1.7 (Debian 13; Ubuntu ships
// containerd 2) cannot start: every sandbox pod fails. containerd 1.6
// (Debian 12) cannot start the shim of any current gVisor release.
const GVisorPin = "20260928"

// sandboxMismatch returns why gVisor cannot run here, or "".
func sandboxMismatch(ctx context.Context) string {
	shim, err := exec.LookPath("containerd-shim-runsc-v1")
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "containerd", "--version").Output()
	var deps []string
	if bi, err := buildinfo.ReadFile(shim); err == nil { // older builds carry no module list
		for _, d := range bi.Deps {
			deps = append(deps, d.Path)
		}
	}
	return shimMismatch(deps, string(out))
}

// shimMismatch decides from the shim's Go modules and `containerd --version`.
func shimMismatch(shimDeps []string, containerdVersion string) string {
	major, minor, ver := containerdRelease(containerdVersion)
	if major == 0 {
		return "" // unknown: do not guess
	}
	if major == 1 && minor < 7 {
		return "sandboxes need containerd 1.7 or newer, this server has containerd " + ver
	}
	if major >= 2 {
		return ""
	}
	for _, d := range shimDeps {
		if d == "github.com/containerd/containerd/v2" {
			return "the installed gVisor needs containerd 2, this server has containerd " + ver +
				": install gVisor " + GVisorPin + " (see Troubleshooting in the documentation)"
		}
	}
	return ""
}

// containerdRelease parses "containerd github.com/containerd/containerd 1.7.24~ds1 ..."
// (or "... v2.1.5 ...") into its major and minor version.
func containerdRelease(s string) (int, int, string) {
	for _, f := range strings.Fields(s) {
		parts := strings.SplitN(strings.TrimPrefix(f, "v"), ".", 3)
		if len(parts) < 2 {
			continue
		}
		major, err1 := strconv.Atoi(parts[0])
		minor, err2 := strconv.Atoi(parts[1])
		if err1 == nil && err2 == nil {
			return major, minor, f
		}
	}
	return 0, 0, ""
}
