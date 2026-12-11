//go:build linux

// Package ctrd runs container and gVisor-sandboxed pods through containerd.
package ctrd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	runtimeoptions "github.com/containerd/containerd/api/types/runtimeoptions/v1"
	containerd "github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/contrib/seccomp"
	"github.com/containerd/containerd/v2/core/containers"
	"github.com/containerd/containerd/v2/pkg/cio"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/containerd/v2/pkg/oci"
	"github.com/containerd/errdefs"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/podnet"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// Namespace is the containerd namespace Cloudify uses.
const Namespace = "cloudify"

const (
	labelGen  = "cloudify.generation"
	labelPod  = "cloudify.pod"
	cgroupDir = "/sys/fs/cgroup/cloudify"
)

// Runtime implements rt.Runtime for one isolation level.
type Runtime struct {
	isolation string // rt.IsolationContainer | rt.IsolationSandbox
	runtime   string // containerd runtime name
	socket    string
	stateDir  string // per-pod dirs root: <stateDir>/<pod>

	mu     sync.Mutex
	client *containerd.Client
	pulls  map[string]*sync.Mutex
	logs   map[string]*os.File
}

// New returns a runtime. isolation selects runc or runsc.
func New(isolation, socket, stateDir string) *Runtime {
	r := &Runtime{isolation: isolation, socket: socket, stateDir: stateDir, pulls: map[string]*sync.Mutex{}, logs: map[string]*os.File{}}
	if isolation == rt.IsolationSandbox {
		r.runtime = "io.containerd.runsc.v1"
	} else {
		r.runtime = "io.containerd.runc.v2"
	}
	return r
}

func (r *Runtime) Name() string { return r.isolation }

func (r *Runtime) cli() (*containerd.Client, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.client != nil {
		return r.client, nil
	}
	c, err := containerd.New(r.socket, containerd.WithDefaultNamespace(Namespace), containerd.WithTimeout(5*time.Second))
	if err != nil {
		return nil, fmt.Errorf("connect containerd at %s: %w", r.socket, err)
	}
	r.client = c
	return c, nil
}

func ns(ctx context.Context) context.Context { return namespaces.WithNamespace(ctx, Namespace) }

func (r *Runtime) Available(ctx context.Context) error {
	c, err := r.cli()
	if err != nil {
		return err
	}
	if _, err := c.Version(ns(ctx)); err != nil {
		return err
	}
	if r.isolation == rt.IsolationSandbox {
		if _, err := os.Stat("/usr/bin/containerd-shim-runsc-v1"); err != nil {
			if _, err2 := os.Stat("/usr/local/bin/containerd-shim-runsc-v1"); err2 != nil {
				return fmt.Errorf("%w: gVisor shim not installed", rt.ErrUnavailable)
			}
		}
	}
	return nil
}

// LogPath returns the console log (sandbox pods write it from inside via a bind-mounted dir).
func (r *Runtime) LogPath(name string) string {
	if r.isolation == rt.IsolationSandbox {
		return filepath.Join(r.stateDir, name, "log", "console.log")
	}
	return filepath.Join(r.stateDir, name, "console.log")
}

// pull fetches and unpacks an image once at a time per ref.
func (r *Runtime) pull(ctx context.Context, c *containerd.Client, ref string, auth rt.RegistryAuth) (containerd.Image, error) {
	ref = normalizeRef(ref)
	r.mu.Lock()
	lk := r.pulls[ref]
	if lk == nil {
		lk = &sync.Mutex{}
		r.pulls[ref] = lk
	}
	r.mu.Unlock()
	lk.Lock()
	defer lk.Unlock()
	if img, err := c.GetImage(ctx, ref); err == nil {
		if ok, _ := img.IsUnpacked(ctx, ""); ok {
			return img, nil
		}
		if err := img.Unpack(ctx, ""); err == nil {
			return img, nil
		}
	}
	return c.Pull(ctx, ref, containerd.WithPullUnpack, containerd.WithResolver(rt.Resolver(auth)))
}

