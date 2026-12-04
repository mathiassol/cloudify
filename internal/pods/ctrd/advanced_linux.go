//go:build linux

package ctrd

import (
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/containerd/containerd/v2/contrib/nvidia"
	"github.com/containerd/containerd/v2/core/containers"
	"github.com/containerd/containerd/v2/pkg/oci"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// advancedOpts turns advanced pod options into OCI spec options. They are
// applied after the image config and the command, so Init can wrap it.
func advancedOpts(a *rt.Advanced) ([]oci.SpecOpts, error) {
	var opts []oci.SpecOpts
	if a.Privileged {
		opts = append(opts, oci.WithPrivileged, oci.WithAllDevicesAllowed, oci.WithHostDevices, oci.WithWriteableSysfs, oci.WithWriteableCgroupfs)
	}
	prefixed := func(in []string) []string {
		out := make([]string, 0, len(in))
		for _, c := range in {
			if c == "ALL" {
				out = append(out, c)
				continue
			}
			out = append(out, "CAP_"+c)
		}
		return out
	}
	if len(a.CapDrop) > 0 {
		if len(a.CapDrop) == 1 && a.CapDrop[0] == "ALL" {
			opts = append(opts, oci.WithCapabilities(nil))
		} else {
			opts = append(opts, oci.WithDroppedCapabilities(prefixed(a.CapDrop)))
		}
	}
	if len(a.CapAdd) > 0 {
		opts = append(opts, oci.WithAddedCapabilities(prefixed(a.CapAdd)))
	}
	for _, d := range a.Devices {
		parts := strings.Split(d, ":")
		host, ctr, perms := parts[0], parts[0], "rwm"
		if len(parts) > 1 {
			ctr = parts[1]
		}
		if len(parts) > 2 {
			perms = parts[2]
		}
		opts = append(opts, oci.WithDevices(host, ctr, perms))
	}
	if a.GPUs == "nvidia" {
		if _, err := exec.LookPath(nvidia.NvidiaCLI); err != nil {
			return nil, fmt.Errorf("NVIDIA GPUs need the NVIDIA container toolkit on this server (%s not found)", nvidia.NvidiaCLI)
		}
		opts = append(opts, nvidia.WithGPUs(nvidia.WithAllDevices, nvidia.WithAllCapabilities))
	}
	if len(a.Sysctls) > 0 || len(a.Ulimits) > 0 {
		opts = append(opts, func(_ context.Context, _ oci.Client, _ *containers.Container, s *oci.Spec) error {
			if s.Linux == nil {
				s.Linux = &specs.Linux{}
			}
			if s.Linux.Sysctl == nil {
				s.Linux.Sysctl = map[string]string{}
			}
			for k, v := range a.Sysctls {
				s.Linux.Sysctl[k] = v
			}
			if s.Process == nil {
				s.Process = &specs.Process{}
			}
			for name, u := range a.Ulimits {
				typ := "RLIMIT_" + strings.ToUpper(name)
				kept := s.Process.Rlimits[:0]
				for _, rl := range s.Process.Rlimits {
					if rl.Type != typ {
						kept = append(kept, rl)
					}
				}
				s.Process.Rlimits = append(kept, specs.POSIXRlimit{Type: typ, Soft: limit(u.Soft), Hard: limit(u.Hard)})
			}
			return nil
		})
	}
	if a.ReadOnlyRootFS {
		opts = append(opts, oci.WithRootFSReadonly())
	}
	if a.Init {
		opts = append(opts,
			oci.WithMounts([]specs.Mount{{Destination: "/.cloudify/init", Type: "bind", Source: InitBinary(), Options: []string{"rbind", "ro"}}}),
			func(_ context.Context, _ oci.Client, _ *containers.Container, s *oci.Spec) error {
				if s.Process == nil || len(s.Process.Args) == 0 {
					return fmt.Errorf("image has no entrypoint or command")
				}
				s.Process.Args = append([]string{"/.cloudify/init", "pod-init", "--reap", "--"}, s.Process.Args...)
				return nil
			})
	}
	return opts, nil
}

// limit maps -1 (unlimited) to RLIM_INFINITY.
func limit(v int64) uint64 {
	if v < 0 {
		return ^uint64(0)
	}
	return uint64(v)
}

// withNoFile sets the open-files limit (soft and hard).
func withNoFile(n uint64) oci.SpecOpts {
	return func(_ context.Context, _ oci.Client, _ *containers.Container, s *oci.Spec) error {
		if s.Process == nil {
			s.Process = &specs.Process{}
		}
		kept := s.Process.Rlimits[:0]
		for _, rl := range s.Process.Rlimits {
			if rl.Type != "RLIMIT_NOFILE" {
				kept = append(kept, rl)
			}
		}
		s.Process.Rlimits = append(kept, specs.POSIXRlimit{Type: "RLIMIT_NOFILE", Soft: n, Hard: n})
		return nil
	}
}
