//go:build linux

// Package qemu runs fully isolated pods as KVM virtual machines booted from
// cloud images, configured with cloud-init and reached over SSH.
package qemu

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// Images maps OS image names to cloud image URLs per architecture.
var Images = map[string]map[string]string{
	"ubuntu-24.04": {
		"amd64": "https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img",
		"arm64": "https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-arm64.img",
	},
	"ubuntu-22.04": {
		"amd64": "https://cloud-images.ubuntu.com/jammy/current/jammy-server-cloudimg-amd64.img",
		"arm64": "https://cloud-images.ubuntu.com/jammy/current/jammy-server-cloudimg-arm64.img",
	},
	"debian-12": {
		"amd64": "https://cloud.debian.org/images/cloud/bookworm/latest/debian-12-genericcloud-amd64.qcow2",
		"arm64": "https://cloud.debian.org/images/cloud/bookworm/latest/debian-12-genericcloud-arm64.qcow2",
	},
	"debian-13": {
		"amd64": "https://cloud.debian.org/images/cloud/trixie/latest/debian-13-genericcloud-amd64.qcow2",
		"arm64": "https://cloud.debian.org/images/cloud/trixie/latest/debian-13-genericcloud-arm64.qcow2",
	},
}

// Runtime implements rt.Runtime with QEMU/KVM.
type Runtime struct {
	podDir    string
	imagesDir string
	signer    ssh.Signer
	mu        sync.Mutex
	dl        map[string]*sync.Mutex
}

// New returns the VM runtime.
func New(podDir, imagesDir string) *Runtime {
	return &Runtime{podDir: podDir, imagesDir: imagesDir, dl: map[string]*sync.Mutex{}}
}

// SetSigner sets the SSH key used to reach guests.
func (r *Runtime) SetSigner(s ssh.Signer) { r.signer = s }

func (r *Runtime) Name() string { return rt.IsolationVM }

func qemuBin() string {
	if runtime.GOARCH == "arm64" {
		return "qemu-system-aarch64"
	}
	return "qemu-system-x86_64"
}

func (r *Runtime) Available(context.Context) error {
	if _, err := os.Stat("/dev/kvm"); err != nil {
		return fmt.Errorf("%w: /dev/kvm missing (enable virtualization)", rt.ErrUnavailable)
	}
	if _, err := exec.LookPath(qemuBin()); err != nil {
		return fmt.Errorf("%w: %s not installed", rt.ErrUnavailable, qemuBin())
	}
	return nil
}

func (r *Runtime) vmDir(name string) string    { return filepath.Join(r.podDir, name, "vm") }
func (r *Runtime) LogPath(name string) string  { return filepath.Join(r.podDir, name, "console.log") }
func (r *Runtime) pidFile(name string) string  { return filepath.Join(r.vmDir(name), "qemu.pid") }
func (r *Runtime) qmpSock(name string) string  { return filepath.Join(r.vmDir(name), "qmp.sock") }
func (r *Runtime) genFile(name string) string  { return filepath.Join(r.vmDir(name), "generation") }
func (r *Runtime) metaFile(name string) string { return filepath.Join(r.vmDir(name), "meta.json") }

type meta struct {
	IP        string    `json:"ip"`
	StartedAt time.Time `json:"startedAt"`
}

// baseImage downloads (once) and returns the path of an OS image.
func (r *Runtime) baseImage(ctx context.Context, name string) (string, error) {
	urls, ok := Images[name]
	if !ok {
		return "", fmt.Errorf("unknown VM image %q (available: ubuntu-24.04, ubuntu-22.04, debian-12, debian-13)", name)
	}
	url := urls[runtime.GOARCH]
	if url == "" {
		return "", fmt.Errorf("image %q not available for %s", name, runtime.GOARCH)
	}
	r.mu.Lock()
	lk := r.dl[name]
	if lk == nil {
		lk = &sync.Mutex{}
		r.dl[name] = lk
	}
	r.mu.Unlock()
	lk.Lock()
	defer lk.Unlock()
	dst := filepath.Join(r.imagesDir, name+"-"+runtime.GOARCH+".qcow2")
	if _, err := os.Stat(dst); err == nil {
		return dst, nil
	}
	if err := os.MkdirAll(r.imagesDir, 0o755); err != nil {
		return "", err
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("download %s: %w", name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("download %s: HTTP %d", name, resp.StatusCode)
	}
	tmp := dst + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		os.Remove(tmp)
		return "", fmt.Errorf("download %s: %w", name, err)
	}
	f.Close()
	return dst, os.Rename(tmp, dst)
}