// pullHint points at registry logins when a pull is refused.
func pullHint(ref string, err error) string {
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "401") || strings.Contains(msg, "403") || strings.Contains(msg, "unauthorized") ||
		strings.Contains(msg, "denied") || strings.Contains(msg, "authorization failed") {
		return fmt.Sprintf(" (if the image is private, add a login for %s in Settings → Registries or with cloudify registries add)", rt.ImageHost(normalizeRef(ref)))
	}
	return ""
}

// normalizeRef turns "nginx" into "docker.io/library/nginx:latest".
func normalizeRef(ref string) string {
	name, tag := ref, ""
	if i := strings.LastIndex(ref, "@"); i >= 0 {
		name, tag = ref[:i], ref[i:]
	} else if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		name, tag = ref[:i], ref[i:]
	}
	if tag == "" {
		tag = ":latest"
	}
	first := name
	if i := strings.Index(name, "/"); i >= 0 {
		first = name[:i]
	}
	if !strings.ContainsAny(first, ".:") && first != "localhost" {
		if !strings.Contains(name, "/") {
			name = "library/" + name
		}
		name = "docker.io/" + name
	}
	return name + tag
}

func (r *Runtime) Ensure(ctx context.Context, in *rt.Instance) error {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return err
	}
	name := in.Spec.Name
	cont, err := c.LoadContainer(ctx, name)
	if err == nil {
		labels, _ := cont.Labels(ctx)
		if labels[labelGen] != strconv.FormatInt(in.Generation, 10) {
			if err := r.Remove(ctx, name); err != nil {
				return fmt.Errorf("recreate: %w", err)
			}
			cont = nil
		}
	} else if !errdefs.IsNotFound(err) {
		return err
	} else {
		cont = nil
	}
	if cont == nil {
		if cont, err = r.create(ctx, c, in); err != nil {
			return err
		}
	}
	task, err := cont.Task(ctx, nil)
	if err == nil {
		st, err := task.Status(ctx)
		if err != nil {
			return err
		}
		switch st.Status {
		case containerd.Running:
			if r.isolation == rt.IsolationSandbox {
				r.reattach(ctx, cont, name)
			}
			return nil
		case containerd.Paused, containerd.Pausing:
			return task.Resume(ctx)
		default:
			if _, err := task.Delete(ctx, containerd.WithProcessKill); err != nil && !errdefs.IsNotFound(err) {
				return err
			}
			if r.isolation == rt.IsolationSandbox {
				// gVisor leaves filestore markers in the rootfs; restart on a fresh container.
				if err := r.Remove(ctx, name); err != nil {
					return err
				}
				if cont, err = r.create(ctx, c, in); err != nil {
					return err
				}
			}
		}
	} else if !errdefs.IsNotFound(err) {
		return err
	}
	if err := r.runInstall(ctx, in); err != nil {
		return err
	}
	if in.BeforeStart != nil {
		if err := in.BeforeStart(ctx); err != nil {
			return err
		}
	}
	creator, err := r.newIO(name)
	if err != nil {
		return err
	}
	task, err = cont.NewTask(ctx, creator)
	if err != nil {
		r.closeLog(name)
		if r.isolation == rt.IsolationSandbox {
			_ = r.Remove(ctx, name)
		}
		return fmt.Errorf("create task: %w", err)
	}
	if err := task.Start(ctx); err != nil {
		_, _ = task.Delete(ctx, containerd.WithProcessKill)
		r.closeLog(name)
		if r.isolation == rt.IsolationSandbox {
			_ = r.Remove(ctx, name)
		}
		return fmt.Errorf("start task: %w", err)
	}
	return nil
}

// newIO returns the stdio creator. runc's shim writes the log file itself
// (survives daemon restarts). gVisor's shim cannot deliver the init process's
// stdio with containerd 2.x, so sandbox pods run through the in-pod init
// wrapper (see sandboxInit) that writes straight to the log file, and get no
// attached stdio here.
func (r *Runtime) newIO(name string) (cio.Creator, error) {
	logPath := r.LogPath(name)
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		return nil, err
	}
	rotateLog(logPath)
	if r.isolation != rt.IsolationSandbox {
		return cio.LogFile(logPath), nil
	}
	return cio.NullIO, nil
}

func (r *Runtime) closeLog(string)                                        {}
func (r *Runtime) reattach(context.Context, containerd.Container, string) {}

