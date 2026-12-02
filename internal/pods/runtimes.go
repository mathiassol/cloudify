package pods

import (
	"path/filepath"

	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/pods/ctrd"
	"github.com/mathiassol/cloudify/internal/pods/qemu"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// ContainerdSocket is the containerd endpoint.
var ContainerdSocket = "/run/containerd/containerd.sock"

func defaultRuntimes(cfg core.Config) map[string]rt.Runtime {
	podDir := cfg.DataPath("pods")
	return map[string]rt.Runtime{
		rt.IsolationContainer: ctrd.New(rt.IsolationContainer, ContainerdSocket, podDir),
		rt.IsolationSandbox:   ctrd.New(rt.IsolationSandbox, ContainerdSocket, podDir),
		rt.IsolationVM:        qemu.New(podDir, filepath.Join(cfg.DataDir, "images")),
	}
}

// SetRuntime overrides a runtime (tests).
func (m *Module) SetRuntime(iso string, r rt.Runtime) { m.runtimes[iso] = r }