// MAC derives a stable locally administered MAC for a pod.
func MAC(name string) string {
	h := sha1.Sum([]byte(name))
	return fmt.Sprintf("52:54:00:%02x:%02x:%02x", h[0], h[1], h[2])
}

func (r *Runtime) Ensure(ctx context.Context, in *rt.Instance) error {
	name := in.Spec.Name
	st, _ := r.State(ctx, name)
	if st.Phase == rt.PhaseRunning {
		if st.Generation == in.Generation {
			return nil
		}
		// Spec changed (cpu/memory/...): restart with the new parameters; the disk is kept.
		if err := r.Stop(ctx, name, 60*time.Second); err != nil {
			return err
		}
	}
	if in.Tap == "" {
		return errors.New("vm: tap device not provided")
	}
	dir := r.vmDir(name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	disk := filepath.Join(dir, "disk.qcow2")
	if _, err := os.Stat(disk); err != nil {
		base, err := r.baseImage(ctx, in.Spec.Image)
		if err != nil {
			return err
		}
		size := strconv.Itoa(in.Spec.DiskGB) + "G"
		if out, err := exec.CommandContext(ctx, "qemu-img", "create", "-f", "qcow2", "-F", "qcow2", "-b", base, disk, size).CombinedOutput(); err != nil {
			return fmt.Errorf("qemu-img: %v: %s", err, out)
		}
		_ = os.Remove(r.hostKeyFile(name)) // a fresh disk makes new host keys
	} else if in.Spec.DiskGB > 0 {
		// Grow (never shrink) when the requested size increased.
		_ = exec.CommandContext(ctx, "qemu-img", "resize", disk, strconv.Itoa(in.Spec.DiskGB)+"G").Run()
	}
	seed, err := r.writeSeed(ctx, in)
	if err != nil {
		return err
	}
	cpus := int(math.Ceil(in.Spec.CPU))
	if cpus < 1 {
		cpus = 1
	}
	mem := in.Spec.MemoryMB
	if mem < 256 {
		mem = 1024
	}
	_ = os.Remove(r.qmpSock(name))
	args := []string{
		"-name", "cfy-" + name,
		"-machine", machine(), "-cpu", "host", "-smp", strconv.Itoa(cpus), "-m", strconv.Itoa(mem),
		"-drive", "file=" + disk + ",if=virtio,format=qcow2,discard=unmap",
		"-drive", "file=" + seed + ",if=virtio,format=raw,readonly=on",
		"-netdev", "tap,id=n0,ifname=" + in.Tap + ",script=no,downscript=no",
		"-device", "virtio-net-pci,netdev=n0,mac=" + MAC(name),
		"-device", "virtio-rng-pci",
		"-display", "none", "-vga", "none",
		"-chardev", "file,id=ser0,path=" + r.LogPath(name) + ",append=on", "-serial", "chardev:ser0",
		"-qmp", "unix:" + r.qmpSock(name) + ",server=on,wait=off",
		"-pidfile", r.pidFile(name), "-daemonize",
	}
	if out, err := launch(ctx, "cfy-vm-"+name, qemuBin(), args); err != nil {
		return fmt.Errorf("qemu: %v: %s", err, strings.TrimSpace(string(out)))
	}
	_ = os.WriteFile(r.genFile(name), []byte(strconv.FormatInt(in.Generation, 10)), 0o600)
	b, _ := json.Marshal(meta{IP: in.IP.String(), StartedAt: time.Now().UTC()})
	return os.WriteFile(r.metaFile(name), b, 0o600)
}

func machine() string {
	if runtime.GOARCH == "arm64" {
		return "virt,accel=kvm"
	}
	return "q35,accel=kvm"
}

func (r *Runtime) writeSeed(ctx context.Context, in *rt.Instance) (string, error) {
	dir := filepath.Join(r.vmDir(in.Spec.Name), "seed")
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := in.Spec.Name
	userData := "#cloud-config\nhostname: " + name + "\nmanage_etc_hosts: true\ndisable_root: false\nssh_pwauth: false\n" +
		"users:\n  - default\n  - name: root\n    lock_passwd: true\n    ssh_authorized_keys:\n      - " + strings.TrimSpace(in.AuthorizedKey) + "\n" +
		"growpart:\n  mode: auto\n  devices: ['/']\n"
	if len(in.Spec.Env) > 0 || len(in.SecretEnv) > 0 {
		userData += "write_files:\n  - path: /etc/cloudify/env\n    permissions: '0600'\n    content: |\n"
		for k, v := range in.Spec.Env {
			userData += "      " + k + "=" + shellQuote(v) + "\n"
		}
		for k, v := range in.SecretEnv {
			userData += "      " + k + "=" + shellQuote(v) + "\n"
		}
	}
	meta := fmt.Sprintf("instance-id: %s-%d\nlocal-hostname: %s\n", name, in.Generation, name)
	// Project VMs resolve names through the server's pod name service (other
	// pods of the project, cluster services); others use public resolvers.
	dns := "[1.1.1.1, 8.8.8.8]"
	search := ""
	if len(in.DNS) > 0 {
		dns = "[" + strings.Join(in.DNS, ", ") + "]"
		if len(in.DNSSearch) > 0 {
			search = "\n      search: [" + strings.Join(in.DNSSearch, ", ") + "]"
		}
	}
	netcfg := fmt.Sprintf("version: 2\nethernets:\n  eth0:\n    match:\n      macaddress: \"%s\"\n    set-name: eth0\n    addresses: [%s/%d]\n    routes:\n      - to: default\n        via: %s\n    nameservers:\n      addresses: %s%s\n",
		MAC(name), in.IP, in.PrefixLen, in.Gateway, dns, search)
	files := map[string]string{"user-data": userData, "meta-data": meta, "network-config": netcfg}
	for k, v := range files {
		if err := os.WriteFile(filepath.Join(dir, k), []byte(v), 0o600); err != nil {
			return "", err
		}
	}
	iso := filepath.Join(r.vmDir(name), "seed.iso")
	tool := "genisoimage"
	if _, err := exec.LookPath(tool); err != nil {
		tool = "mkisofs"
	}
	cmd := exec.CommandContext(ctx, tool, "-output", iso, "-volid", "cidata", "-joliet", "-rock", "user-data", "meta-data", "network-config")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%s: %v: %s", tool, err, out)
	}
	return iso, nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (r *Runtime) pid(name string) int {
	b, err := os.ReadFile(r.pidFile(name))
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pid <= 0 {
		return 0
	}
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil || !strings.Contains(string(cmdline), "cfy-"+name) {
		return 0
	}
	return pid
}

func (r *Runtime) State(ctx context.Context, name string) (rt.State, error) {
	if _, err := os.Stat(r.vmDir(name)); err != nil {
		return rt.State{Phase: rt.PhaseMissing}, nil
	}
	gb, _ := os.ReadFile(r.genFile(name))
	gen, _ := strconv.ParseInt(strings.TrimSpace(string(gb)), 10, 64)
	st := rt.State{Phase: rt.PhaseExited, Generation: gen}
	if pid := r.pid(name); pid > 0 {
		st.Phase, st.Pid = rt.PhaseRunning, pid
		var m meta
		if b, err := os.ReadFile(r.metaFile(name)); err == nil && json.Unmarshal(b, &m) == nil {
			st.StartedAt = m.StartedAt
		}
	}
	return st, nil
}

// qmp sends one command over the QMP socket.
func (r *Runtime) qmp(name, command string) error {
	c, err := net.DialTimeout("unix", r.qmpSock(name), 3*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	rd := bufio.NewReader(c)
	if _, err := rd.ReadString('\n'); err != nil { // greeting
		return err
	}
	for _, cmd := range []string{`{"execute":"qmp_capabilities"}`, `{"execute":"` + command + `"}`} {
		if _, err := c.Write([]byte(cmd + "\n")); err != nil {
			return err
		}
		if _, err := rd.ReadString('\n'); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) Stop(ctx context.Context, name string, timeout time.Duration) error {
	pid := r.pid(name)
	if pid == 0 {
		return nil
	}
	_ = r.qmp(name, "system_powerdown")
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if r.pid(name) == 0 {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	_ = r.qmp(name, "quit")
	time.Sleep(time.Second)
	if p := r.pid(name); p > 0 {
		_ = syscall.Kill(p, syscall.SIGKILL)
	}
	return nil
}

// Remove stops the VM. The disk lives in the pod dir and is deleted only when
// the pod itself is deleted.
func (r *Runtime) Remove(ctx context.Context, name string) error {
	return r.Stop(ctx, name, 30*time.Second)
}

func (r *Runtime) guestIP(name string) (string, error) {
	var m meta
	b, err := os.ReadFile(r.metaFile(name))
	if err != nil || json.Unmarshal(b, &m) != nil || m.IP == "" {
		return "", rt.ErrNotRunning
	}
	return m.IP, nil
}

// Dial opens an SSH connection to the guest as root.
func (r *Runtime) Dial(ctx context.Context, name string) (*ssh.Client, error) {
	if r.pid(name) == 0 {
		return nil, rt.ErrNotRunning
	}
	if r.signer == nil {
		return nil, errors.New("vm: no SSH key configured")
	}
	ip, err := r.guestIP(name)
	if err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", net.JoinHostPort(ip, "22"))
	if err != nil {
		return nil, fmt.Errorf("VM is still booting (ssh not reachable yet): %w", err)
	}
	cfg := &ssh.ClientConfig{User: "root", Auth: []ssh.AuthMethod{ssh.PublicKeys(r.signer)},
		HostKeyCallback: r.pinnedHostKey(name),
		Timeout:         10 * time.Second}
	c, chans, reqs, err := ssh.NewClientConn(conn, ip, cfg)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("VM ssh login failed (cloud-init may still be running): %w", err)
	}
	return ssh.NewClient(c, chans, reqs), nil
}

type sshProc struct {
	client *ssh.Client
	sess   *ssh.Session
}

func (p *sshProc) Resize(_ context.Context, cols, rows uint16) error {
	return p.sess.WindowChange(int(rows), int(cols))
}

func (p *sshProc) Wait(ctx context.Context) (int, error) {
	done := make(chan error, 1)
	go func() { done <- p.sess.Wait() }()
	defer p.client.Close()
	select {
	case err := <-done:
		var ee *ssh.ExitError
		if errors.As(err, &ee) {
			return ee.ExitStatus(), nil
		}
		if err != nil {
			return -1, err
		}
		return 0, nil
	case <-ctx.Done():
		return -1, ctx.Err()
	}
}

func (p *sshProc) Kill(context.Context) error {
	_ = p.sess.Signal(ssh.SIGKILL)
	return p.sess.Close()
}

func (r *Runtime) Exec(ctx context.Context, name string, req rt.ExecRequest) (rt.Process, error) {
	c, err := r.Dial(ctx, name)
	if err != nil {
		return nil, err
	}
	sess, err := c.NewSession()
	if err != nil {
		c.Close()
		return nil, err
	}
	sess.Stdin, sess.Stdout = req.Stdin, req.Stdout
	sess.Stderr = req.Stderr
	if sess.Stderr == nil {
		sess.Stderr = req.Stdout
	}
	if req.TTY {
		cols, rows := int(req.Cols), int(req.Rows)
		if cols == 0 {
			cols, rows = 120, 32
		}
		if err := sess.RequestPty("xterm-256color", rows, cols, ssh.TerminalModes{ssh.ECHO: 1}); err != nil {
			c.Close()
			return nil, err
		}
	}
	cmd := ""
	for i, a := range req.Cmd {
		if i > 0 {
			cmd += " "
		}
		cmd += shellQuote(a)
	}
	if req.WorkDir != "" {
		cmd = "cd " + shellQuote(req.WorkDir) + " && " + cmd
	}
	if err := sess.Start(cmd); err != nil {
		c.Close()
		return nil, err
	}
	return &sshProc{client: c, sess: sess}, nil
}

// SFTP opens an SFTP session to the guest.
func (r *Runtime) SFTP(ctx context.Context, name string) (*sftp.Client, io.Closer, error) {
	c, err := r.Dial(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	s, err := sftp.NewClient(c)
	if err != nil {
		c.Close()
		return nil, nil, err
	}
	return s, c, nil
}

func (r *Runtime) Stats(ctx context.Context, name string) (rt.Stats, error) {
	pid := r.pid(name)
	if pid == 0 {
		return rt.Stats{}, rt.ErrNotRunning
	}
	st := rt.Stats{Time: time.Now()}
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
		s := string(b)
		if i := strings.LastIndexByte(s, ')'); i > 0 {
			f := strings.Fields(s[i+1:])
			if len(f) > 13 {
				ut, _ := strconv.ParseFloat(f[11], 64)
				stt, _ := strconv.ParseFloat(f[12], 64)
				st.CPUSeconds = (ut + stt) / 100 // USER_HZ
			}
		}
	}
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid)); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(l, "VmRSS:") {
				f := strings.Fields(l)
				if len(f) >= 2 {
					kb, _ := strconv.ParseUint(f[1], 10, 64)
					st.MemoryBytes = kb * 1024
				}
			}
		}
	}
	return st, nil
}

