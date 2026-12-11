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
	marker := filepath.Join(volDir, rt.InstalledMarker)
	if _, err := os.Stat(marker); err == nil {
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
		LogPath:    logPath,
		Registries: in.Registries,
		NetNS:      podnet.NetnsPath(name),
		ResolvConf: resolvConf(in),
	}
	code, err := r.RunJob(ctx, job)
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
	return os.WriteFile(marker, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644)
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

func appendLine(path, s string) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(s)
}
