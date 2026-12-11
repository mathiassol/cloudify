//go:build linux

package ctrd

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	containerd "github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/contrib/seccomp"
	"github.com/containerd/containerd/v2/core/containers"
	"github.com/containerd/containerd/v2/core/images/archive"
	"github.com/containerd/containerd/v2/pkg/cio"
	"github.com/containerd/containerd/v2/pkg/oci"
	"github.com/containerd/errdefs"
	"github.com/containerd/platforms"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

var _ rt.Jobs = (*Runtime)(nil)

const labelJob = "cloudify.job"

// RunJob runs a one-off container to completion. Jobs share the server's
// network (builds fetch base images and packages).
func (r *Runtime) RunJob(ctx context.Context, j rt.Job) (int, error) {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return -1, err
	}
	img, err := r.pull(ctx, c, j.Image, j.Registries)
	if err != nil {
		return -1, fmt.Errorf("pull %s: %w", j.Image, err)
	}
	var mounts []specs.Mount
	for _, m := range j.Mounts {
		opt := "rw"
		if m.ReadOnly {
			opt = "ro"
		}
		mounts = append(mounts, specs.Mount{Destination: m.Dest, Type: "bind", Source: m.Source, Options: []string{"rbind", opt}})
	}
	netOpts := []oci.SpecOpts{oci.WithHostNamespace(specs.NetworkNamespace), oci.WithHostResolvconf, oci.WithHostHostsFile}
	if j.NetNS != "" {
		netOpts = []oci.SpecOpts{oci.WithLinuxNamespace(specs.LinuxNamespace{Type: specs.NetworkNamespace, Path: j.NetNS})}
		if j.ResolvConf != "" {
			f, err := os.CreateTemp("", "cfy-job-resolv-")
			if err != nil {
				return -1, err
			}
			defer os.Remove(f.Name())
			_, _ = f.WriteString(j.ResolvConf)
			f.Close()
			_ = os.Chmod(f.Name(), 0o644)
			mounts = append(mounts, specs.Mount{Destination: "/etc/resolv.conf", Type: "bind", Source: f.Name(), Options: []string{"rbind", "ro"}})
		}
	}
	args := j.Args
	// gVisor cannot hand the process's output to the shim (see newIO): the
	// in-pod init writes it to the log file, as for sandbox pods.
	sandboxLog := r.isolation == rt.IsolationSandbox && j.LogPath != ""
	if sandboxLog {
		mounts = append(mounts,
			specs.Mount{Destination: "/.cloudify/init", Type: "bind", Source: InitBinary(), Options: []string{"rbind", "ro"}},
			specs.Mount{Destination: "/.cloudify/log", Type: "bind", Source: filepath.Dir(j.LogPath), Options: []string{"rbind", "rw"}})
		args = append([]string{"/.cloudify/init", "pod-init", "--log", "/.cloudify/log/" + filepath.Base(j.LogPath), "--"}, args...)
	}
	opts := []oci.SpecOpts{
		oci.WithImageConfig(img),
		oci.WithoutRunMount,
		oci.WithMounts(mounts),
		oci.WithProcessArgs(args...),
		oci.WithEnv(j.Env),
		withNoFile(1 << 20),
	}
	opts = append(opts, netOpts...)
	if j.Privileged {
		// Like Docker's privileged mode: BuildKit runs its own containers, so
		// it needs a writable cgroup filesystem in its own cgroup namespace.
		opts = append(opts, oci.WithPrivileged, oci.WithAllDevicesAllowed, oci.WithHostDevices,
			oci.WithLinuxNamespace(specs.LinuxNamespace{Type: specs.CgroupNamespace}), withCgroupRW)
	} else if r.isolation == rt.IsolationContainer {
		// Like Docker, other jobs (install scripts) get the default seccomp profile.
		opts = append(opts, seccomp.WithDefaultProfile())
	}
	name := j.Name
	if name == "" {
		name = "job-" + ids.Random(6)
	}
	// A leftover from a crash under the same name goes first.
	if old, err := c.LoadContainer(ctx, name); err == nil {
		if t, err := old.Task(ctx, nil); err == nil {
			_, _ = t.Delete(ctx, containerd.WithProcessKill)
		}
		_ = old.Delete(ctx, containerd.WithSnapshotCleanup)
	}
	// The job runs under this runtime: an install step of a sandbox pod
	// runs in gVisor like the pod.
	cont, err := c.NewContainer(ctx, name,
		containerd.WithImage(img),
		containerd.WithNewSnapshot(name+"-snap", img),
		containerd.WithRuntime(r.runtime, r.runtimeOptions()),
		containerd.WithNewSpec(opts...),
		containerd.WithContainerLabels(map[string]string{labelJob: "1"}),
	)
	if err != nil {
		return -1, err
	}
	defer func() {
		dctx, cancel := context.WithTimeout(ns(context.Background()), time.Minute)
		defer cancel()
		_ = cont.Delete(dctx, containerd.WithSnapshotCleanup)
	}()
	creator := cio.NullIO
	if j.LogPath != "" && !sandboxLog {
		if err := os.MkdirAll(filepath.Dir(j.LogPath), 0o755); err != nil {
			return -1, err
		}
		creator = cio.LogFile(j.LogPath)
	}
	task, err := cont.NewTask(ctx, creator)
	if err != nil {
		return -1, err
	}
	defer func() {
		dctx, cancel := context.WithTimeout(ns(context.Background()), time.Minute)
		defer cancel()
		_, _ = task.Delete(dctx, containerd.WithProcessKill)
	}()
	exit, err := task.Wait(ctx)
	if err != nil {
		return -1, err
	}
	if err := task.Start(ctx); err != nil {
		return -1, err
	}
	select {
	case st := <-exit:
		code, _, err := st.Result()
		return int(code), err
	case <-ctx.Done():
		kctx, cancel := context.WithTimeout(ns(context.Background()), 10*time.Second)
		defer cancel()
		_ = task.Kill(kctx, 9)
		return -1, ctx.Err()
	}
}

