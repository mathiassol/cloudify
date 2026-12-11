// Package rt defines the pod runtime contract shared by the container
// (containerd: runc / gVisor) and VM (QEMU/KVM) implementations.
package rt

import (
	"context"
	"errors"
	"io"
	"net"
	"path/filepath"
	"time"
)

// Isolation levels.
const (
	IsolationContainer = "container" // runc
	IsolationSandbox   = "sandbox"   // gVisor runsc
	IsolationVM        = "vm"        // QEMU + KVM
)

// Volume is a persistent directory mounted into the pod.
type Volume struct {
	Name string `json:"name"`
	Path string `json:"path"`
	// From mounts another pod's volume of the same name (a volume shared
	// between services, as in Compose). Both pods run on the same server.
	From string `json:"from,omitempty"`
	// ReadOnly mounts it read-only.
	ReadOnly bool `json:"readOnly,omitempty"`
}

// File is a small file written into the pod (a config file, as Compose
// bind-mounts or "configs"). Content is the text; Mode defaults to 0644.
type File struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Mode    int    `json:"mode,omitempty"`
}

// Port is a port the workload listens on.
type Port struct {
	Name     string `json:"name,omitempty"`
	Port     int    `json:"port"`
	Protocol string `json:"protocol,omitempty"` // tcp (default) | udp
}

