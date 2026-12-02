// Package pods is the pod orchestrator: spec storage, scheduling, per-node
// reconciliation onto runtimes, and the pod API (lifecycle, exec, terminal,
// files, logs, stats).
package pods

import (
	"path"
	"strings"
	"time"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// Desired states.
const (
	DesiredRunning = "running"
	DesiredStopped = "stopped"
)

// Restart policies.
const (
	RestartAlways    = "always"
	RestartOnFailure = "on-failure"
	RestartNever     = "never"
)

// Status phases.
const (
	PhasePending  = "pending"  // not yet picked up by its node
	PhaseStarting = "starting" // pulling image / creating
	PhaseRunning  = "running"
	PhaseStopped  = "stopped"
	PhaseExited   = "exited"
	PhaseFailed   = "failed"
	PhaseUnknown  = "unknown" // node offline
)

// SecretRef injects a secret into the pod as env var and/or file.
type SecretRef struct {
	Name string `json:"name"`
	Env  string `json:"env,omitempty"`
	File string `json:"file,omitempty"`
}

// Status is written only by the owning node.
type Status struct {
	Phase              string     `json:"phase"`
	Message            string     `json:"message,omitempty"`
	IP                 string     `json:"ip,omitempty"`
	StartedAt          *time.Time `json:"startedAt,omitempty"`
	ExitCode           int        `json:"exitCode,omitempty"`
	Restarts           int        `json:"restarts,omitempty"`
	ObservedGeneration int64      `json:"observedGeneration,omitempty"`
	UpdatedAt          time.Time  `json:"updatedAt"`
}

// Pod is the replicated pod document. ID == Name.
type Pod struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Description    string            `json:"description,omitempty"`
	Node           string            `json:"node"`
	Isolation      string            `json:"isolation"`
	Image          string            `json:"image"`
	Command        []string          `json:"command,omitempty"`
	WorkingDir     string            `json:"workingDir,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	CPU            float64           `json:"cpu,omitempty"`
	MemoryMB       int               `json:"memoryMB,omitempty"`
	DiskGB         int               `json:"diskGB,omitempty"`
	Volumes        []rt.Volume       `json:"volumes,omitempty"`
	Ports          []rt.Port         `json:"ports,omitempty"`
	Secrets        []SecretRef       `json:"secrets,omitempty"`
	Restart        string            `json:"restart"`
	Template       string            `json:"template,omitempty"`
	TemplateParams map[string]any    `json:"templateParams,omitempty"`
	Labels         map[string]string `json:"labels,omitempty"`
	Snapshots      *SnapshotPolicy   `json:"snapshots,omitempty"`
	Desired        string            `json:"desired"`
	Generation     int64             `json:"generation"`
	Status         Status            `json:"status"`
	CreatedAt      time.Time         `json:"createdAt"`
	CreatedBy      string            `json:"createdBy,omitempty"`
	UpdatedAt      time.Time         `json:"updatedAt"`
}

// Resource is the authz resource string.
func (p *Pod) Resource() string { return "pod:" + p.Name }

// RuntimeSpec projects the runtime-facing spec.
func (p *Pod) RuntimeSpec() rt.Spec {
	return rt.Spec{Name: p.Name, Isolation: p.Isolation, Image: p.Image, Command: p.Command, WorkingDir: p.WorkingDir,
		Env: p.Env, CPU: p.CPU, MemoryMB: p.MemoryMB, DiskGB: p.DiskGB, Volumes: p.Volumes, Ports: p.Ports}
}

// Spec is the user-editable input for create/update.
type Spec struct {
	Name           string            `json:"name"`
	Description    string            `json:"description,omitempty"`
	Node           string            `json:"node,omitempty"`
	Isolation      string            `json:"isolation,omitempty"`
	Image          string            `json:"image"`
	Command        []string          `json:"command,omitempty"`
	WorkingDir     string            `json:"workingDir,omitempty"`
	Env            map[string]string `json:"env,omitempty"`
	CPU            float64           `json:"cpu,omitempty"`
	MemoryMB       int               `json:"memoryMB,omitempty"`
	DiskGB         int               `json:"diskGB,omitempty"`
	Volumes        []rt.Volume       `json:"volumes,omitempty"`
	Ports          []rt.Port         `json:"ports,omitempty"`
	Secrets        []SecretRef       `json:"secrets,omitempty"`
	Restart        string            `json:"restart,omitempty"`
	Labels         map[string]string `json:"labels,omitempty"`
	Snapshots      *SnapshotPolicy   `json:"snapshots,omitempty"`
	Template       string            `json:"template,omitempty"`
	TemplateParams map[string]any    `json:"templateParams,omitempty"`
	// Start defaults to true.
	Start *bool `json:"start,omitempty"`
}

// Normalize fills defaults and validates. VM images are OS image names.
func (s *Spec) Normalize() error {
	s.Name = strings.ToLower(strings.TrimSpace(s.Name))
	if !api.ValidName(s.Name) {
		return api.BadRequest("name must be a DNS label: lowercase letters, digits and '-', max 63 chars")
	}
	if s.Isolation == "" {
		s.Isolation = rt.IsolationContainer
	}
	switch s.Isolation {
	case rt.IsolationContainer, rt.IsolationSandbox, rt.IsolationVM:
	default:
		return api.BadRequest("isolation must be container, sandbox or vm")
	}
	s.Image = strings.TrimSpace(s.Image)
	if s.Image == "" {
		if s.Isolation == rt.IsolationVM {
			s.Image = "ubuntu-24.04"
		} else {
			return api.BadRequest("image is required")
		}
	}
	if s.Restart == "" {
		s.Restart = RestartAlways
	}
	switch s.Restart {
	case RestartAlways, RestartOnFailure, RestartNever:
	default:
		return api.BadRequest("restart must be always, on-failure or never")
	}
	if s.CPU < 0 || s.CPU > 512 {
		return api.BadRequest("cpu out of range")
	}
	if s.MemoryMB < 0 {
		return api.BadRequest("memoryMB out of range")
	}
	if s.Isolation == rt.IsolationVM {
		if s.MemoryMB == 0 {
			s.MemoryMB = 2048
		}
		if s.CPU == 0 {
			s.CPU = 2
		}
		if s.DiskGB == 0 {
			s.DiskGB = 20
		}
		if s.DiskGB < 4 || s.DiskGB > 4096 {
			return api.BadRequest("diskGB must be 4..4096")
		}
	}
	seenVol := map[string]bool{}
	for i, v := range s.Volumes {
		if v.Name == "" {
			v.Name = strings.Trim(strings.ReplaceAll(path.Clean(v.Path), "/", "-"), "-")
		}
		if !api.ValidName(v.Name) {
			return api.BadRequest("volume name %q invalid", v.Name)
		}
		if !path.IsAbs(v.Path) || path.Clean(v.Path) == "/" {
			return api.BadRequest("volume path %q must be an absolute path other than /", v.Path)
		}
		v.Path = path.Clean(v.Path)
		if seenVol[v.Name] {
			return api.BadRequest("duplicate volume %q", v.Name)
		}
		seenVol[v.Name] = true
		s.Volumes[i] = v
	}
	for i, p := range s.Ports {
		if p.Port < 1 || p.Port > 65535 {
			return api.BadRequest("port %d out of range", p.Port)
		}
		if p.Protocol == "" {
			p.Protocol = "tcp"
		}
		if p.Protocol != "tcp" && p.Protocol != "udp" {
			return api.BadRequest("port protocol must be tcp or udp")
		}
		s.Ports[i] = p
	}
	for k := range s.Env {
		if k == "" || strings.ContainsAny(k, "= \t\n") {
			return api.BadRequest("invalid env var name %q", k)
		}
	}
	for _, sr := range s.Secrets {
		if sr.Name == "" || (sr.Env == "" && sr.File == "") {
			return api.BadRequest("secret refs need a name and env and/or file")
		}
	}
	return nil
}

// apply copies spec fields onto a pod.
func (s *Spec) apply(p *Pod) {
	p.ID, p.Name = s.Name, s.Name
	p.Description, p.Isolation, p.Image = s.Description, s.Isolation, s.Image
	p.Command, p.WorkingDir, p.Env = s.Command, s.WorkingDir, s.Env
	p.CPU, p.MemoryMB, p.DiskGB = s.CPU, s.MemoryMB, s.DiskGB
	p.Volumes, p.Ports, p.Secrets = s.Volumes, s.Ports, s.Secrets
	p.Restart, p.Labels, p.Snapshots = s.Restart, s.Labels, s.Snapshots
	p.Template, p.TemplateParams = s.Template, s.TemplateParams
}

// SnapshotPolicy configures automatic volume snapshots copied to peers.
type SnapshotPolicy struct {
	Enabled       bool `json:"enabled"`
	IntervalHours int  `json:"intervalHours,omitempty"` // default 24
	Keep          int  `json:"keep,omitempty"`          // default 7
	Copies        int  `json:"copies,omitempty"`        // peer copies, default 1
}
