package rt

import (
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Advanced holds container options that weaken isolation or reach into the
// server (devices, host network, extra privileges). Setting them needs the
// pods.advanced permission. Containers only.
type Advanced struct {
	// Privileged gives the container every capability and all host devices.
	Privileged bool `json:"privileged,omitempty"`
	// HostNetwork shares the server's network: the pod listens on the
	// server's addresses and has no private network or project names.
	HostNetwork bool `json:"hostNetwork,omitempty"`
	// CapAdd and CapDrop are Linux capabilities without the CAP_ prefix.
	CapAdd  []string `json:"capAdd,omitempty"`
	CapDrop []string `json:"capDrop,omitempty"`
	// Devices are host devices: /dev/x, /dev/x:/dev/y or /dev/x:/dev/y:rwm.
	Devices []string `json:"devices,omitempty"`
	// GPUs is "nvidia" for all NVIDIA GPUs (needs the NVIDIA container
	// toolkit on the server). Intel and AMD GPUs are devices: /dev/dri.
	GPUs string `json:"gpus,omitempty"`
	// Sysctls are namespaced kernel settings, e.g. net.core.somaxconn.
	Sysctls map[string]string `json:"sysctls,omitempty"`
	// Ulimits are resource limits by name (nofile, nproc, memlock, ...).
	Ulimits map[string]Ulimit `json:"ulimits,omitempty"`
	// ExtraHosts are "name:ip" entries added to /etc/hosts.
	ExtraHosts []string `json:"extraHosts,omitempty"`
	// ReadOnlyRootFS makes everything but volumes and /tmp-like mounts read-only.
	ReadOnlyRootFS bool `json:"readOnlyRootFS,omitempty"`
	// Init runs a small init as process 1 that reaps zombie processes.
	Init bool `json:"init,omitempty"`
	// SeccompUnconfined turns off the default seccomp profile (which blocks
	// system calls containers do not need), like Docker's
	// --security-opt seccomp=unconfined. Privileged pods have none either.
	SeccompUnconfined bool `json:"seccompUnconfined,omitempty"`
}

// Ulimit is a soft and hard resource limit (-1 means unlimited).
type Ulimit struct {
	Soft int64 `json:"soft"`
	Hard int64 `json:"hard"`
}

// IsZero reports whether no option is set.
func (a *Advanced) IsZero() bool {
	return a == nil || (!a.Privileged && !a.HostNetwork && len(a.CapAdd) == 0 && len(a.CapDrop) == 0 && len(a.Devices) == 0 &&
		a.GPUs == "" && len(a.Sysctls) == 0 && len(a.Ulimits) == 0 && len(a.ExtraHosts) == 0 && !a.ReadOnlyRootFS && !a.Init &&
		!a.SeccompUnconfined)
}

// Summary lists the options in a few words, for warnings and the console.
func (a *Advanced) Summary() []string {
	if a.IsZero() {
		return nil
	}
	var out []string
	add := func(on bool, s string) {
		if on {
			out = append(out, s)
		}
	}
	add(a.Privileged, "privileged")
	add(a.HostNetwork, "host network")
	add(len(a.CapAdd) > 0, "capabilities +"+strings.Join(a.CapAdd, ",+"))
	add(len(a.CapDrop) > 0, "capabilities -"+strings.Join(a.CapDrop, ",-"))
	add(len(a.Devices) > 0, "devices "+strings.Join(a.Devices, ", "))
	add(a.GPUs != "", a.GPUs+" GPUs")
	add(len(a.Sysctls) > 0, "sysctls")
	add(len(a.Ulimits) > 0, "ulimits")
	add(len(a.ExtraHosts) > 0, "extra hosts")
	add(a.ReadOnlyRootFS, "read-only root")
	add(a.Init, "init")
	add(a.SeccompUnconfined, "no seccomp")
	return out
}

var (
	capRe     = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,31}$`)
	devRe     = regexp.MustCompile(`^/dev/[A-Za-z0-9._/-]+$`)
	hostRe    = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,252})$`)
	sysctlRe  = regexp.MustCompile(`^[a-z0-9_]+(\.[a-zA-Z0-9_-]+)+$`)
	ulimitSet = map[string]bool{"core": true, "cpu": true, "data": true, "fsize": true, "locks": true, "memlock": true, "msgqueue": true,
		"nice": true, "nofile": true, "nproc": true, "rss": true, "rtprio": true, "rttime": true, "sigpending": true, "stack": true, "as": true}
)

