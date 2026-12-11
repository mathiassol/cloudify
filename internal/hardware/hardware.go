// Package hardware detects what a node is made of: CPU, memory, disks, GPUs,
// network interfaces and which pod runtimes it can host.
package hardware

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// CPU describes processors.
type CPU struct {
	Model   string `json:"model"`
	Cores   int    `json:"cores"`
	Threads int    `json:"threads"`
	KVM     bool   `json:"kvm"` // hardware virt flags + /dev/kvm usable
	Flags   string `json:"-"`
}

// Disk is a mounted filesystem.
type Disk struct {
	Mount   string  `json:"mount"`
	Device  string  `json:"device"`
	FS      string  `json:"fs"`
	TotalGB float64 `json:"totalGB"`
	FreeGB  float64 `json:"freeGB"`
}

// GPU is a PCI display/3D controller.
type GPU struct {
	Vendor string `json:"vendor"`
	Name   string `json:"name"`
	PCI    string `json:"pci"`
}

// NIC is a network interface with addresses.
type NIC struct {
	Name  string   `json:"name"`
	MAC   string   `json:"mac,omitempty"`
	Addrs []string `json:"addrs"`
}

// Runtimes lists available isolation levels.
type Runtimes struct {
	Container bool `json:"container"`
	Sandbox   bool `json:"sandbox"`
	// SandboxNote says why sandboxes are off although gVisor is installed.
	SandboxNote string `json:"sandboxNote,omitempty"`
	VM          bool   `json:"vm"`
}

// Info is a hardware inventory.
type Info struct {
	Hostname   string    `json:"hostname"`
	OS         string    `json:"os"`
	Kernel     string    `json:"kernel"`
	Arch       string    `json:"arch"`
	CPU        CPU       `json:"cpu"`
	MemoryMB   int       `json:"memoryMB"`
	MemFreeMB  int       `json:"memFreeMB"`
	Disks      []Disk    `json:"disks"`
	GPUs       []GPU     `json:"gpus"`
	NICs       []NIC     `json:"nics"`
	PublicIP   string    `json:"publicIp,omitempty"`
	Runtimes   Runtimes  `json:"runtimes"`
	CgroupV2   bool      `json:"cgroupV2"`
	DetectedAt time.Time `json:"detectedAt"`
}

// Detect inventories the local machine. It never fails hard: missing data
// is left empty.
func Detect(ctx context.Context) Info {
	in := Info{Arch: runtime.GOARCH, DetectedAt: time.Now().UTC()}
	in.Hostname, _ = os.Hostname()
	in.OS = osRelease()
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		in.Kernel = strings.TrimSpace(string(b))
	}
	if f, err := os.Open("/proc/cpuinfo"); err == nil {
		in.CPU = ParseCPUInfo(f)
		f.Close()
	}
	if in.CPU.Threads == 0 {
		in.CPU.Threads = runtime.NumCPU()
	}
	if f, err := os.Open("/proc/meminfo"); err == nil {
		in.MemoryMB, in.MemFreeMB = ParseMemInfo(f)
		f.Close()
	}
	_, kvmErr := os.Stat("/dev/kvm")
	in.CPU.KVM = kvmErr == nil && (strings.Contains(in.CPU.Flags, " vmx") || strings.Contains(in.CPU.Flags, " svm"))
	in.Disks = disks()
	in.GPUs = gpus()
	in.NICs = nics()
	_, err := os.Stat("/sys/fs/cgroup/cgroup.controllers")
	in.CgroupV2 = err == nil
	in.Runtimes.Container = has("containerd") && has("runc")
	in.Runtimes.Sandbox = in.Runtimes.Container && has("runsc")
	if in.Runtimes.Sandbox {
		if note := sandboxMismatch(ctx); note != "" {
			in.Runtimes.Sandbox, in.Runtimes.SandboxNote = false, note
		}
	}
	in.Runtimes.VM = in.CPU.KVM && has("qemu-system-x86_64", "qemu-system-aarch64")
	in.PublicIP = PublicIP(ctx)
	return in
}

func has(bins ...string) bool {
	for _, b := range bins {
		if _, err := exec.LookPath(b); err == nil {
			return true
		}
	}
	return false
}

func osRelease() string {
	b, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return runtime.GOOS
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "PRETTY_NAME=") {
			return strings.Trim(strings.TrimPrefix(l, "PRETTY_NAME="), `"`)
		}
	}
	return runtime.GOOS
}

