// Package compose turns a Docker Compose file into Cloudify pods: each
// service becomes a pod in a project environment, so services reach each
// other by name; named volumes, environment, health checks, start order,
// secrets and config files carry over, and published ports become suggested
// endpoints. Anything Cloudify cannot do is reported, never silently dropped.
package compose

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/cli"
	"github.com/compose-spec/compose-go/v2/types"
	"github.com/sirupsen/logrus"
	"gopkg.in/yaml.v3"

	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// Source is what the user gives: the compose file, an optional .env, and
// any files it refers to (bind-mounted config files, env_file, secrets).
type Source struct {
	Compose string            `json:"compose"`
	DotEnv  string            `json:"dotenv,omitempty"`
	Files   map[string]string `json:"files,omitempty"` // relative path -> content
	// Variables fill ${VARS} the file needs (they win over .env).
	Variables map[string]string `json:"variables,omitempty"`
	Profiles  []string          `json:"profiles,omitempty"`
	// Images are images Cloudify built for services with build: (Git
	// deploys), by service name.
	Images map[string]string `json:"images,omitempty"`
}

// Planned is one service as a pod.
type Planned struct {
	Service   string    `json:"service"`
	Spec      pods.Spec `json:"spec"`
	DependsOn []Depend  `json:"dependsOn,omitempty"`
	Notes     []string  `json:"notes,omitempty"`
}

// Depend is a start-order dependency.
type Depend struct {
	Pod       string `json:"pod"`
	Condition string `json:"condition"` // started | healthy | completed
}

// Endpoint is a published port Cloudify suggests exposing.
type Endpoint struct {
	Pod       string `json:"pod"`
	Service   string `json:"service"`
	Port      int    `json:"port"`
	Published int    `json:"published,omitempty"`
	Protocol  string `json:"protocol"`
	Kind      string `json:"kind"` // http | tcp | udp
}

// Variable is a ${VAR} the file uses.
type Variable struct {
	Name     string `json:"name"`
	Required bool   `json:"required"` // no default in the file
	Set      bool   `json:"set"`
	Secret   bool   `json:"secret"` // looks like a password or key
	// Empty: the file sets it to "" (to be filled in), not ${...}.
	Empty bool `json:"empty,omitempty"`
}

// Plan is the result of reading a compose file.
type Plan struct {
	Project     string     `json:"project"`
	Environment string     `json:"environment"`
	Pods        []Planned  `json:"pods"`
	Endpoints   []Endpoint `json:"endpoints"`
	Variables   []Variable `json:"variables"`
	Warnings    []string   `json:"warnings"`
}

var labelRe = regexp.MustCompile(`[^a-z0-9-]+`)

// dnsLabel turns a compose name into a DNS label.
func dnsLabel(s string) string {
	s = labelRe.ReplaceAllString(strings.ToLower(s), "-")
	s = strings.Trim(s, "-")
	if len(s) > 63 {
		s = strings.TrimRight(s[:63], "-")
	}
	return s
}

// PodName is the pod for a service: <project>-<service>, plus the
// environment for environments other than production.
func PodName(project, env, service string) string {
	name := project + "-" + dnsLabel(service)
	if env != "" && env != pods.DefaultEnvironment {
		name += "-" + env
	}
	return dnsLabel(name)
}

var varRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(:?[-?+=]?)[^}]*\}|\$([A-Za-z_][A-Za-z0-9_]*)`)

// variables lists the ${VARS} a compose file uses.
func variables(compose string, have map[string]string) []Variable {
	seen := map[string]*Variable{}
	var order []string
	for _, m := range varRe.FindAllStringSubmatchIndex(compose, -1) {
		if m[0] > 0 && compose[m[0]-1] == '$' {
			continue // $$ escapes a dollar
		}
		var name, op string
		if m[2] >= 0 {
			name, op = compose[m[2]:m[3]], compose[m[4]:m[5]]
		} else {
			name = compose[m[6]:m[7]]
		}
		v := seen[name]
		if v == nil {
			v = &Variable{Name: name}
			seen[name] = v
			order = append(order, name)
		}
		// ${X:-default} and ${X-default} have defaults; ${X:?err}, ${X} do not.
		if !strings.Contains(op, "-") && !strings.Contains(op, "+") {
			v.Required = true
		}
	}
	out := make([]Variable, 0, len(order))
	for _, n := range order {
		v := *seen[n]
		_, v.Set = have[n]
		v.Secret = secretName(n)
		out = append(out, v)
	}
	return out
}

func parseDotEnv(s string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
			v = v[1 : len(v)-1]
		} else if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		out[k] = v
	}
	return out
}

// Load reads a compose file (with its .env and files) in a scratch folder.
func Load(ctx context.Context, name string, src Source) (*types.Project, string, func(), error) {
	if err := checkSources(src); err != nil {
		return nil, "", func() {}, err
	}
	dir, err := os.MkdirTemp("", "cloudify-compose-")
	if err != nil {
		return nil, "", func() {}, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	write := func(rel, content string) error {
		clean := path.Clean("/" + filepath.ToSlash(rel))
		if strings.Contains(clean, "..") {
			return fmt.Errorf("file %q is outside the project", rel)
		}
		p := filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(clean, "/")))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		return os.WriteFile(p, []byte(content), 0o600)
	}
	if err := write("compose.yaml", src.Compose); err != nil {
		cleanup()
		return nil, "", func() {}, err
	}
	if src.DotEnv != "" {
		if err := write(".env", src.DotEnv); err != nil {
			cleanup()
			return nil, "", func() {}, err
		}
	}
	// env_file entries that were not uploaded: create them empty (the plan
	// warns), instead of failing the whole import.
	for _, ref := range envFileRefs(src.Compose) {
		if _, ok := src.Files[ref]; ok || (ref == ".env" && src.DotEnv != "") {
			continue
		}
		_ = write(ref, "")
	}
	for rel, content := range src.Files {
		if err := write(rel, content); err != nil {
			cleanup()
			return nil, "", func() {}, err
		}
	}
	env := parseDotEnv(src.DotEnv)
	for k, v := range src.Variables {
		env[k] = v
	}
	envList := make([]string, 0, len(env))
	for k, v := range env {
		envList = append(envList, k+"="+v)
	}
	opts, err := cli.NewProjectOptions([]string{filepath.Join(dir, "compose.yaml")},
		cli.WithWorkingDirectory(dir), cli.WithName(name), cli.WithEnv(envList), cli.WithProfiles(src.Profiles), cli.WithResolvedPaths(true),
		// env_file and label_file are read below, once their paths are checked.
		cli.WithoutEnvironmentResolution, cli.WithoutLabelsResolution)
	if err != nil {
		cleanup()
		return nil, "", func() {}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	proj, err := opts.LoadProject(ctx)
	if err != nil {
		cleanup()
		return nil, "", func() {}, fmt.Errorf("the compose file: %w", err)
	}
	if proj, err = resolveFiles(proj, dir); err != nil {
		cleanup()
		return nil, "", func() {}, err
	}
	return proj, dir, cleanup, nil
}

// webPorts are container ports that usually speak HTTP.
var webPorts = map[uint32]bool{80: true, 8080: true, 3000: true, 8000: true, 5000: true, 2368: true, 8081: true, 8090: true, 9000: true, 4000: true, 2283: true, 8888: true, 5678: true}

// Convert maps a loaded compose project to pods.
func Convert(proj *types.Project, dir, project, env string, src Source) (*Plan, error) {
	if env == "" {
		env = pods.DefaultEnvironment
	}
	have := parseDotEnv(src.DotEnv)
	for k, v := range src.Variables {
		have[k] = v
	}
	plan := &Plan{Project: project, Environment: env, Variables: variables(src.Compose, have)}
	warn := func(f string, a ...any) { plan.Warnings = append(plan.Warnings, fmt.Sprintf(f, a...)) }
	if len(proj.Services) == 0 {
		return nil, errors.New("the compose file has no services")
	}
	names := make([]string, 0, len(proj.Services))
	for n := range proj.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	// Start order: dependencies first (this also makes volume owners the
	// services others depend on).
	order, err := topo(proj, names)
	if err != nil {
		return nil, err
	}
	completed := map[string]bool{} // services others wait to finish (one-shot jobs)
	for _, n := range names {
		for dep, d := range proj.Services[n].DependsOn {
			if d.Condition == types.ServiceConditionCompletedSuccessfully {
				completed[dep] = true
			}
		}
	}
	podOf := func(service string) string { return PodName(project, env, service) }
	emptySecrets := map[string]bool{}
	volumeOwner := map[string]string{} // named volume -> pod that holds it
	for _, n := range order {
		s := proj.Services[n]
		p := Planned{Service: n}
		spec := pods.Spec{Name: podOf(n), Project: project, Environment: env, Image: s.Image, Isolation: rt.IsolationContainer}
		note := func(f string, a ...any) { p.Notes = append(p.Notes, fmt.Sprintf(f, a...)) }
		if built := src.Images[n]; built != "" && s.Build != nil {
			spec.Image = built
			note("built from the repository")
		} else if s.Image == "" {
			if s.Build != nil {
				return nil, fmt.Errorf("service %s is built from source (build:); deploy the repository with a Git deploy (cloudify repos), or build and push the image and set image:", n)
			}
			return nil, fmt.Errorf("service %s has no image", n)
		} else if s.Build != nil {
			note("build: is ignored; the image %s is used (a Git deploy builds it)", s.Image)
		}
		// Names other services use.
		aliases := []string{dnsLabel(n)}
		for _, a := range []string{s.ContainerName, s.Hostname} {
			if a != "" {
				aliases = append(aliases, dnsLabel(a))
			}
		}
		for _, nc := range s.Networks {
			if nc != nil {
				for _, a := range nc.Aliases {
					aliases = append(aliases, dnsLabel(a))
				}
			}
		}
		spec.Aliases = uniq(aliases)
		if len(s.Entrypoint) > 0 {
			spec.Entrypoint = []string(s.Entrypoint)
		}
		if len(s.Command) > 0 {
			spec.Args = []string(s.Command)
		}
		spec.User, spec.WorkingDir = s.User, s.WorkingDir
		if len(s.Environment) > 0 {
			spec.Env = map[string]string{}
			for k, v := range s.Environment {
				if v != nil {
					spec.Env[k] = *v
				}
			}
		}
		// Example files often leave passwords empty for you to fill in.
		// Ask for them like ${VARIABLES}; the same name gets the same value
		// in every service (the app's password matches the database's).
		for k, v := range spec.Env {
			if v != "" || !secretName(k) {
				continue
			}
			if val, ok := have[k]; ok {
				spec.Env[k] = val
			} else {
				emptySecrets[k] = true
			}
		}
		// Restart policy. Compose's default is "no"; on a server platform
		// services should come back, except one-shot jobs others wait for.
		switch r := s.Restart; {
		case r == "no" || completed[n]:
			spec.Restart = pods.RestartNever
		case strings.HasPrefix(r, "on-failure"):
			spec.Restart = pods.RestartOnFailure
		default:
			spec.Restart = pods.RestartAlways
		}
		// Resources.
		if s.Deploy != nil && s.Deploy.Resources.Limits != nil {
			if c := float64(s.Deploy.Resources.Limits.NanoCPUs); c > 0 {
				spec.CPU = c
			}
			if mb := int(s.Deploy.Resources.Limits.MemoryBytes >> 20); mb > 0 {
				spec.MemoryMB = mb
			}
		}
		if s.CPUS > 0 && spec.CPU == 0 {
			spec.CPU = float64(s.CPUS)
		}
		if mb := int(s.MemLimit >> 20); mb > 0 && spec.MemoryMB == 0 {
			spec.MemoryMB = mb
		}
		// Ports.
		seenPort := map[string]bool{}
		addPort := func(port int, proto string) {
			key := fmt.Sprintf("%d/%s", port, proto)
			if port <= 0 || seenPort[key] {
				return
			}
			seenPort[key] = true
			spec.Ports = append(spec.Ports, rt.Port{Port: port, Protocol: proto})
		}
		for _, pc := range s.Ports {
			proto := pc.Protocol
			if proto == "" {
				proto = "tcp"
			}
			addPort(int(pc.Target), proto)
			if pc.Published != "" {
				pub, _ := strconv.Atoi(strings.Split(pc.Published, "-")[0])
				kind := proto
				if proto == "tcp" && (webPorts[pc.Target] || pc.AppProtocol == "http" || pc.AppProtocol == "https") {
					kind = "http"
				}
				plan.Endpoints = append(plan.Endpoints, Endpoint{Pod: spec.Name, Service: n, Port: int(pc.Target), Published: pub, Protocol: proto, Kind: kind})
			}
		}
		for _, e := range s.Expose {
			port, proto, _ := strings.Cut(e, "/")
			if proto == "" {
				proto = "tcp"
			}
			pn, _ := strconv.Atoi(strings.Split(port, "-")[0])
			addPort(pn, proto)
		}
		// Volumes.
		for _, v := range s.Volumes {
			switch v.Type {
			case types.VolumeTypeVolume:
				if v.Source == "" { // anonymous
					spec.Volumes = append(spec.Volumes, rt.Volume{Name: dnsLabel(strings.ReplaceAll(v.Target, "/", "-")), Path: v.Target, ReadOnly: v.ReadOnly})
					continue
				}
				vol := dnsLabel(v.Source)
				if owner, ok := volumeOwner[vol]; ok && owner != spec.Name {
					spec.Volumes = append(spec.Volumes, rt.Volume{Name: vol, Path: v.Target, From: owner, ReadOnly: v.ReadOnly})
					note("shares volume %s with %s, so it runs on the same server", vol, owner)
				} else {
					volumeOwner[vol] = spec.Name
					spec.Volumes = append(spec.Volumes, rt.Volume{Name: vol, Path: v.Target, ReadOnly: v.ReadOnly})
				}
			case types.VolumeTypeBind:
				if v.Source == "/etc/localtime" || v.Source == "/etc/timezone" {
					note("the server's time zone is not mounted; set the TZ variable (e.g. TZ=Europe/Oslo) if the app needs it")
					continue
				}
				rel, inside := relTo(dir, v.Source)
				if !inside {
					note("host path %s → %s is not mounted (pods cannot see the server's files); it is an empty volume instead", v.Source, v.Target)
					if v.Source == "/var/run/docker.sock" || strings.HasSuffix(v.Source, "docker.sock") {
						warn("%s: the Docker socket is not available in Cloudify; this service may not work", n)
						continue
					}
					spec.Volumes = append(spec.Volumes, rt.Volume{Name: dnsLabel(strings.ReplaceAll(v.Target, "/", "-")), Path: v.Target})
					continue
				}
				if content, ok := src.Files[rel]; ok {
					spec.Files = append(spec.Files, rt.File{Path: v.Target, Content: content})
					continue
				}
				// A folder whose files came along (a Git deploy, or uploads):
				// mount each file, read-only.
				if under := filesUnder(src.Files, rel); len(under) > 0 {
					for _, f := range under {
						spec.Files = append(spec.Files, rt.File{Path: path.Join(v.Target, strings.TrimPrefix(f, rel+"/")), Content: src.Files[f]})
					}
					note("./%s → %s: its %d files are mounted read-only", rel, v.Target, len(under))
					continue
				}
				vol := dnsLabel(strings.ReplaceAll(rel, "/", "-"))
				if vol == "" {
					vol = "data"
				}
				if owner, ok := volumeOwner["bind:"+vol]; ok && owner != spec.Name {
					spec.Volumes = append(spec.Volumes, rt.Volume{Name: vol, Path: v.Target, From: owner, ReadOnly: v.ReadOnly})
				} else {
					volumeOwner["bind:"+vol] = spec.Name
					spec.Volumes = append(spec.Volumes, rt.Volume{Name: vol, Path: v.Target, ReadOnly: v.ReadOnly})
				}
				note("./%s → %s became volume %s and starts empty; upload its contents in the Files tab", rel, v.Target, vol)
			case types.VolumeTypeTmpfs:
				note("tmpfs %s is a normal folder in the container", v.Target)
			default:
				warn("%s: volume type %s is not supported", n, v.Type)
			}
		}
		for _, from := range s.VolumesFrom {
			other := strings.TrimPrefix(strings.Split(from, ":")[0], "service:")
			if os, ok := proj.Services[other]; ok {
				for _, v := range os.Volumes {
					if v.Type == types.VolumeTypeVolume && v.Source != "" {
						spec.Volumes = append(spec.Volumes, rt.Volume{Name: dnsLabel(v.Source), Path: v.Target, From: podOf(other)})
					}
				}
			}
		}
		// Secrets and configs as files.
		for _, ref := range s.Secrets {
			target := ref.Target
			if target == "" {
				target = "/run/secrets/" + ref.Source
			} else if !strings.HasPrefix(target, "/") {
				target = "/run/secrets/" + target
			}
			content, err := fileObject(proj.Secrets[ref.Source].File, proj.Secrets[ref.Source].Environment, proj.Secrets[ref.Source].Content, dir, src, have)
			if err != nil {
				warn("%s: secret %s: %v", n, ref.Source, err)
				continue
			}
			spec.Files = append(spec.Files, rt.File{Path: target, Content: content, Mode: 0o400})
		}
		for _, ref := range s.Configs {
			target := ref.Target
			if target == "" {
				target = "/" + ref.Source
			}
			c := proj.Configs[ref.Source]
			content, err := fileObject(c.File, c.Environment, c.Content, dir, src, have)
			if err != nil {
				warn("%s: config %s: %v", n, ref.Source, err)
				continue
			}
			spec.Files = append(spec.Files, rt.File{Path: target, Content: content})
		}
		// Health check.
		if hc := s.HealthCheck; hc != nil && !hc.Disable && len(hc.Test) > 0 && hc.Test[0] != "NONE" {
			cmd := ""
			switch hc.Test[0] {
			case "CMD":
				cmd = shellJoin(hc.Test[1:])
			case "CMD-SHELL":
				cmd = strings.Join(hc.Test[1:], " ")
			default:
				cmd = strings.Join(hc.Test, " ")
			}
			check := &pods.HealthCheck{Type: pods.CheckCommand, Command: cmd}
			if hc.Interval != nil {
				check.Interval = max(2, int(time.Duration(*hc.Interval).Seconds()))
			}
			if hc.Timeout != nil {
				check.Timeout = max(1, int(time.Duration(*hc.Timeout).Seconds()))
			}
			if hc.Retries != nil {
				check.Failures = max(1, int(*hc.Retries))
			}
			if hc.StartPeriod != nil {
				g := int(time.Duration(*hc.StartPeriod).Seconds())
				check.Grace = &g
			}
			spec.HealthCheck = check
		}
		// Labels (only small ones, as pod labels; Cloudify's own may be longer).
		if len(s.Labels) > 0 {
			spec.Labels = map[string]string{}
			for k, v := range s.Labels {
				if len(k) <= 100 && (len(v) <= 200 || (strings.HasPrefix(k, "cloudify.") && len(v) <= 2000)) {
					spec.Labels[k] = v
				}
			}
		}
		// A health check the app declares for Cloudify (checked from the server,
		// so the image needs no tools): label cloudify.health.
		if v := s.Labels[LabelHealth]; v != "" {
			hc, err := ParseHealthLabel(v)
			if err != nil {
				warn("%s: %s: %v", n, LabelHealth, err)
			} else {
				spec.HealthCheck = hc
			}
		}
		// Start order.
		for dep, d := range s.DependsOn {
			cond := "started"
			switch d.Condition {
			case types.ServiceConditionHealthy:
				cond = "healthy"
			case types.ServiceConditionCompletedSuccessfully:
				cond = "completed"
			}
			if _, ok := proj.Services[dep]; ok {
				p.DependsOn = append(p.DependsOn, Depend{Pod: podOf(dep), Condition: cond})
			}
		}
		sort.Slice(p.DependsOn, func(i, j int) bool { return p.DependsOn[i].Pod < p.DependsOn[j].Pod })
		// Options that reach into the server (advanced, need their own permission).
		adv := &rt.Advanced{Privileged: s.Privileged, CapAdd: s.CapAdd, CapDrop: s.CapDrop, ReadOnlyRootFS: s.ReadOnly,
			Init: s.Init != nil && *s.Init, HostNetwork: s.NetworkMode == "host"}
		var otherSecOpts bool
		for _, o := range s.SecurityOpt {
			if o == "seccomp=unconfined" || o == "seccomp:unconfined" {
				adv.SeccompUnconfined = true
			} else {
				otherSecOpts = true
			}
		}
		for _, d := range s.Devices {
			dev, target, perms := d.Source, d.Target, d.Permissions
			if target == "" {
				target = d.Source
			}
			if perms == "rwm" {
				perms = "" // the default
			}
			if target != d.Source || perms != "" {
				dev += ":" + target
			}
			if perms != "" {
				dev += ":" + perms
			}
			adv.Devices = append(adv.Devices, dev)
		}
		gpus := append([]types.DeviceRequest(nil), s.Gpus...)
		if s.Deploy != nil && s.Deploy.Resources.Reservations != nil {
			gpus = append(gpus, s.Deploy.Resources.Reservations.Devices...)
		}
		for _, g := range gpus {
			isGPU := g.Driver == "nvidia" || g.Driver == ""
			for _, c := range g.Capabilities {
				isGPU = isGPU || c == "gpu"
			}
			if isGPU {
				adv.GPUs = "nvidia"
				if len(g.IDs) > 0 || g.Count > 0 {
					note("all NVIDIA GPUs are given to it (picking single GPUs is not supported)")
				}
			}
		}
		if len(s.Sysctls) > 0 {
			adv.Sysctls = map[string]string{}
			for k, v := range s.Sysctls {
				adv.Sysctls[k] = v
			}
		}
		if len(s.Ulimits) > 0 {
			adv.Ulimits = map[string]rt.Ulimit{}
			for k, u := range s.Ulimits {
				if u == nil {
					continue
				}
				if u.Single != 0 {
					adv.Ulimits[k] = rt.Ulimit{Soft: int64(u.Single), Hard: int64(u.Single)}
				} else {
					adv.Ulimits[k] = rt.Ulimit{Soft: int64(u.Soft), Hard: int64(u.Hard)}
				}
			}
		}
		hostNames := make([]string, 0, len(s.ExtraHosts))
		for name := range s.ExtraHosts {
			hostNames = append(hostNames, name)
		}
		sort.Strings(hostNames)
		for _, name := range hostNames {
			for _, ip := range s.ExtraHosts[name] {
				if ip == "host-gateway" {
					note("extra_hosts %s:host-gateway is left out (the server's address differs per server)", name)
					continue
				}
				adv.ExtraHosts = append(adv.ExtraHosts, name+":"+ip)
			}
		}
		if norm, err := adv.Normalize(); err != nil {
			warn("%s: %v; the option is left out", n, err)
		} else if norm != nil {
			if norm.HostNetwork {
				// A host-network pod has no project network or aliases.
				spec.Project, spec.Environment, spec.Aliases = "", "", nil
				warn("%s: uses the server's network (network_mode host); other services reach it at the server's address, not by name", n)
			}
			spec.Advanced = norm
			warn("%s: needs advanced container options (%s), which weaken isolation and need the \"Advanced container options\" permission", n, strings.Join(norm.Summary(), ", "))
		}
		// What Cloudify does not do, said plainly.
		if strings.HasPrefix(s.NetworkMode, "service:") || strings.HasPrefix(s.NetworkMode, "container:") {
			warn("%s: sharing another service's network namespace is not supported; it gets its own address", n)
		}
		copies := 0
		if s.Scale != nil {
			copies = *s.Scale
		}
		if s.Deploy != nil && s.Deploy.Replicas != nil {
			copies = *s.Deploy.Replicas
		}
		if copies > 1 {
			shared := false
			for _, v := range spec.Volumes {
				shared = shared || v.From != ""
			}
			switch {
			case spec.Advanced != nil && spec.Advanced.HostNetwork:
				warn("%s: runs one copy (it uses the server's network)", n)
			case shared:
				warn("%s: runs one copy (it shares a volume with another service, and copies run on other servers)", n)
			default:
				if copies > pods.MaxReplicas {
					warn("%s: %d replicas asked; runs %d", n, copies, pods.MaxReplicas)
					copies = pods.MaxReplicas
				}
				spec.Replicas = copies
				if len(spec.Volumes) > 0 {
					warn("%s: runs %d copies spread over the servers; each has its own volumes", n, copies)
				}
			}
		}
		if otherSecOpts || s.Pid == "host" || s.Ipc == "host" {
			note("security options other than seccomp=unconfined, and host pid/ipc, are ignored")
		}
		if s.ShmSize > 0 {
			spec.ShmMB = int(s.ShmSize >> 20)
		}
		p.Spec = spec
		plan.Pods = append(plan.Pods, p)
	}
	// A service whose volume another service uses runs one copy: the copies
	// would each have their own volume, which the other service never sees.
	lent := map[string]bool{}
	for _, pp := range plan.Pods {
		for _, v := range pp.Spec.Volumes {
			if v.From != "" {
				lent[v.From] = true
			}
		}
	}
	for i := range plan.Pods {
		if sp := &plan.Pods[i].Spec; sp.Replicas > 1 && lent[sp.Name] {
			warn("%s: runs one copy (another service uses its volume)", plan.Pods[i].Service)
			sp.Replicas = 0
		}
	}
	for _, ref := range envFileRefs(src.Compose) {
		if _, ok := src.Files[ref]; !ok && !(ref == ".env" && src.DotEnv != "") {
			warn("env_file %s was not uploaded; the services that use it start without its variables", ref)
		}
	}
	known := map[string]bool{}
	for _, v := range plan.Variables {
		known[v.Name] = true
	}
	for _, k := range sortedNames(emptySecrets) {
		if !known[k] {
			plan.Variables = append(plan.Variables, Variable{Name: k, Required: true, Secret: true, Empty: true})
		}
	}
	for _, v := range plan.Variables {
		if v.Required && !v.Set {
			warn("variable %s has no value (set it below, or in .env)", v.Name)
		}
	}
	return plan, nil
}

// fileObject reads a secret or config: inline content, an environment
// variable, or a file that came with the import.
func fileObject(file, env, content, dir string, src Source, have map[string]string) (string, error) {
	switch {
	case content != "":
		return content, nil
	case env != "":
		v, ok := have[env]
		if !ok {
			return "", fmt.Errorf("environment variable %s is not set", env)
		}
		return v, nil
	case file != "":
		rel, inside := relTo(dir, file)
		if c, ok := src.Files[rel]; inside && ok {
			return c, nil
		}
		return "", fmt.Errorf("file %s was not uploaded with the compose file", file)
	}
	return "", errors.New("no content")
}

func relTo(dir, p string) (string, bool) {
	rel, err := filepath.Rel(dir, p)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

func uniq(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func shellJoin(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		if a != "" && !strings.ContainsAny(a, " \t\n'\"\\$`;&|<>()*?[]{}~#!") {
			q[i] = a
		} else {
			q[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
	}
	return strings.Join(q, " ")
}