// Normalize validates and tidies the options. It returns nil for none.
func (a *Advanced) Normalize() (*Advanced, error) {
	if a.IsZero() {
		return nil, nil
	}
	caps := func(in []string, what string) ([]string, error) {
		seen := map[string]bool{}
		var out []string
		for _, c := range in {
			c = strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(c)), "CAP_")
			if c == "ALL" && what == "drop" {
				out = append(out, c)
				continue
			}
			if !capRe.MatchString(c) {
				return nil, fmt.Errorf("capability %q is not a capability name (e.g. NET_ADMIN)", c)
			}
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
		sort.Strings(out)
		return out, nil
	}
	var err error
	if a.CapAdd, err = caps(a.CapAdd, "add"); err != nil {
		return nil, err
	}
	if a.CapDrop, err = caps(a.CapDrop, "drop"); err != nil {
		return nil, err
	}
	for i, d := range a.Devices {
		d = strings.TrimSpace(d)
		parts := strings.Split(d, ":")
		if len(parts) > 3 || !devRe.MatchString(parts[0]) || (len(parts) > 1 && !devRe.MatchString(parts[1])) ||
			(len(parts) == 3 && strings.Trim(parts[2], "rwm") != "") || strings.Contains(d, "..") {
			return nil, fmt.Errorf("device %q: use /dev/x, /dev/x:/dev/y or /dev/x:/dev/y:rwm", d)
		}
		a.Devices[i] = d
	}
	switch a.GPUs {
	case "", "nvidia":
	case "all":
		a.GPUs = "nvidia"
	default:
		return nil, fmt.Errorf("gpus must be nvidia (Intel and AMD GPUs are devices: /dev/dri)")
	}
	for k := range a.Sysctls {
		if !sysctlRe.MatchString(k) {
			return nil, fmt.Errorf("sysctl %q is not a setting name", k)
		}
		ns := strings.HasPrefix(k, "net.") || strings.HasPrefix(k, "kernel.shm") || strings.HasPrefix(k, "kernel.msg") ||
			k == "kernel.sem" || strings.HasPrefix(k, "fs.mqueue.")
		if !ns {
			return nil, fmt.Errorf("sysctl %s is not per container (allowed: net.*, kernel.shm*, kernel.msg*, kernel.sem, fs.mqueue.*)", k)
		}
		if a.HostNetwork && strings.HasPrefix(k, "net.") {
			return nil, fmt.Errorf("sysctl %s would change the server's network settings (host network)", k)
		}
	}
	for k, u := range a.Ulimits {
		if !ulimitSet[k] {
			return nil, fmt.Errorf("ulimit %q is unknown (e.g. nofile, nproc, memlock)", k)
		}
		if u.Soft < -1 || u.Hard < -1 || (u.Hard != -1 && (u.Soft == -1 || u.Soft > u.Hard)) {
			return nil, fmt.Errorf("ulimit %s: the soft limit must not be above the hard limit", k)
		}
	}
	for i, h := range a.ExtraHosts {
		h = strings.TrimSpace(h)
		name, ip, ok := strings.Cut(h, ":")
		if !ok || !hostRe.MatchString(name) || net.ParseIP(ip) == nil {
			return nil, fmt.Errorf("extra host %q: use name:ip", h)
		}
		a.ExtraHosts[i] = name + ":" + ip
	}
	return a, nil
}

// ParseUlimit reads "nofile=1024:2048" or "nofile=4096".
func ParseUlimit(s string) (string, Ulimit, error) {
	name, val, ok := strings.Cut(strings.TrimSpace(s), "=")
	if !ok {
		return "", Ulimit{}, fmt.Errorf("ulimit %q: use name=soft[:hard]", s)
	}
	parse := func(v string) (int64, error) {
		if v == "unlimited" || v == "-1" {
			return -1, nil
		}
		return strconv.ParseInt(v, 10, 64)
	}
	softS, hardS, two := strings.Cut(val, ":")
	soft, err := parse(softS)
	if err != nil {
		return "", Ulimit{}, fmt.Errorf("ulimit %q: %v", s, err)
	}
	hard := soft
	if two {
		if hard, err = parse(hardS); err != nil {
			return "", Ulimit{}, fmt.Errorf("ulimit %q: %v", s, err)
		}
	}
	return name, Ulimit{Soft: soft, Hard: hard}, nil
}