// InitBinary is the static binary bind-mounted into sandbox pods as
// /.cloudify/init (cloudifyd itself, which implements `pod-init`).
var InitBinary = func() string { p, _ := os.Executable(); return p }

// sandboxInit wraps the process: /.cloudify/init pod-init --log <file> -- <args>.
func sandboxInit(logDir string) []oci.SpecOpts {
	return []oci.SpecOpts{
		oci.WithMounts([]specs.Mount{
			{Destination: "/.cloudify/init", Type: "bind", Source: InitBinary(), Options: []string{"rbind", "ro"}},
			{Destination: "/.cloudify/log", Type: "bind", Source: logDir, Options: []string{"rbind", "rw"}},
		}),
		func(_ context.Context, _ oci.Client, _ *containers.Container, s *oci.Spec) error {
			if s.Process == nil || len(s.Process.Args) == 0 {
				return fmt.Errorf("image has no entrypoint or command")
			}
			s.Process.Args = append([]string{"/.cloudify/init", "pod-init", "--log", "/.cloudify/log/console.log", "--"}, s.Process.Args...)
			return nil
		},
	}
}

// consoleInit feeds the process's stdin from the console pipe: it adds
// --stdin to an existing pod-init wrapper, or wraps the process in one.
func consoleInit(dir string) oci.SpecOpts {
	return func(_ context.Context, _ oci.Client, _ *containers.Container, s *oci.Spec) error {
		if s.Process == nil || len(s.Process.Args) == 0 {
			return fmt.Errorf("image has no entrypoint or command")
		}
		hasInit := false
		for _, m := range s.Mounts {
			hasInit = hasInit || m.Destination == "/.cloudify/init"
		}
		if !hasInit {
			s.Mounts = append(s.Mounts, specs.Mount{Destination: "/.cloudify/init", Type: "bind", Source: InitBinary(), Options: []string{"rbind", "ro"}})
		}
		s.Mounts = append(s.Mounts, specs.Mount{Destination: "/.cloudify/console", Type: "bind", Source: dir, Options: []string{"rbind", "rw"}})
		const in = "/.cloudify/console/stdin"
		if len(s.Process.Args) > 1 && s.Process.Args[0] == "/.cloudify/init" && s.Process.Args[1] == "pod-init" {
			s.Process.Args = append([]string{"/.cloudify/init", "pod-init", "--stdin", in}, s.Process.Args[2:]...)
			return nil
		}
		s.Process.Args = append([]string{"/.cloudify/init", "pod-init", "--stdin", in, "--"}, s.Process.Args...)
		return nil
	}
}

// resolvConf: project pods ask the server's name service (which knows the
// project's names); other pods use public resolvers directly.
func resolvConf(in *rt.Instance) string {
	if len(in.DNS) == 0 {
		return "nameserver 1.1.1.1\nnameserver 8.8.8.8\noptions edns0\n"
	}
	var b strings.Builder
	for _, ns := range in.DNS {
		b.WriteString("nameserver " + ns + "\n")
	}
	if len(in.DNSSearch) > 0 {
		b.WriteString("search " + strings.Join(in.DNSSearch, " ") + "\n")
	}
	b.WriteString("options edns0 ndots:1\n")
	return b.String()
}

func rotateLog(path string) {
	if st, err := os.Lstat(path); err == nil && st.Size() > 8<<20 {
		_ = os.Rename(path, path+".1")
	}
}

// makeFifo makes sure path is a named pipe readable and writable by
// everyone. The pod can write the pipe's folder, so whatever else it left
// there (a link to a server file) is removed, never followed.
func makeFifo(path string) error {
	if fi, err := os.Lstat(path); err != nil || fi.Mode().Type() != os.ModeNamedPipe {
		_ = os.Remove(path) // a link itself, not what it points at
		if err := syscall.Mkfifo(path, 0o666); err != nil {
			return err
		}
	}
	// Opening without following a link, and changing that open file, cannot
	// touch another file even if the name is swapped in between.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || fi.Mode().Type() != os.ModeNamedPipe {
		return fmt.Errorf("%s is not a named pipe", path)
	}
	return f.Chmod(0o666) // workloads may run as non-root users
}

