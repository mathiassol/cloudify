// Package pods is the pod orchestrator: spec storage, scheduling, per-node
// reconciliation onto runtimes, and the pod API (lifecycle, exec, terminal,
// files, logs, stats).
package pods

import (
	"errors"
	"fmt"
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
	// Scope "" finds Name among the pod's, its project's, the server's and
	// the cluster's secrets; SecretScopeProject only among the pod's and its
	// project's. References added by someone who may not reveal server-wide
	// secrets get SecretScopeProject (see checkSpec).
	Scope string `json:"scope,omitempty"`
}

// SecretScopeProject limits a secret reference to the pod's own and its
// project's secrets.
const SecretScopeProject = "project"

// inheritSecretScopes keeps the scope of references that stay (same name)
// when an edit leaves the scope out, so editing a pod does not widen them.
func inheritSecretScopes(old *Pod, spec *Spec) {
	if old == nil {
		return
	}
	for i, r := range spec.Secrets {
		if r.Scope != "" {
			continue
		}
		for _, o := range old.Secrets {
			if o.Name == r.Name {
				spec.Secrets[i].Scope = o.Scope
				break
			}
		}
	}
}

// hasVolume reports whether vols has a volume named name.
func hasVolume(vols []rt.Volume, name string) bool {
	for _, v := range vols {
		if v.Name == name {
			return true
		}
	}
	return false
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
	Entrypoint     []string          `json:"entrypoint,omitempty"`
	Args           []string          `json:"args,omitempty"`
	User           string            `json:"user,omitempty"`
	ShmMB          int               `json:"shmMB,omitempty"`
	Files          []rt.File         `json:"files,omitempty"`
	Advanced       *rt.Advanced      `json:"advanced,omitempty"`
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
	Project        string            `json:"project,omitempty"`
	Environment    string            `json:"environment,omitempty"`
	Aliases        []string          `json:"aliases,omitempty"`
	Snapshots      *SnapshotPolicy   `json:"snapshots,omitempty"`
	HealthCheck    *HealthCheck      `json:"healthCheck,omitempty"`
	Health         *HealthState      `json:"health,omitempty"` // written by the pod's server
	// Replicas is how many copies of the pod run (0 and 1 mean one). The
	// extra copies are pods of their own named <name>-r2, <name>-r3, ...
	// with ReplicaOf set; Cloudify creates, updates and removes them.
	Replicas  int        `json:"replicas,omitempty"`
	ReplicaOf string     `json:"replicaOf,omitempty"`
	Placement *Placement `json:"placement,omitempty"`
	// ClusterService makes the pod reachable from every pod and server as
	// <name>.cluster.internal (a registry or cache for the whole cluster).
	ClusterService bool `json:"clusterService,omitempty"`
	// Console lets people type commands into the program (its stdin), as
	// in a game server console.
	Console bool `json:"console,omitempty"`
	// Query asks a game server how many players are on.
	Query *GameQuery `json:"query,omitempty"`
	// Install runs once before the first start (game server eggs).
	Install *rt.Install `json:"install,omitempty"`
	// ConfigFiles are edited before every start (egg config.files).
	ConfigFiles []ConfigFile `json:"configFiles,omitempty"`
	// StopCommand is typed into the console to stop the server gracefully
	// (e.g. "stop"), before the usual stop signal.
	StopCommand string `json:"stopCommand,omitempty"`
	// Players is what the game server said last (written by its server).
	Players *Players `json:"players,omitempty"`
	// Surge marks a zero-downtime update of a single-copy pod in progress:
	// a temporary second copy serves while the pod restarts with Pending.
	Surge      bool      `json:"surge,omitempty"`
	Pending    *Spec     `json:"pending,omitempty"`
	SurgeAt    int64     `json:"surgeAt,omitempty"` // unix seconds the surge began
	Desired    string    `json:"desired"`
	Generation int64     `json:"generation"`
	Status     Status    `json:"status"`
	CreatedAt  time.Time `json:"createdAt"`
	CreatedBy  string    `json:"createdBy,omitempty"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// Resource is the authz resource string.
func (p *Pod) Resource() string { return "pod:" + p.Name }

// RuntimeSpec projects the runtime-facing spec.
func (p *Pod) RuntimeSpec() rt.Spec {
	return rt.Spec{Name: p.Name, Isolation: p.Isolation, Image: p.Image, Command: p.Command, WorkingDir: p.WorkingDir,
		Entrypoint: p.Entrypoint, Args: p.Args, User: p.User, Files: p.Files, ShmMB: p.ShmMB, Advanced: p.Advanced,
		Env: p.Env, CPU: p.CPU, MemoryMB: p.MemoryMB, DiskGB: p.DiskGB, Volumes: p.Volumes, Ports: p.Ports, Network: p.NetworkKey(), Console: p.Console}
}

// Spec is the user-editable input for create/update.
type Spec struct {
	Name           string            `json:"name"`
	Description    string            `json:"description,omitempty"`
	Node           string            `json:"node,omitempty"`
	Isolation      string            `json:"isolation,omitempty"`
	Image          string            `json:"image"`
	Command        []string          `json:"command,omitempty"`
	Entrypoint     []string          `json:"entrypoint,omitempty"`
	Args           []string          `json:"args,omitempty"`
	User           string            `json:"user,omitempty"`
	ShmMB          int               `json:"shmMB,omitempty"`
	Files          []rt.File         `json:"files,omitempty"`
	Advanced       *rt.Advanced      `json:"advanced,omitempty"`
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
	Project        string            `json:"project,omitempty"`
	Environment    string            `json:"environment,omitempty"`
	Aliases        []string          `json:"aliases,omitempty"`
	Snapshots      *SnapshotPolicy   `json:"snapshots,omitempty"`
	HealthCheck    *HealthCheck      `json:"healthCheck,omitempty"`
	Template       string            `json:"template,omitempty"`
	TemplateParams map[string]any    `json:"templateParams,omitempty"`
	// Replicas runs this many copies spread over the servers (default one).
	Replicas int `json:"replicas,omitempty"`
	// Placement says which servers the pod may run on.
	Placement *Placement `json:"placement,omitempty"`
	// ClusterService: reachable from every pod and server as
	// <name>.cluster.internal.
	ClusterService bool `json:"clusterService,omitempty"`
	// Console: commands can be typed into the program (game servers).
	Console bool `json:"console,omitempty"`
	// Query: ask the game server for its players.
	Query *GameQuery `json:"query,omitempty"`
	// Install runs once before the first start (game server eggs).
	Install *rt.Install `json:"install,omitempty"`
	// ConfigFiles are edited before every start (egg config.files).
	ConfigFiles []ConfigFile `json:"configFiles,omitempty"`
	// StopCommand is typed into the console to stop the server gracefully
	// (e.g. "stop"), before the usual stop signal.
	StopCommand string `json:"stopCommand,omitempty"`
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
	if s.Console && s.Isolation != rt.IsolationContainer {
		return api.BadRequest("a console needs a container pod (isolation container)")
	}
	if err := s.Query.validate(); err != nil {
		return api.BadRequest("%s", err.Error())
	}
	if len(s.StopCommand) > 200 || strings.ContainsAny(s.StopCommand, "\r\n") {
		return api.BadRequest("the stop command is one short line")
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
	// The install step and config files name volumes after these got their
	// names: the server writes there as root, so only the pod's own
	// volumes will do (never a path).
	if s.Install != nil {
		if s.Isolation == rt.IsolationVM {
			return api.BadRequest("an install step needs a container pod")
		}
		if s.Install.Image == "" || strings.TrimSpace(s.Install.Script) == "" {
			return api.BadRequest("an install step needs an image and a script")
		}
		if s.Install.Volume == "" && len(s.Volumes) > 0 {
			s.Install.Volume = s.Volumes[0].Name
		}
		if !hasVolume(s.Volumes, s.Install.Volume) {
			return api.BadRequest("the install step needs a volume (%q is not one of the pod's volumes)", s.Install.Volume)
		}
	}
	for _, cf := range s.ConfigFiles {
		switch cf.Parser {
		case "properties", "ini", "file", "json", "yaml", "yml", "xml":
		default:
			return api.BadRequest("config file %s: parser must be properties, ini, file, json or yaml", cf.File)
		}
		if cf.Volume != "" && !hasVolume(s.Volumes, cf.Volume) {
			return api.BadRequest("config file %s: %q is not one of the pod's volumes", cf.File, cf.Volume)
		}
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
		if sr.Scope != "" && sr.Scope != SecretScopeProject {
			return api.BadRequest("secret %s: scope must be empty or %q", sr.Name, SecretScopeProject)
		}
	}
	total := 0
	for i, f := range s.Files {
		if !path.IsAbs(f.Path) || path.Clean(f.Path) == "/" {
			return api.BadRequest("file path %q must be absolute", f.Path)
		}
		s.Files[i].Path = path.Clean(f.Path)
		if f.Mode < 0 || f.Mode > 0o777 {
			return api.BadRequest("file %s: mode must be 0 to 0777", f.Path)
		}
		total += len(f.Content)
	}
	if s.ShmMB < 0 || s.ShmMB > 65536 {
		return api.BadRequest("shmMB must be 0 to 65536")
	}
	adv, err := s.Advanced.Normalize()
	if err != nil {
		return api.BadRequest("%v", err)
	}
	s.Advanced = adv
	if adv != nil {
		if s.Isolation != rt.IsolationContainer {
			return api.BadRequest("advanced options (%s) are for containers only", strings.Join(adv.Summary(), ", "))
		}
		if adv.HostNetwork && s.Project != "" {
			return api.BadRequest("a pod on the host network cannot join a project's private network")
		}
		if adv.HostNetwork && len(s.Aliases) > 0 {
			return api.BadRequest("aliases need a project network; a host-network pod has none")
		}
	}
	if total > 1<<20 {
		return api.BadRequest("files are limited to 1 MB per pod; use a volume for larger content")
	}
	if len(s.User) > 64 || strings.ContainsAny(s.User, " \t\n") {
		return api.BadRequest("invalid user")
	}
	for _, v := range s.Volumes {
		if v.From != "" && !api.ValidName(v.From) {
			return api.BadRequest("volume %s: from must be a pod name", v.Name)
		}
	}
	s.Project = strings.ToLower(strings.TrimSpace(s.Project))
	s.Environment = strings.ToLower(strings.TrimSpace(s.Environment))
	if s.Project == "" {
		if s.Environment != "" || len(s.Aliases) > 0 {
			return api.BadRequest("environment and aliases need a project")
		}
	} else {
		if !api.ValidName(s.Project) {
			return api.BadRequest("project must be a DNS label")
		}
		if s.Environment == "" {
			s.Environment = DefaultEnvironment
		}
		if !api.ValidName(s.Environment) {
			return api.BadRequest("environment must be a DNS label")
		}
		seen := map[string]bool{}
		for i, a := range s.Aliases {
			a = strings.ToLower(strings.TrimSpace(a))
			if !api.ValidName(a) {
				return api.BadRequest("alias %q must be a DNS label", a)
			}
			if seen[a] {
				return api.BadRequest("duplicate alias %q", a)
			}
			seen[a] = true
			s.Aliases[i] = a
		}
	}
	if s.Replicas < 0 || s.Replicas > MaxReplicas {
		return api.BadRequest("replicas must be 1 to %d", MaxReplicas)
	}
	if s.Placement != nil {
		for k := range s.Placement.Labels {
			if k == "" || strings.ContainsAny(k, " =") {
				return api.BadRequest("placement label %q is not a valid name", k)
			}
		}
		if s.Placement.Spread != "" && !api.ValidName(s.Placement.Spread) {
			return api.BadRequest("spread group must be a DNS label")
		}
		if len(s.Placement.Labels) == 0 && !s.Placement.Pin && s.Placement.Spread == "" {
			s.Placement = nil
		}
	}
	if s.Replicas > 1 && s.Isolation == rt.IsolationVM {
		return api.BadRequest("VM pods run as a single copy")
	}
	if s.Replicas > 1 {
		for _, v := range s.Volumes {
			if v.From != "" {
				return api.BadRequest("a pod with copies cannot use another pod's volume (%s from %s): copies run on other servers", v.Name, v.From)
			}
		}
	}
	if s.HealthCheck != nil {
		if err := s.HealthCheck.Normalize(); err != nil {
			return api.BadRequest("health check: %s", err.Error())
		}
		if s.HealthCheck.Type == "" {
			s.HealthCheck = nil // "off"
		}
	}
	return nil
}

// apply copies spec fields onto a pod.
func (s *Spec) apply(p *Pod) {
	p.ID, p.Name = s.Name, s.Name
	p.Description, p.Isolation, p.Image = s.Description, s.Isolation, s.Image
	p.Command, p.WorkingDir, p.Env = s.Command, s.WorkingDir, s.Env
	p.Entrypoint, p.Args, p.User, p.Files, p.ShmMB, p.Advanced = s.Entrypoint, s.Args, s.User, s.Files, s.ShmMB, s.Advanced
	p.CPU, p.MemoryMB, p.DiskGB = s.CPU, s.MemoryMB, s.DiskGB
	p.Volumes, p.Ports, p.Secrets = s.Volumes, s.Ports, s.Secrets
	p.Restart, p.Labels, p.Snapshots = s.Restart, s.Labels, s.Snapshots
	p.HealthCheck, p.Replicas, p.Placement = s.HealthCheck, s.Replicas, s.Placement
	p.ClusterService, p.Console, p.Query = s.ClusterService, s.Console, s.Query
	p.Install, p.ConfigFiles, p.StopCommand = s.Install, s.ConfigFiles, s.StopCommand
	p.Project, p.Environment, p.Aliases = s.Project, s.Environment, s.Aliases
	p.Template, p.TemplateParams = s.Template, s.TemplateParams
}

// Placement says which servers a pod may run on.
type Placement struct {
	// Labels are server labels its server must have (e.g. disk=ssd).
	Labels map[string]string `json:"labels,omitempty"`
	// Pin keeps the pod on its server: draining a server and automatic
	// failover leave it there (moving it by hand still works).
	Pin bool `json:"pin,omitempty"`
	// Spread names a group: pods of the same group prefer different servers.
	Spread string `json:"spread,omitempty"`
}

// Allows reports whether a server's labels satisfy the placement.
func (pl *Placement) Allows(labels map[string]string) bool {
	if pl == nil {
		return true
	}
	for k, v := range pl.Labels {
		if labels[k] != v {
			return false
		}
	}
	return true
}

// Pinned reports whether a pod stays on its server.
func (p *Pod) Pinned() bool { return p.Placement != nil && p.Placement.Pin }

// MaxReplicas caps the copies of one pod.
const MaxReplicas = 20

// DefaultEnvironment is a project's first environment.
const DefaultEnvironment = "production"

// NetworkKey identifies the private network of a pod: pods with the same key
// reach each other (and resolve each other's names); "" means isolated.
func (p *Pod) NetworkKey() string {
	if p.Project == "" {
		return ""
	}
	env := p.Environment
	if env == "" {
		env = DefaultEnvironment
	}
	return p.Project + "/" + env
}

// Health check types.
const (
	CheckHTTP    = "http"
	CheckTCP     = "tcp"
	CheckCommand = "command"
)

// HealthCheck tells the pod's server how to tell whether the app works.
type HealthCheck struct {
	Type     string `json:"type"`              // http | tcp | command ("" = off)
	Port     int    `json:"port,omitempty"`    // http, tcp
	Path     string `json:"path,omitempty"`    // http, default /
	Command  string `json:"command,omitempty"` // command: runs in the pod with /bin/sh -c; exit 0 = healthy
	Interval int    `json:"intervalSeconds,omitempty"`
	Timeout  int    `json:"timeoutSeconds,omitempty"`
	// Failures is how many checks in a row must fail before the pod counts
	// as unhealthy.
	Failures int `json:"failures,omitempty"`
	// Grace is how long after a start failures are not counted (slow apps);
	// unset means 60 seconds, 0 means none.
	Grace *int `json:"graceSeconds,omitempty"`
	// Restart restarts the pod when it becomes unhealthy (default on).
	Restart *bool `json:"restart,omitempty"`
}

// Normalize fills defaults and validates.
func (h *HealthCheck) Normalize() error {
	h.Type = strings.ToLower(strings.TrimSpace(h.Type))
	switch h.Type {
	case "", "off", "none":
		*h = HealthCheck{}
		return nil
	case CheckHTTP:
		if h.Path == "" {
			h.Path = "/"
		}
		if !strings.HasPrefix(h.Path, "/") || strings.ContainsAny(h.Path, " \r\n") {
			return errors.New("path must start with / and contain no spaces")
		}
		fallthrough
	case CheckTCP:
		if h.Port < 1 || h.Port > 65535 {
			return errors.New("a port (1-65535) is required")
		}
	case CheckCommand:
		h.Command = strings.TrimSpace(h.Command)
		if h.Command == "" || len(h.Command) > 2000 {
			return errors.New("a command (at most 2000 characters) is required")
		}
	default:
		return errors.New("type must be http, tcp or command")
	}
	def := func(v *int, d, lo, hi int, name string) error {
		if *v == 0 {
			*v = d
		}
		if *v < lo || *v > hi {
			return fmt.Errorf("%s must be %d to %d", name, lo, hi)
		}
		return nil
	}
	for _, e := range []error{
		def(&h.Interval, 15, 2, 3600, "interval"),
		def(&h.Timeout, 5, 1, 120, "timeout"),
		def(&h.Failures, 3, 1, 100, "failures"),
	} {
		if e != nil {
			return e
		}
	}
	if h.Grace == nil {
		g := 60
		h.Grace = &g
	}
	if *h.Grace < 0 || *h.Grace > 3600 {
		return errors.New("grace period must be 0 to 3600")
	}
	if h.Timeout >= h.Interval {
		h.Timeout = max(1, h.Interval-1)
	}
	return nil
}

// GraceSeconds is the grace period after a start.
func (h *HealthCheck) GraceSeconds() int {
	if h.Grace == nil {
		return 60
	}
	return *h.Grace
}

// RestartOnFailure reports whether failing checks restart the pod.
func (h *HealthCheck) RestartOnFailure() bool { return h.Restart == nil || *h.Restart }

// Describe is a short human form, e.g. "HTTP :8080/healthz".
func (h *HealthCheck) Describe() string {
	switch h.Type {
	case CheckHTTP:
		return fmt.Sprintf("HTTP :%d%s", h.Port, h.Path)
	case CheckTCP:
		return fmt.Sprintf("TCP :%d", h.Port)
	case CheckCommand:
		return "command"
	}
	return "off"
}

// Health states.
const (
	HealthStarting  = "starting"
	HealthHealthy   = "healthy"
	HealthUnhealthy = "unhealthy"
)

// HealthState is the outcome of the checks, written by the pod's server only
// when it changes.
type HealthState struct {
	Status  string    `json:"status"`
	Message string    `json:"message,omitempty"`
	Since   time.Time `json:"since"`
	// Restarts counts restarts caused by failed checks (reset once healthy).
	Restarts int `json:"restarts,omitempty"`
}

// SnapshotPolicy configures automatic volume snapshots copied to peers.
type SnapshotPolicy struct {
	Enabled       bool `json:"enabled"`
	IntervalHours int  `json:"intervalHours,omitempty"` // default 24
	Keep          int  `json:"keep,omitempty"`          // default 7
	Copies        int  `json:"copies,omitempty"`        // peer copies, default 1
}
