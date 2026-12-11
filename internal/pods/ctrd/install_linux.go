package ctrd

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/podnet"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// runInstall runs a pod's install script once (Pterodactyl/Pelican eggs):
// in its own container, as root, with the data volume at /mnt/server, in the
// pod's network (not the server's). The files then belong to whoever owns
// the volume (the image's user), and a marker keeps it from running again.
func (r *Runtime) runInstall(ctx context.Context, in *rt.Instance) error {
	ins := in.Install
	if ins == nil || ins.Image == "" {
		return nil
	}
	name := in.Spec.Name
	volDir := filepath.Join(in.Dir, "volumes", ins.Volume)
	if rt.Installed(volDir) {
		return nil
	}
	if err := os.MkdirAll(volDir, 0o755); err != nil {
		return err
	}
	idir := filepath.Join(in.Dir, ".install")
	if err := os.MkdirAll(idir, 0o755); err != nil {
		return err
	}
	// Eggs are often written on Windows.
	script := strings.ReplaceAll(ins.Script, "\r\n", "\n")
	if err := os.WriteFile(filepath.Join(idir, "install.sh"), []byte(script), 0o755); err != nil {
		return err
	}
	if in.Status != nil {
		in.Status("installing (see the logs)")
	}
	logPath := r.LogPath(name)
	appendLine(logPath, fmt.Sprintf("\n[cloudify] Installing with %s\n", ins.Image))
	// A container pod's log is the server's alone, so the install writes to
	// it as it goes. A sandbox pod writes its log folder itself (it could
	// leave a link there for the shim to follow): the install writes a file
	// of its own, added to the pod's log afterwards.
	jobLog := logPath
	ldir := filepath.Join(in.Dir, ".install-log")
	if r.isolation == rt.IsolationSandbox {
		_ = os.RemoveAll(ldir)
		if err := os.MkdirAll(ldir, 0o755); err != nil {
			return err
		}
		jobLog = filepath.Join(ldir, "install.log")
	}
	entry := ins.Entrypoint
	if len(entry) == 0 {
		entry = []string{"sh"}
	}
	job := rt.Job{
		Name:       name + "-install-" + ids.Random(3),
		Image:      ins.Image,
		Args:       append(append([]string{}, entry...), "/mnt/install/install.sh"),
		Env:        envList(in.Spec.Env, in.SecretEnv),
		Mounts:     []rt.JobMount{{Source: volDir, Dest: "/mnt/server"}, {Source: idir, Dest: "/mnt/install", ReadOnly: true}},
		LogPath:    jobLog,
		Registries: in.Registries,
		NetNS:      podnet.NetnsPath(name),
		ResolvConf: resolvConf(in),
	}
	code, err := r.RunJob(ctx, job)
	if jobLog != logPath {
		_ = rt.AppendFile(logPath, jobLog)
		_ = os.RemoveAll(ldir)
	}
	if err != nil {
		return fmt.Errorf("install: %w", err)
	}
	if code != 0 {
		appendLine(logPath, fmt.Sprintf("[cloudify] The install script failed with exit code %d\n", code))
		return fmt.Errorf("the install script failed with exit code %d (see the logs)", code)
	}
	if err := giveToOwner(volDir); err != nil {
		return err
	}
	appendLine(logPath, "[cloudify] Installed\n")
	return rt.WriteInstalledMarker(volDir, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"))
}

// giveToOwner hands every file under dir to dir's owner (the install ran as
// root; the server usually runs as the image's user).
func giveToOwner(dir string) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || (sys.Uid == 0 && sys.Gid == 0) {
		return nil
	}
	uid, gid := int(sys.Uid), int(sys.Gid)
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		return os.Lchown(p, uid, gid)
	})
}

// appendLine adds to a pod's log; a link in its place is refused (sandbox
// pods write their log folder themselves).
func appendLine(path, s string) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	f, err := rt.OpenNoFollow(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(s)
}