func (r *Runtime) create(ctx context.Context, c *containerd.Client, in *rt.Instance) (containerd.Container, error) {
	s := in.Spec
	img, err := r.pull(ctx, c, s.Image, in.Registries)
	if err != nil {
		return nil, fmt.Errorf("pull %s: %w%s", s.Image, err, pullHint(s.Image, err))
	}
	podDir := in.Dir
	if err := os.MkdirAll(podDir, 0o755); err != nil {
		return nil, err
	}
	adv := s.Advanced
	hostNet := adv != nil && adv.HostNetwork
	resolvText, hostsText := resolvConf(in), fmt.Sprintf("127.0.0.1\tlocalhost\n::1\tlocalhost\n%s\t%s\n", in.IP, s.Name)
	if hostNet {
		// On the server's network the pod resolves and names hosts as the server does.
		if b, err := os.ReadFile("/etc/resolv.conf"); err == nil {
			resolvText = string(b)
		}
		if b, err := os.ReadFile("/etc/hosts"); err == nil {
			hostsText = string(b)
			if !strings.HasSuffix(hostsText, "\n") {
				hostsText += "\n"
			}
		}
	}
	if adv != nil {
		for _, h := range adv.ExtraHosts {
			name, ip, _ := strings.Cut(h, ":")
			hostsText += ip + "\t" + name + "\n"
		}
	}
	resolv := filepath.Join(podDir, "resolv.conf")
	_ = os.WriteFile(resolv, []byte(resolvText), 0o644)
	hosts := filepath.Join(podDir, "hosts")
	_ = os.WriteFile(hosts, []byte(hostsText), 0o644)

	mounts := []specs.Mount{
		{Destination: "/etc/resolv.conf", Type: "bind", Source: resolv, Options: []string{"rbind", "ro"}},
		{Destination: "/etc/hosts", Type: "bind", Source: hosts, Options: []string{"rbind", "ro"}},
	}
	fresh := map[string]string{} // mount path -> new volume folder
	for _, v := range s.Volumes {
		owner := podDir
		if v.From != "" {
			// A volume shared with another pod on this server: use its folder.
			owner = filepath.Join(filepath.Dir(podDir), v.From)
		}
		src := filepath.Join(owner, "volumes", v.Name)
		if _, err := os.Stat(src); os.IsNotExist(err) {
			fresh[v.Path] = src
		}
		if err := os.MkdirAll(src, 0o755); err != nil {
			return nil, err
		}
		mode := "rw"
		if v.ReadOnly {
			mode = "ro"
		}
		mounts = append(mounts, specs.Mount{Destination: v.Path, Type: "bind", Source: src, Options: []string{"rbind", mode}})
	}
	if len(s.Files) > 0 {
		fdir := filepath.Join(podDir, "files")
		_ = os.RemoveAll(fdir)
		if err := os.MkdirAll(fdir, 0o755); err != nil {
			return nil, err
		}
		for i, f := range s.Files {
			mode := os.FileMode(f.Mode)
			if mode == 0 {
				mode = 0o644
			}
			src := filepath.Join(fdir, strconv.Itoa(i))
			if err := os.WriteFile(src, []byte(f.Content), mode); err != nil {
				return nil, err
			}
			_ = os.Chmod(src, mode) // umask
			mounts = append(mounts, specs.Mount{Destination: f.Path, Type: "bind", Source: src, Options: []string{"rbind", "ro"}})
		}
	}
	if err := seedVolumes(ctx, c, img, s.Name, fresh); err != nil {
		// Not fatal: the volumes stay empty, root-owned folders.
		slog.Warn("could not copy the image's files into new volumes", "pod", s.Name, "err", err)
	}
	if len(in.SecretFiles) > 0 {
		sdir := filepath.Join(podDir, "secrets")
		_ = os.RemoveAll(sdir)
		if err := os.MkdirAll(sdir, 0o700); err != nil {
			return nil, err
		}
		for k, v := range in.SecretFiles {
			if err := os.WriteFile(filepath.Join(sdir, filepath.Base(k)), v, 0o400); err != nil {
				return nil, err
			}
		}
		mounts = append(mounts, specs.Mount{Destination: "/run/cloudify/secrets", Type: "bind", Source: sdir, Options: []string{"rbind", "ro"}})
	}
	env := envList(s.Env, in.SecretEnv)
	opts := []oci.SpecOpts{
		oci.WithImageConfig(img),
		// Like Docker, keep the image's /run (MariaDB ships /run/mysqld);
		// containerd's default spec hides it under an empty tmpfs.
		oci.WithoutRunMount,
		oci.WithHostname(s.Name),
		oci.WithEnv(env),
		oci.WithMounts(mounts),
		oci.WithCgroup(filepath.Join("/cloudify", s.Name)),
	}
	if hostNet {
		opts = append(opts, oci.WithHostNamespace(specs.NetworkNamespace))
	} else {
		opts = append(opts, oci.WithLinuxNamespace(specs.LinuxNamespace{Type: specs.NetworkNamespace, Path: podnet.NetnsPath(s.Name)}))
	}
	if len(s.Command) > 0 {
		opts = append(opts, oci.WithProcessArgs(s.Command...))
	} else if len(s.Entrypoint) > 0 || len(s.Args) > 0 {
		// Docker semantics: a new entrypoint drops the image's CMD unless
		// arguments are given too.
		cfg, err := img.Spec(ctx)
		if err != nil {
			return nil, fmt.Errorf("image config: %w", err)
		}
		entry, args := cfg.Config.Entrypoint, cfg.Config.Cmd
		if len(s.Entrypoint) > 0 {
			entry, args = s.Entrypoint, nil
		}
		if len(s.Args) > 0 {
			args = s.Args
		}
		argv := append(append([]string{}, entry...), args...)
		if len(argv) == 0 {
			return nil, fmt.Errorf("image has no entrypoint or command")
		}
		opts = append(opts, oci.WithProcessArgs(argv...))
	}
	if s.User != "" {
		opts = append(opts, oci.WithUser(s.User))
	}
	if s.ShmMB > 0 {
		opts = append(opts, oci.WithDevShmSize(int64(s.ShmMB)*1024))
	}
	if s.WorkingDir != "" {
		opts = append(opts, oci.WithProcessCwd(s.WorkingDir))
	}
	if s.MemoryMB > 0 {
		opts = append(opts, oci.WithMemoryLimit(uint64(s.MemoryMB)*1024*1024))
	}
	if s.CPU > 0 {
		period := uint64(100000)
		opts = append(opts, oci.WithCPUCFS(int64(s.CPU*float64(period)), period))
	}
	// Like Docker: up to 1048576 open files (containerd's default of 1024
	// breaks apps such as n8n). A pod's own ulimits below still win.
	opts = append(opts, withNoFile(1<<20))
	if adv != nil {
		more, err := advancedOpts(adv)
		if err != nil {
			return nil, err
		}
		opts = append(opts, more...)
	}
	if r.isolation == rt.IsolationContainer && (adv == nil || (!adv.Privileged && !adv.SeccompUnconfined)) {
		// Like Docker: the default seccomp profile blocks the system calls
		// containers do not need. After the capabilities, which it reads.
		// gVisor filters system calls itself.
		opts = append(opts, seccomp.WithDefaultProfile())
	}
	if s.Console {
		dir := filepath.Dir(rt.ConsolePath(in.Dir))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		if err := makeFifo(rt.ConsolePath(in.Dir)); err != nil {
			return nil, fmt.Errorf("console: %w", err)
		}
		opts = append(opts, consoleInit(dir))
	}
	if r.isolation == rt.IsolationSandbox {
		logDir := filepath.Dir(r.LogPath(s.Name))
		if err := os.MkdirAll(logDir, 0o777); err != nil {
			return nil, err
		}
		_ = os.Chmod(logDir, 0o777) // workloads may run as non-root users
		opts = append(opts, sandboxInit(logDir)...)
	}
	snap := s.Name + "-root-" + ids.Random(3)
	return c.NewContainer(ctx, s.Name,
		containerd.WithImage(img),
		containerd.WithNewSnapshot(snap, img),
		containerd.WithRuntime(r.runtime, r.runtimeOptions()),
		containerd.WithContainerLabels(map[string]string{labelGen: strconv.FormatInt(in.Generation, 10), labelPod: s.Name}),
		containerd.WithNewSpec(opts...),
	)
}

