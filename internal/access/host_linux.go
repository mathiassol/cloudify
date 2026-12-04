//go:build linux

package access

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mathiassol/cloudify/internal/fsutil"
)

type linuxHost struct{}

func newHost() host { return linuxHost{} }

func (linuxHost) supported() bool { return true }

// accounts lists root and regular users with a login shell.
func (linuxHost) accounts() []account {
	out := []account{{Name: "root", Home: "/root"}}
	f, err := os.Open("/etc/passwd")
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		p := strings.Split(sc.Text(), ":")
		if len(p) < 7 {
			continue
		}
		uid, _ := strconv.Atoi(p[2])
		gid, _ := strconv.Atoi(p[3])
		shell := p[6]
		if uid < 1000 || uid == 65534 || strings.HasSuffix(shell, "nologin") || strings.HasSuffix(shell, "false") || p[5] == "" {
			continue
		}
		if st, err := os.Stat(p[5]); err == nil && st.IsDir() {
			out = append(out, account{Name: p[0], Home: p[5], UID: uid, GID: gid})
		}
	}
	return out
}

func keyPath(a account) string { return filepath.Join(a.Home, ".ssh", "authorized_keys") }

func (linuxHost) readKeys(a account) (string, error) {
	b, err := os.ReadFile(keyPath(a))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return string(b), err
}

// writeKeys replaces authorized_keys atomically with sshd's expected modes.
func (linuxHost) writeKeys(a account, content string) error {
	dir := filepath.Join(a.Home, ".ssh")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	_ = os.Chown(dir, a.UID, a.GID)
	if err := fsutil.WriteFile(keyPath(a), []byte(content), 0o600); err != nil {
		return err
	}
	return os.Chown(keyPath(a), a.UID, a.GID)
}

func sshdBinary() string {
	for _, p := range []string{"/usr/sbin/sshd", "/usr/local/sbin/sshd", "/sbin/sshd"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func run(timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	return string(out), err
}

func (linuxHost) sshdConfig() (string, error) {
	bin := sshdBinary()
	if bin == "" {
		return "", nil
	}
	// sshd -T needs the privilege-separation directory on some systems.
	_ = os.MkdirAll("/run/sshd", 0o755)
	return run(10*time.Second, bin, "-T")
}

func (linuxHost) authLog(since time.Time, pattern string) (string, error) {
	if _, err := exec.LookPath("journalctl"); err != nil {
		return "", err
	}
	args := []string{"-q", "--no-pager", "-o", "short-iso", "--since", since.Local().Format("2006-01-02 15:04:05"),
		"-t", "sshd", "-t", "sshd-session", "-n", "20000"}
	out, err := run(20*time.Second, "journalctl", append(args, "-g", pattern)...)
	if err != nil && strings.Contains(out, "-g") {
		// journalctl without PCRE support: filter here.
		out, err = run(20*time.Second, "journalctl", args...)
		re := regexp.MustCompile(pattern)
		var keep []string
		for _, l := range strings.Split(out, "\n") {
			if re.MatchString(l) {
				keep = append(keep, l)
			}
		}
		out = strings.Join(keep, "\n")
	}
	if err != nil && strings.TrimSpace(out) == "" {
		return "", nil // no matching entries
	}
	return out, nil
}

const dropIn = "/etc/ssh/sshd_config.d/01-cloudify.conf"

const dropInBody = `# Managed by Cloudify (Console > SSH > Server access). Remove there, not here.
PasswordAuthentication no
KbdInteractiveAuthentication no
`

var includeRe = regexp.MustCompile(`(?mi)^\s*Include\s+.*sshd_config\.d`)

func (linuxHost) setPasswordLogin(disabled bool) (bool, error) {
	bin := sshdBinary()
	if bin == "" {
		return false, errors.New("sshd is not installed")
	}
	cur, _ := os.ReadFile(dropIn)
	if disabled == (string(cur) == dropInBody) {
		return false, nil
	}
	if disabled {
		main, _ := os.ReadFile("/etc/ssh/sshd_config")
		if !includeRe.Match(main) {
			return false, errors.New("/etc/ssh/sshd_config does not include sshd_config.d; set PasswordAuthentication no there by hand")
		}
		if err := os.MkdirAll(filepath.Dir(dropIn), 0o755); err != nil {
			return false, err
		}
		if err := fsutil.WriteFile(dropIn, []byte(dropInBody), 0o644); err != nil {
			return false, err
		}
	} else if err := os.Remove(dropIn); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	_ = os.MkdirAll("/run/sshd", 0o755)
	if out, err := run(10*time.Second, bin, "-t"); err != nil {
		if disabled {
			_ = os.Remove(dropIn)
		}
		return false, fmt.Errorf("sshd rejected the configuration: %s", strings.TrimSpace(out))
	}
	return true, reloadSSHD()
}

// reloadSSHD makes a running sshd pick up its configuration (systemd units
// "ssh" on Debian/Ubuntu and "sshd" elsewhere, SysV, or SIGHUP via the pid
// file). When sshd is not running the new configuration applies on start.
func reloadSSHD() error {
	for _, c := range [][]string{{"systemctl", "reload", "ssh"}, {"systemctl", "reload", "sshd"}, {"service", "ssh", "reload"}, {"service", "sshd", "reload"}} {
		if _, err := run(15*time.Second, c[0], c[1:]...); err == nil {
			return nil
		}
	}
	for _, f := range []string{"/run/sshd.pid", "/var/run/sshd.pid"} {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || pid <= 1 {
			continue
		}
		if p, err := os.FindProcess(pid); err == nil && p.Signal(syscall.SIGHUP) == nil {
			return nil
		}
	}
	if out, _ := run(5*time.Second, "pgrep", "-x", "sshd"); strings.TrimSpace(out) == "" {
		return nil // not running: applies when it starts
	}
	return errors.New("could not reload sshd; restart it to apply the change")
}