// ParseCPUInfo parses /proc/cpuinfo.
func ParseCPUInfo(r io.Reader) CPU {
	var c CPU
	cores := map[string]bool{}
	var phys, coreID string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch k {
		case "processor":
			c.Threads++
		case "model name", "Model":
			if c.Model == "" {
				c.Model = v
			}
		case "physical id":
			phys = v
		case "core id":
			coreID = v
			cores[phys+"/"+coreID] = true
		case "flags", "Features":
			if c.Flags == "" {
				c.Flags = " " + v
			}
		}
	}
	c.Cores = len(cores)
	if c.Cores == 0 {
		c.Cores = c.Threads
	}
	return c
}

// ParseMemInfo returns total and available MB from /proc/meminfo.
func ParseMemInfo(r io.Reader) (total, avail int) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		kb, _ := strconv.Atoi(f[1])
		switch f[0] {
		case "MemTotal:":
			total = kb / 1024
		case "MemAvailable:":
			avail = kb / 1024
		}
	}
	return
}

var realFS = map[string]bool{"ext4": true, "xfs": true, "btrfs": true, "zfs": true, "ext3": true, "f2fs": true, "bcachefs": true}

func disks() []Disk {
	out := []Disk{}
	f, err := os.Open("/proc/mounts")
	if err != nil {
		return out
	}
	defer f.Close()
	seen := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		p := strings.Fields(sc.Text())
		if len(p) < 3 || !realFS[p[2]] || seen[p[0]] {
			continue
		}
		seen[p[0]] = true
		total, free := statfs(p[1])
		if total == 0 {
			continue
		}
		out = append(out, Disk{Mount: p[1], Device: p[0], FS: p[2], TotalGB: round1(total), FreeGB: round1(free)})
	}
	return out
}

func round1(f float64) float64 { return float64(int(f*10+0.5)) / 10 }

var pciVendors = map[string]string{"0x10de": "NVIDIA", "0x1002": "AMD", "0x8086": "Intel", "0x1af4": "Virtio", "0x1414": "Microsoft"}

func gpus() []GPU {
	out := []GPU{}
	devs, _ := filepath.Glob("/sys/bus/pci/devices/*")
	for _, d := range devs {
		cls, err := os.ReadFile(filepath.Join(d, "class"))
		if err != nil || !strings.HasPrefix(strings.TrimSpace(string(cls)), "0x03") {
			continue
		}
		ven, _ := os.ReadFile(filepath.Join(d, "vendor"))
		dev, _ := os.ReadFile(filepath.Join(d, "device"))
		v := strings.TrimSpace(string(ven))
		name := pciVendors[v]
		if name == "" {
			name = v
		}
		out = append(out, GPU{Vendor: name, Name: name + " " + strings.TrimSpace(string(dev)), PCI: filepath.Base(d)})
	}
	return out
}

func nics() []NIC {
	out := []NIC{}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback != 0 || strings.HasPrefix(i.Name, "cf") || strings.HasPrefix(i.Name, "veth") || strings.HasPrefix(i.Name, "docker") {
			continue
		}
		n := NIC{Name: i.Name, MAC: i.HardwareAddr.String(), Addrs: []string{}}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			n.Addrs = append(n.Addrs, a.String())
		}
		if len(n.Addrs) > 0 {
			out = append(out, n)
		}
	}
	return out
}

// PrimaryIPv4 returns the LAN address used for the default route.
func PrimaryIPv4() string {
	c, err := net.Dial("udp", "1.1.1.1:53")
	if err != nil {
		return ""
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String()
}

// PublicIP asks Cloudflare's trace endpoint for our public IPv4.
func PublicIP(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://1.1.1.1/cdn-cgi/trace", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "ip=") {
			return strings.TrimPrefix(l, "ip=")
		}
	}
	return ""
}

// IsLocalIP reports whether ip is assigned to one of this machine's
// interfaces. A public IP that is local means there is no NAT router in front
// (typical for VPS and dedicated servers): incoming ports need no forwarding.
func IsLocalIP(ip string) bool {
	want := net.ParseIP(ip)
	if want == nil {
		return false
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(want) {
			return true
		}
	}
	return false
}

// PublicIPv6 returns a global IPv6 address on one of this server's
// interfaces ("" when it has none). Temporary (privacy) addresses are
// avoided by preferring the address the kernel would use for an outgoing
// connection.
func PublicIPv6() string {
	if c, err := net.Dial("udp6", "[2606:4700:4700::1111]:53"); err == nil {
		ip := c.LocalAddr().(*net.UDPAddr).IP
		c.Close()
		if globalV6(ip) {
			return ip.String()
		}
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && globalV6(n.IP) {
			return n.IP.String()
		}
	}
	return ""
}

// globalV6 reports whether ip is a globally routable IPv6 address (not
// link-local, unique-local or IPv4-mapped).
func globalV6(ip net.IP) bool {
	if ip == nil || ip.To4() != nil || !ip.IsGlobalUnicast() {
		return false
	}
	return ip[0]&0xfe != 0xfc // fc00::/7 is unique-local
}