func envList(env, secret map[string]string) []string {
	merged := map[string]string{}
	for k, v := range env {
		merged[k] = v
	}
	for k, v := range secret {
		merged[k] = v
	}
	out := make([]string, 0, len(merged))
	for k, v := range merged {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

func (r *Runtime) Stop(ctx context.Context, name string, timeout time.Duration) error {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return err
	}
	cont, err := c.LoadContainer(ctx, name)
	if errdefs.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	task, err := cont.Task(ctx, nil)
	if errdefs.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	exitCh, err := task.Wait(ctx)
	if err != nil {
		return err
	}
	if st, _ := task.Status(ctx); st.Status == containerd.Running {
		_ = task.Kill(ctx, syscall.SIGTERM)
		select {
		case <-exitCh:
		case <-time.After(timeout):
			_ = task.Kill(ctx, syscall.SIGKILL, containerd.WithKillAll)
			select {
			case <-exitCh:
			case <-time.After(10 * time.Second):
			}
		}
	}
	_, err = task.Delete(ctx, containerd.WithProcessKill)
	r.closeLog(name)
	if err != nil && !errdefs.IsNotFound(err) {
		return err
	}
	return nil
}

func (r *Runtime) Remove(ctx context.Context, name string) error {
	ctx = ns(ctx)
	if err := r.Stop(ctx, name, 10*time.Second); err != nil {
		return err
	}
	c, err := r.cli()
	if err != nil {
		return err
	}
	cont, err := c.LoadContainer(ctx, name)
	if errdefs.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	return cont.Delete(ctx, containerd.WithSnapshotCleanup)
}

func (r *Runtime) State(ctx context.Context, name string) (rt.State, error) {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return rt.State{}, err
	}
	cont, err := c.LoadContainer(ctx, name)
	if errdefs.IsNotFound(err) {
		return rt.State{Phase: rt.PhaseMissing}, nil
	} else if err != nil {
		return rt.State{}, err
	}
	labels, _ := cont.Labels(ctx)
	gen, _ := strconv.ParseInt(labels[labelGen], 10, 64)
	st := rt.State{Phase: rt.PhaseCreated, Generation: gen}
	task, err := cont.Task(ctx, nil)
	if errdefs.IsNotFound(err) {
		return st, nil
	} else if err != nil {
		return st, err
	}
	ts, err := task.Status(ctx)
	if err != nil {
		return st, err
	}
	st.Pid = int(task.Pid())
	switch ts.Status {
	case containerd.Running, containerd.Paused, containerd.Pausing:
		st.Phase = rt.PhaseRunning
	case containerd.Stopped:
		st.Phase, st.ExitCode, st.ExitedAt = rt.PhaseExited, int(ts.ExitStatus), ts.ExitTime
	default:
		st.Phase = rt.PhaseCreated
	}
	return st, nil
}