// ImportImage loads an OCI archive, tags it and unpacks it for running.
func (r *Runtime) ImportImage(ctx context.Context, rd io.Reader, name string) (string, error) {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return "", err
	}
	imgs, err := c.Import(ctx, rd, containerd.WithIndexName(name), containerd.WithImportPlatform(platforms.Default()))
	if err != nil {
		return "", err
	}
	var target *containerd.Image
	for _, im := range imgs {
		if im.Name == name {
			i := containerd.NewImage(c, im)
			target = &i
		}
	}
	if target == nil {
		return "", fmt.Errorf("archive has no image named %s", name)
	}
	if err := (*target).Unpack(ctx, ""); err != nil {
		return "", fmt.Errorf("unpack: %w", err)
	}
	return (*target).Target().Digest.String(), nil
}

// ExportImage writes an image (this server's platform) as an OCI archive.
func (r *Runtime) ExportImage(ctx context.Context, ref string, w io.Writer) error {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return err
	}
	return c.Export(ctx, w, archive.WithImage(c.ImageService(), ref), archive.WithPlatform(platforms.Default()))
}

// HasImage reports whether ref is stored here.
func (r *Runtime) HasImage(ctx context.Context, ref string) bool {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return false
	}
	_, err = c.ImageService().Get(ctx, ref)
	return err == nil
}

// RemoveImage deletes ref (its content is garbage-collected).
func (r *Runtime) RemoveImage(ctx context.Context, ref string) error {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return err
	}
	if err := c.ImageService().Delete(ctx, ref); err != nil && !errdefs.IsNotFound(err) {
		return err
	}
	return nil
}

// withCgroupRW mounts the cgroup v2 filesystem read-write.
func withCgroupRW(_ context.Context, _ oci.Client, _ *containers.Container, s *oci.Spec) error {
	kept := s.Mounts[:0]
	for _, m := range s.Mounts {
		if m.Destination != "/sys/fs/cgroup" {
			kept = append(kept, m)
		}
	}
	s.Mounts = append(kept, specs.Mount{Destination: "/sys/fs/cgroup", Type: "cgroup2", Source: "cgroup2", Options: []string{"nosuid", "noexec", "nodev", "rw"}})
	return nil
}

// ListLocalImages lists cluster-built images (cloudify.local/...) stored here.
func (r *Runtime) ListLocalImages(ctx context.Context) ([]string, error) {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return nil, err
	}
	imgs, err := c.ImageService().List(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, im := range imgs {
		if strings.HasPrefix(im.Name, rt.LocalImagePrefix) {
			out = append(out, im.Name)
		}
	}
	return out, nil
}

// Pause freezes a running container (its processes stop until Resume).
func (r *Runtime) Pause(ctx context.Context, name string) error {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return err
	}
	cont, err := c.LoadContainer(ctx, name)
	if err != nil {
		return err
	}
	t, err := cont.Task(ctx, nil)
	if err != nil {
		return err
	}
	return t.Pause(ctx)
}

// Resume continues a paused container.
func (r *Runtime) Resume(ctx context.Context, name string) error {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return err
	}
	cont, err := c.LoadContainer(ctx, name)
	if err != nil {
		return err
	}
	t, err := cont.Task(ctx, nil)
	if err != nil {
		return err
	}
	return t.Resume(ctx)
}