// topo orders services so dependencies come first.
func topo(proj *types.Project, names []string) ([]string, error) {
	state := map[string]int{} // 1 visiting, 2 done
	var out []string
	var visit func(string, []string) error
	visit = func(n string, path []string) error {
		switch state[n] {
		case 2:
			return nil
		case 1:
			return fmt.Errorf("services depend on each other in a circle: %s", strings.Join(append(path, n), " → "))
		}
		state[n] = 1
		deps := make([]string, 0)
		for d := range proj.Services[n].DependsOn {
			if _, ok := proj.Services[d]; ok {
				deps = append(deps, d)
			}
		}
		sort.Strings(deps)
		for _, d := range deps {
			if err := visit(d, append(path, n)); err != nil {
				return err
			}
		}
		state[n] = 2
		out = append(out, n)
		return nil
	}
	for _, n := range names {
		if err := visit(n, nil); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// envFileRefs lists the env_file paths a compose file mentions.
func envFileRefs(compose string) []string {
	var doc struct {
		Services map[string]struct {
			EnvFile any `yaml:"env_file"`
		} `yaml:"services"`
	}
	if yaml.Unmarshal([]byte(compose), &doc) != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = strings.TrimPrefix(path.Clean("/"+filepath.ToSlash(p)), "/")
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, s := range doc.Services {
		switch v := s.EnvFile.(type) {
		case string:
			add(v)
		case []any:
			for _, e := range v {
				switch f := e.(type) {
				case string:
					add(f)
				case map[string]any:
					if p, ok := f["path"].(string); ok {
						add(p)
					}
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// NeedsVariables is returned when the file cannot be read until some
// ${VARIABLES} have values.
type NeedsVariables struct {
	Missing []string
	Cause   error
}

func (e *NeedsVariables) Error() string {
	return "set these variables first: " + strings.Join(e.Missing, ", ")
}

// MakePlan reads a compose file and maps it to pods. When variables are
// missing and the file cannot be read without them, it returns the plan
// with just the variables, and a *NeedsVariables error.
func MakePlan(ctx context.Context, project, env string, src Source) (*Plan, error) {
	have := parseDotEnv(src.DotEnv)
	for k, v := range src.Variables {
		have[k] = v
	}
	vars := variables(src.Compose, have)
	proj, dir, cleanup, err := Load(ctx, project, src)
	if err != nil {
		var missing []string
		for _, v := range vars {
			if v.Required && !v.Set {
				missing = append(missing, v.Name)
			}
		}
		if len(missing) > 0 {
			return &Plan{Project: project, Environment: env, Variables: vars}, &NeedsVariables{Missing: missing, Cause: err}
		}
		return nil, err
	}
	defer cleanup()
	return Convert(proj, dir, project, env, src)
}

func init() {
	// compose-go logs interpolation warnings through logrus; the plan
	// reports missing variables itself.
	logrus.SetLevel(logrus.ErrorLevel)
}

// secretName reports whether a variable name looks like a password or key.
func secretName(n string) bool {
	up := strings.ToUpper(n)
	return strings.Contains(up, "PASSWORD") || strings.Contains(up, "SECRET") || strings.Contains(up, "TOKEN") ||
		strings.HasSuffix(up, "_KEY") || strings.HasSuffix(up, "PASS") || strings.HasSuffix(up, "_PASSWD")
}

func sortedNames(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// LabelHealth declares a health check: "http:PORT/PATH", "tcp:PORT" or
// "cmd:COMMAND", optionally followed by grace=SECONDS, interval=SECONDS,
// failures=N (e.g. "http:3000/api/health grace=120").
const LabelHealth = "cloudify.health"

// ParseHealthLabel reads a cloudify.health label.
func ParseHealthLabel(v string) (*pods.HealthCheck, error) {
	v = strings.TrimSpace(v)
	var opts []string
	spec := v
	if !strings.HasPrefix(v, "cmd:") {
		f := strings.Fields(v)
		if len(f) == 0 {
			return nil, fmt.Errorf("empty")
		}
		spec, opts = f[0], f[1:]
	}
	kind, rest, ok := strings.Cut(spec, ":")
	if !ok {
		return nil, fmt.Errorf("%q: use http:PORT/PATH, tcp:PORT or cmd:COMMAND", v)
	}
	hc := &pods.HealthCheck{}
	switch kind {
	case "http":
		port, path, _ := strings.Cut(rest, "/")
		n, err := strconv.Atoi(port)
		if err != nil {
			return nil, fmt.Errorf("%q: bad port", v)
		}
		hc.Type, hc.Port, hc.Path = pods.CheckHTTP, n, "/"+path
	case "tcp":
		n, err := strconv.Atoi(rest)
		if err != nil {
			return nil, fmt.Errorf("%q: bad port", v)
		}
		hc.Type, hc.Port = pods.CheckTCP, n
	case "cmd":
		hc.Type, hc.Command = pods.CheckCommand, rest
	default:
		return nil, fmt.Errorf("%q: unknown check %q", v, kind)
	}
	for _, o := range opts {
		k, val, _ := strings.Cut(o, "=")
		n, err := strconv.Atoi(val)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("%q: bad option %q", v, o)
		}
		switch k {
		case "grace":
			hc.Grace = &n
		case "interval":
			hc.Interval = n
		case "failures":
			hc.Failures = n
		default:
			return nil, fmt.Errorf("%q: unknown option %q", v, k)
		}
	}
	if err := hc.Normalize(); err != nil {
		return nil, err
	}
	return hc, nil
}

// filesUnder lists the files below a folder (relative paths), sorted.
func filesUnder(files map[string]string, dir string) []string {
	var out []string
	for f := range files {
		if strings.HasPrefix(f, dir+"/") {
			out = append(out, f)
		}
	}
	sort.Strings(out)
	return out
}