// proc wraps a containerd exec process.
type proc struct {
	p   containerd.Process
	ch  <-chan containerd.ExitStatus
	ctx context.Context
}

func (p *proc) Resize(ctx context.Context, cols, rows uint16) error {
	return p.p.Resize(ns(ctx), uint32(cols), uint32(rows))
}

func (p *proc) Wait(ctx context.Context) (int, error) {
	select {
	case st := <-p.ch:
		code, _, err := st.Result()
		if p.p.IO() != nil {
			p.p.IO().Wait()
		}
		_, _ = p.p.Delete(ns(context.Background()))
		return int(code), err
	case <-ctx.Done():
		return -1, ctx.Err()
	}
}

func (p *proc) Kill(ctx context.Context) error { return p.p.Kill(ns(ctx), syscall.SIGKILL) }

func (r *Runtime) Exec(ctx context.Context, name string, req rt.ExecRequest) (rt.Process, error) {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return nil, err
	}
	cont, err := c.LoadContainer(ctx, name)
	if err != nil {
		return nil, rt.ErrNotRunning
	}
	task, err := cont.Task(ctx, nil)
	if err != nil {
		return nil, rt.ErrNotRunning
	}
	spec, err := cont.Spec(ctx)
	if err != nil {
		return nil, err
	}
	pspec := *spec.Process
	pspec.Args = req.Cmd
	pspec.Terminal = req.TTY
	if len(req.Env) > 0 {
		pspec.Env = append(append([]string{}, pspec.Env...), req.Env...)
	}
	if req.TTY {
		pspec.Env = append(pspec.Env, "TERM=xterm-256color")
	}
	if req.WorkDir != "" {
		pspec.Cwd = req.WorkDir
	}
	if req.User == "root" {
		pspec.User = specs.User{UID: 0, GID: 0}
	}
	var copts []cio.Opt
	stdin := req.Stdin
	// Without a terminal, the process only sees the end of its input when
	// containerd closes its stdin; otherwise programs that read to the end
	// (psql < dump.sql) wait forever.
	started := make(chan containerd.Process, 1)
	if stdin != nil && !req.TTY {
		stdin = &eofReader{r: stdin, onEOF: func() {
			go func() {
				select {
				case p := <-started:
					_ = p.CloseIO(context.WithoutCancel(ctx), containerd.WithStdinCloser)
				case <-ctx.Done():
				}
			}()
		}}
	}
	if req.TTY {
		copts = append(copts, cio.WithStreams(stdin, req.Stdout, nil), cio.WithTerminal)
	} else {
		stderr := req.Stderr
		if stderr == nil {
			stderr = req.Stdout
		}
		copts = append(copts, cio.WithStreams(stdin, req.Stdout, stderr))
	}
	execID := "exec-" + ids.Random(6)
	p, err := task.Exec(ctx, execID, &pspec, cio.NewCreator(copts...))
	if err != nil {
		return nil, err
	}
	ch, err := p.Wait(ctx)
	if err != nil {
		_, _ = p.Delete(ctx)
		return nil, err
	}
	if err := p.Start(ctx); err != nil {
		_, _ = p.Delete(ctx)
		return nil, err
	}
	started <- p
	if req.TTY && req.Cols > 0 {
		_ = p.Resize(ctx, uint32(req.Cols), uint32(req.Rows))
	}
	return &proc{p: p, ch: ch, ctx: ctx}, nil
}