func (r *Runtime) RootFS(context.Context, string) (string, error) { return "", rt.ErrNoRootFS }

// launch starts qemu outside the daemon's cgroup when systemd is present so
// VMs survive cloudifyd restarts and upgrades.
func launch(ctx context.Context, unit, bin string, args []string) ([]byte, error) {
	if _, err := os.Stat("/run/systemd/system"); err == nil {
		if sr, err := exec.LookPath("systemd-run"); err == nil {
			_ = exec.Command("systemctl", "reset-failed", unit+".scope").Run()
			full := append([]string{"--scope", "--quiet", "--collect", "--unit", unit, "--", bin}, args...)
			out, err := exec.CommandContext(ctx, sr, full...).CombinedOutput()
			if err == nil {
				return out, nil
			}
		}
	}
	return exec.CommandContext(ctx, bin, args...).CombinedOutput()
}

// hostKeyFile holds the VM's SSH host key, recorded at the first login.
func (r *Runtime) hostKeyFile(name string) string {
	return filepath.Join(r.vmDir(name), "ssh_host_key")
}

// pinnedHostKey trusts the guest's host key the first time (it is created
// inside the fresh VM) and refuses a different key afterwards, so another
// machine on the pod network cannot pose as the VM. A new disk resets it.
func (r *Runtime) pinnedHostKey(name string) ssh.HostKeyCallback {
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		path := r.hostKeyFile(name)
		got := key.Marshal()
		if want, err := os.ReadFile(path); err == nil {
			if string(want) != string(got) {
				return errors.New("the VM's SSH host key changed: refusing to connect (reinstall the VM if this was expected)")
			}
			return nil
		}
		return os.WriteFile(path, got, 0o600)
	}
}