// Spec is the runtime-facing subset of a pod.
type Spec struct {
	Name      string   `json:"name"`
	Isolation string   `json:"isolation"`
	Image     string   `json:"image"`
	Command   []string `json:"command,omitempty"`
	// Entrypoint and Args replace the image's ENTRYPOINT and CMD separately
	// (Compose semantics); Command replaces both at once.
	Entrypoint []string  `json:"entrypoint,omitempty"`
	Args       []string  `json:"args,omitempty"`
	User       string    `json:"user,omitempty"`  // "uid[:gid]" or a user name from the image
	ShmMB      int       `json:"shmMB,omitempty"` // size of /dev/shm in MB (default 64)
	Advanced   *Advanced `json:"advanced,omitempty"`
	Files      []File    `json:"files,omitempty"`
	// Console feeds the program's stdin from a pipe the server writes to.
	Console    bool              `json:"console,omitempty"`
	WorkingDir string            `json:"workingDir,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	CPU        float64           `json:"cpu,omitempty"`      // cores, 0 = unlimited
	MemoryMB   int               `json:"memoryMB,omitempty"` // 0 = unlimited (containers) / 1024 (vm)
	DiskGB     int               `json:"diskGB,omitempty"`   // vm root disk
	Volumes    []Volume          `json:"volumes,omitempty"`
	Ports      []Port            `json:"ports,omitempty"`
	// Network is the private network the pod belongs to ("" = isolated).
	Network string `json:"network,omitempty"`
}

// Instance is everything a runtime needs to materialise a pod.
type Instance struct {
	Spec Spec
	// Generation changes whenever the spec changes; runtimes label instances
	// with it so the reconciler can detect drift.
	Generation int64
	IP         net.IP
	Gateway    net.IP
	PrefixLen  int
	// Dir is the pod's state dir (volumes/, logs, VM disks).
	Dir string
	// SecretEnv / SecretFiles are resolved secrets injected at start.
	SecretEnv   map[string]string
	SecretFiles map[string][]byte
	// DNS overrides the pod's resolvers (project pods use the server's
	// name service); DNSSearch are its search domains.
	DNS       []string
	DNSSearch []string
	// Tap is the VM tap device on the pod bridge.
	Tap string
	// AuthorizedKey is the gateway public key (VM guests).
	AuthorizedKey string
	// Registries supplies logins for pulling the image (nil: anonymous).
	Registries RegistryAuth
	// Install runs once, after the instance is created and before its
	// first start (game server eggs).
	Install *Install
	// BeforeStart runs before every start, after Install (config files).
	BeforeStart func(ctx context.Context) error
	// Status reports progress (e.g. "installing").
	Status func(msg string)
}

// Install is a one-time setup step: Script runs in Image (as root) with the
// volume Volume mounted at /mnt/server, in the pod's network.
type Install struct {
	Image      string   `json:"image"`
	Entrypoint []string `json:"entrypoint,omitempty"` // default: sh
	Script     string   `json:"script"`
	Volume     string   `json:"volume"`
}

// InstalledMarker is written into the volume once the install ran; delete
// it to install again.
const InstalledMarker = ".cloudify-installed"

// Phase of a runtime instance.
type Phase string

const (
	PhaseMissing Phase = "missing"
	PhaseCreated Phase = "created"
	PhaseRunning Phase = "running"
	PhaseExited  Phase = "exited"
)

// State is the observed runtime state.
type State struct {
	Phase      Phase
	Generation int64
	Pid        int
	ExitCode   int
	StartedAt  time.Time
	ExitedAt   time.Time
}

// ExecRequest runs a process inside a pod.
type ExecRequest struct {
	Cmd     []string
	Env     []string
	WorkDir string
	User    string
	TTY     bool
	Cols    uint16
	Rows    uint16
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer // ignored when TTY
}

// Process is a running exec.
type Process interface {
	Resize(ctx context.Context, cols, rows uint16) error
	// Wait blocks until exit and returns the exit code.
	Wait(ctx context.Context) (int, error)
	Kill(ctx context.Context) error
}

// Stats is a point-in-time resource sample.
type Stats struct {
	CPUSeconds  float64   `json:"cpuSeconds"`  // cumulative
	MemoryBytes uint64    `json:"memoryBytes"` // current
	MemoryLimit uint64    `json:"memoryLimit,omitempty"`
	Pids        uint64    `json:"pids,omitempty"`
	Time        time.Time `json:"time"`
}

// Runtime materialises pods.
type Runtime interface {
	// Name is the isolation level handled.
	Name() string
	// Available reports whether this host can run this isolation level.
	Available(ctx context.Context) error
	// Ensure creates (if needed) and starts the instance. Idempotent.
	Ensure(ctx context.Context, in *Instance) error
	// Stop stops the workload, keeping its filesystem.
	Stop(ctx context.Context, name string, timeout time.Duration) error
	// Remove deletes the instance (not the pod dir / volumes).
	Remove(ctx context.Context, name string) error
	// State returns the observed state.
	State(ctx context.Context, name string) (State, error)
	// Exec starts a process inside a running instance.
	Exec(ctx context.Context, name string, req ExecRequest) (Process, error)
	// Stats samples resource usage.
	Stats(ctx context.Context, name string) (Stats, error)
	// RootFS returns a host path to the running instance's root filesystem,
	// or ErrNoRootFS when files must be accessed another way.
	RootFS(ctx context.Context, name string) (string, error)
	// LogPath returns the console log file.
	LogPath(name string) string
}

// Errors.
var (
	ErrNotRunning  = errors.New("pod is not running")
	ErrNoRootFS    = errors.New("root filesystem not directly accessible")
	ErrUnavailable = errors.New("runtime unavailable on this host")
)

// Images is implemented by runtimes that run OCI images (containers and
// sandboxes), for image updates.
type Images interface {
	// ImageDigest returns the digest the local copy of ref points at, or ""
	// when there is no local copy.
	ImageDigest(ctx context.Context, ref string) (string, error)
	// PullImage fetches ref from its registry even when a copy exists and
	// returns the digest it now points at.
	PullImage(ctx context.Context, ref string, auth RegistryAuth) (string, error)
	// PinImage keeps what ref points at now under key, so a pull cannot
	// remove it; RestoreImage points ref back at the pinned image.
	PinImage(ctx context.Context, ref, key string) error
	RestoreImage(ctx context.Context, ref, key string) error
	UnpinImage(ctx context.Context, key string) error
	// MovePin renames a pin, replacing the one at to.
	MovePin(ctx context.Context, from, to string) error
}

// LocalImagePrefix names images built in the cluster (never pulled from a
// registry; copied between servers by Cloudify).
const LocalImagePrefix = "cloudify.local/"

// JobMount binds a host path into a job.
type JobMount struct {
	Source, Dest string
	ReadOnly     bool
}

// Job is a one-off container run by Cloudify itself (image builds).
type Job struct {
	Name       string // unique container name
	Image      string
	Args       []string // full argv (overrides the image's entrypoint)
	Env        []string
	Mounts     []JobMount
	Privileged bool
	LogPath    string // stdout and stderr
	Registries RegistryAuth
	// NetNS runs the job in this network namespace instead of the host's;
	// ResolvConf is then its /etc/resolv.conf.
	NetNS      string
	ResolvConf string
}

// Jobs is implemented by runtimes that can run jobs and move images
// between servers (containerd).
type Jobs interface {
	// RunJob runs a job to completion and returns its exit code.
	RunJob(ctx context.Context, j Job) (int, error)
	// ImportImage loads an OCI archive and tags it as name; returns its digest.
	ImportImage(ctx context.Context, r io.Reader, name string) (string, error)
	// ExportImage writes an image as an OCI archive.
	ExportImage(ctx context.Context, ref string, w io.Writer) error
	// HasImage reports whether the image is stored on this server.
	HasImage(ctx context.Context, ref string) bool
	// RemoveImage deletes an image from this server.
	RemoveImage(ctx context.Context, ref string) error
}

// LocalImages lists the images built in the cluster that are stored here.
type LocalImageLister interface {
	ListLocalImages(ctx context.Context) ([]string, error)
}

// Pauser freezes a running workload briefly (crash-consistent snapshots).
type Pauser interface {
	Pause(ctx context.Context, name string) error
	Resume(ctx context.Context, name string) error
}

// ConsolePath is the named pipe a console pod reads its stdin from, inside
// the pod's directory.
func ConsolePath(podDir string) string { return filepath.Join(podDir, ".console", "stdin") }