func (r *Runtime) Stats(ctx context.Context, name string) (rt.Stats, error) {
	dir := filepath.Join(cgroupDir, name)
	st := rt.Stats{Time: time.Now()}
	if b, err := os.ReadFile(filepath.Join(dir, "memory.current")); err == nil {
		st.MemoryBytes, _ = strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	} else {
		return st, rt.ErrNotRunning
	}
	if b, err := os.ReadFile(filepath.Join(dir, "memory.max")); err == nil {
		st.MemoryLimit, _ = strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "pids.current")); err == nil {
		st.Pids, _ = strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "cpu.stat")); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if f := strings.Fields(line); len(f) == 2 && f[0] == "usage_usec" {
				us, _ := strconv.ParseFloat(f[1], 64)
				st.CPUSeconds = us / 1e6
			}
		}
	}
	return st, nil
}

func (r *Runtime) RootFS(ctx context.Context, name string) (string, error) {
	st, err := r.State(ctx, name)
	if err != nil {
		return "", err
	}
	if st.Phase != rt.PhaseRunning || st.Pid == 0 {
		return "", rt.ErrNotRunning
	}
	if r.isolation == rt.IsolationSandbox {
		// gVisor keeps the rootfs in its own sentry; use the overlay upper via exec instead.
		return "", rt.ErrNoRootFS
	}
	p := fmt.Sprintf("/proc/%d/root", st.Pid)
	if _, err := os.Stat(p); err != nil {
		return "", errors.Join(rt.ErrNotRunning, err)
	}
	return p, nil
}

// RunscConfig is an optional gVisor config file passed to the shim.
var RunscConfig = "/etc/cloudify/runsc.toml"

func (r *Runtime) runtimeOptions() any {
	if r.isolation != rt.IsolationSandbox {
		return nil
	}
	if _, err := os.Stat(RunscConfig); err != nil {
		return nil
	}
	return &runtimeoptions.Options{ConfigPath: RunscConfig}
}

// eofReader calls onEOF once, when the wrapped reader is exhausted.
type eofReader struct {
	r     io.Reader
	once  sync.Once
	onEOF func()
}

func (e *eofReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err != nil {
		e.once.Do(e.onEOF)
	}
	return n, err
}
