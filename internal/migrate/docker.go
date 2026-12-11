package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// DockerSocket is where this server's Docker Engine listens.
var DockerSocket = "/var/run/docker.sock"

// docker is a small Docker Engine API client.
type docker struct {
	http *http.Client
	base string
}

func (m *Module) docker() (*docker, error) {
	if m.DockerAPI != "" { // tests
		return &docker{http: m.HTTP, base: m.DockerAPI}, nil
	}
	if _, err := os.Stat(DockerSocket); err != nil {
		return nil, api.E(http.StatusNotFound, "no_docker", "Docker is not running on this server (no %s)", DockerSocket)
	}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", DockerSocket)
	}}
	c := &http.Client{Transport: tr, Timeout: 10 * time.Minute}
	return &docker{http: c, base: "http://docker/v" + apiVersion(c, "http://docker")}, nil
}

// apiVersion asks the engine which API version it speaks, like the Docker
// client does: engines drop old versions (Docker 29 needs 1.44 or later), and
// the fields read here have been stable since 1.41.
func apiVersion(c *http.Client, host string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, host+"/_ping", nil)
	resp, err := c.Do(req)
	if err != nil {
		return "1.41"
	}
	resp.Body.Close()
	v := resp.Header.Get("Api-Version")
	var major, minor int
	if _, err := fmt.Sscanf(v, "%d.%d", &major, &minor); err != nil || major != 1 || minor < 24 {
		return "1.41"
	}
	return fmt.Sprintf("%d.%d", major, minor)
}

func (d *docker) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, method, d.base+path, rd)
	if err != nil {
		return err
	}
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := d.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotModified {
		return fmt.Errorf("docker %s %s: %d %s", method, path, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

// dockerContainer is what inspect returns (the parts Cloudify uses).
type dockerContainer struct {
	ID     string                 `json:"Id"`
	Name   string                 `json:"Name"`
	State  struct{ Running bool } `json:"State"`
	Config struct {
		Image        string              `json:"Image"`
		Env          []string            `json:"Env"`
		Cmd          []string            `json:"Cmd"`
		Entrypoint   []string            `json:"Entrypoint"`
		User         string              `json:"User"`
		WorkingDir   string              `json:"WorkingDir"`
		ExposedPorts map[string]struct{} `json:"ExposedPorts"`
		Labels       map[string]string   `json:"Labels"`
	} `json:"Config"`
	HostConfig struct {
		PortBindings  map[string][]struct{ HostIP, HostPort string } `json:"PortBindings"`
		RestartPolicy struct{ Name string }                          `json:"RestartPolicy"`
		Memory        int64                                          `json:"Memory"`
		NanoCpus      int64                                          `json:"NanoCpus"`
		Privileged    bool                                           `json:"Privileged"`
		NetworkMode   string                                         `json:"NetworkMode"`
		CapAdd        []string                                       `json:"CapAdd"`
		Devices       []struct{ PathOnHost string }                  `json:"Devices"`
	} `json:"HostConfig"`
	Mounts []struct {
		Type        string `json:"Type"` // volume | bind | tmpfs
		Name        string `json:"Name"`
		Source      string `json:"Source"`
		Destination string `json:"Destination"`
		RW          bool   `json:"RW"`
	} `json:"Mounts"`
}

type dockerImage struct {
	RepoDigests []string `json:"RepoDigests"`
	Config      struct {
		Env        []string `json:"Env"`
		Cmd        []string `json:"Cmd"`
		Entrypoint []string `json:"Entrypoint"`
		User       string   `json:"User"`
		WorkingDir string   `json:"WorkingDir"`
	} `json:"Config"`
}

// DockerPlan is what a container becomes.
type DockerPlan struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"` // container name
	Pod       string     `json:"pod"`
	Image     string     `json:"image"`
	Running   bool       `json:"running"`
	Project   string     `json:"project,omitempty"` // compose project
	Service   string     `json:"service,omitempty"`
	Spec      pods.Spec  `json:"spec"`
	Copies    []DataCopy `json:"copies"`    // volumes and folders whose data comes along
	Publish   []Publish  `json:"publish"`   // published host ports
	LocalOnly bool       `json:"localOnly"` // the image is not in a registry: it is copied from Docker
	Notes     []string   `json:"notes"`
}

// DataCopy copies a Docker volume or bind-mounted folder into a pod volume.
type DataCopy struct {
	From   string `json:"from"` // host path
	Volume string `json:"volume"`
	Size   int64  `json:"size"`
}

// Publish is a port Docker published on the server.
type Publish struct {
	Port     int    `json:"port"`     // in the container
	Public   int    `json:"public"`   // on the server
	Protocol string `json:"protocol"` // tcp | udp
}

func (m *Module) dockerScan(ctx context.Context, d *docker) ([]DockerPlan, error) {
	var list []struct {
		ID string `json:"Id"`
	}
	if err := d.do(ctx, "GET", "/containers/json?all=1", nil, &list); err != nil {
		return nil, err
	}
	out := []DockerPlan{}
	images := map[string]dockerImage{}
	for _, c := range list {
		var ci dockerContainer
		if err := d.do(ctx, "GET", "/containers/"+c.ID+"/json", nil, &ci); err != nil {
			return nil, err
		}
		img, ok := images[ci.Config.Image]
		if !ok {
			_ = d.do(ctx, "GET", "/images/"+url.PathEscape(ci.Config.Image)+"/json", nil, &img)
			images[ci.Config.Image] = img
		}
		out = append(out, dockerPlan(ci, img))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Project != out[j].Project {
			return out[i].Project < out[j].Project
		}
		return out[i].Pod < out[j].Pod
	})
	return out, nil
}

func dockerPlan(c dockerContainer, img dockerImage) DockerPlan {
	name := strings.TrimPrefix(c.Name, "/")
	p := DockerPlan{ID: c.ID, Name: name, Pod: podName(name), Image: c.Config.Image, Running: c.State.Running,
		Project: c.Config.Labels["com.docker.compose.project"], Service: c.Config.Labels["com.docker.compose.service"],
		LocalOnly: len(img.RepoDigests) == 0, Copies: []DataCopy{}, Publish: []Publish{}, Notes: []string{}}
	s := pods.Spec{Name: p.Pod, Image: c.Config.Image, Env: map[string]string{}}
	imgEnv := map[string]bool{}
	for _, e := range img.Config.Env {
		imgEnv[e] = true
	}
	for _, e := range c.Config.Env {
		if imgEnv[e] {
			continue // the image sets it anyway
		}
		k, v, _ := strings.Cut(e, "=")
		s.Env[k] = v
	}
	if !equal(c.Config.Entrypoint, img.Config.Entrypoint) {
		s.Entrypoint = c.Config.Entrypoint
	}
	if !equal(c.Config.Cmd, img.Config.Cmd) || len(s.Entrypoint) > 0 {
		s.Args = c.Config.Cmd
	}
	if c.Config.User != img.Config.User {
		s.User = c.Config.User
	}
	if c.Config.WorkingDir != img.Config.WorkingDir {
		s.WorkingDir = c.Config.WorkingDir
	}
	switch c.HostConfig.RestartPolicy.Name {
	case "always", "unless-stopped":
		s.Restart = pods.RestartAlways
	case "on-failure":
		s.Restart = pods.RestartOnFailure
	default:
		s.Restart = pods.RestartNever
	}
	if c.HostConfig.Memory > 0 {
		s.MemoryMB = int(c.HostConfig.Memory >> 20)
	}
	if c.HostConfig.NanoCpus > 0 {
		s.CPU = float64(c.HostConfig.NanoCpus) / 1e9
	}
	ports := map[string]bool{}
	for k := range c.Config.ExposedPorts {
		ports[k] = true
	}
	for k := range c.HostConfig.PortBindings {
		ports[k] = true
	}
	keys := make([]string, 0, len(ports))
	for k := range ports {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		ps, proto, _ := strings.Cut(k, "/")
		n, err := strconv.Atoi(ps)
		if err != nil {
			continue
		}
		if proto == "" {
			proto = "tcp"
		}
		s.Ports = append(s.Ports, rt.Port{Port: n, Protocol: proto})
		for _, b := range c.HostConfig.PortBindings[k] {
			if pub, err := strconv.Atoi(b.HostPort); err == nil && pub > 0 {
				p.Publish = append(p.Publish, Publish{Port: n, Public: pub, Protocol: proto})
			}
		}
	}
	for _, mt := range c.Mounts {
		switch mt.Type {
		case "volume":
			vol := volName(mt.Name)
			s.Volumes = append(s.Volumes, rt.Volume{Name: vol, Path: mt.Destination, ReadOnly: !mt.RW})
			p.Copies = append(p.Copies, DataCopy{From: mt.Source, Volume: vol})
		case "bind":
			if st, err := os.Stat(mt.Source); err == nil && !st.IsDir() {
				if st.Size() <= 256<<10 {
					if b, err := os.ReadFile(mt.Source); err == nil {
						s.Files = append(s.Files, rt.File{Path: mt.Destination, Content: string(b), Mode: int(st.Mode().Perm())})
						continue
					}
				}
				p.Notes = append(p.Notes, fmt.Sprintf("the file %s is bigger than 256 KiB: not copied", mt.Source))
				continue
			}
			vol := volName("bind-" + filepath.Base(mt.Source))
			s.Volumes = append(s.Volumes, rt.Volume{Name: vol, Path: mt.Destination, ReadOnly: !mt.RW})
			p.Copies = append(p.Copies, DataCopy{From: mt.Source, Volume: vol})
		case "tmpfs":
		default:
			p.Notes = append(p.Notes, fmt.Sprintf("mount %s (%s) is not copied", mt.Destination, mt.Type))
		}
	}
	if c.HostConfig.Privileged || len(c.HostConfig.CapAdd) > 0 || len(c.HostConfig.Devices) > 0 || c.HostConfig.NetworkMode == "host" {
		adv := &rt.Advanced{Privileged: c.HostConfig.Privileged, CapAdd: c.HostConfig.CapAdd, HostNetwork: c.HostConfig.NetworkMode == "host"}
		for _, dv := range c.HostConfig.Devices {
			adv.Devices = append(adv.Devices, dv.PathOnHost)
		}
		s.Advanced = adv
		p.Notes = append(p.Notes, "uses privileged mode, host network, capabilities or devices: adopting it needs the advanced pod permission")
	}
	if p.Project != "" {
		s.Project = podName(p.Project)
		if p.Service != "" && podName(p.Service) != p.Pod {
			s.Aliases = []string{podName(p.Service)}
		}
	}
	if p.LocalOnly {
		p.Notes = append(p.Notes, "the image was built on this server: it is copied from Docker")
	}
	for k := range c.Config.Labels {
		if strings.HasPrefix(k, "traefik.") {
			p.Notes = append(p.Notes, "has Traefik labels: give it an endpoint in Cloudify instead")
			break
		}
	}
	p.Spec = s
	return p
}

func volName(s string) string {
	n := podName(s)
	if len(n) > 40 {
		n = n[:40]
	}
	return n
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (m *Module) handleDockerScan(w http.ResponseWriter, r *http.Request) error {
	if m.forward(w, r, m.nodeID(r.URL.Query().Get("node"))) {
		return nil
	}
	d, err := m.docker()
	if err != nil {
		return err
	}
	plans, err := m.dockerScan(r.Context(), d)
	if err != nil {
		return api.E(http.StatusBadGateway, "docker_error", "%v", err)
	}
	for i := range plans {
		for j := range plans[i].Copies {
			plans[i].Copies[j].Size = dirSize(plans[i].Copies[j].From)
		}
	}
	api.OK(w, map[string]any{"containers": plans, "node": m.c.NodeID})
	return nil
}

// AdoptInput chooses containers to bring over.
type AdoptInput struct {
	Node       string        `json:"node"`
	Containers []AdoptChoice `json:"containers"`
	// Domain publishes the ports Docker published as <pod>.<domain>, on the
	// same public ports (empty: not published).
	Domain string `json:"domain"`
	// KeepDocker leaves the Docker containers running (the data is then
	// copied while in use).
	KeepDocker bool `json:"keepDocker"`
}

// AdoptChoice is one container and its pod name.
type AdoptChoice struct {
	ID  string `json:"id"`
	Pod string `json:"pod,omitempty"`
}

func (m *Module) handleDockerAdopt(w http.ResponseWriter, r *http.Request) error {
	var in AdoptInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if m.forward(w, r, m.nodeID(in.Node)) {
		return nil
	}
	d, err := m.docker()
	if err != nil {
		return err
	}
	plans, err := m.dockerScan(r.Context(), d)
	if err != nil {
		return api.E(http.StatusBadGateway, "docker_error", "%v", err)
	}
	byID := map[string]DockerPlan{}
	for _, p := range plans {
		byID[p.ID] = p
		byID[p.Name] = p
	}
	pr := authz.From(r.Context())
	var chosen []DockerPlan
	var names []string
	for _, c := range in.Containers {
		p, ok := byID[c.ID]
		if !ok {
			for _, x := range plans {
				if strings.HasPrefix(x.ID, c.ID) && len(c.ID) >= 6 {
					p, ok = x, true
				}
			}
		}
		if !ok {
			return api.BadRequest("no container %q on this server", c.ID)
		}
		if c.Pod != "" {
			p.Pod, p.Spec.Name = c.Pod, c.Pod
		}
		p.Spec.Node = m.c.NodeID
		if err := pods.CheckAdvanced(pr, nil, p.Spec.Advanced); err != nil {
			return api.E(http.StatusForbidden, "forbidden", "%s: %v", p.Name, err)
		}
		if p.Spec.Project != "" && !pods.CanCreate(pr, p.Spec.Project, "") {
			return api.ErrForbidden
		}
		if err := p.Spec.Normalize(); err != nil {
			return api.BadRequest("%s: %v", p.Name, err)
		}
		p.Pod = p.Spec.Name // as normalized ("Web " is web): the files go where the pod is
		if _, exists := m.pods.Get(p.Pod); exists {
			return api.Conflict("a pod named %s exists already; give the container another name", p.Pod)
		}
		chosen = append(chosen, p)
		names = append(names, p.Name+" → "+p.Pod)
	}
	if len(chosen) == 0 {
		return api.BadRequest("choose the containers to adopt")
	}
	job := m.newJob("docker", pr.UserID, names)
	go m.runAdopt(context.WithoutCancel(r.Context()), &job, d, chosen, in, pr)
	m.c.Audit(r, "migrate.docker", m.c.NodeID, map[string]any{"containers": len(chosen)})
	api.JSON(w, http.StatusAccepted, map[string]any{"job": job})
	return nil
}

func (m *Module) runAdopt(ctx context.Context, j *Job, d *docker, plans []DockerPlan, in AdoptInput, pr *authz.Principal) {
	for i, p := range plans {
		m.step(j, i, "running", "")
		if err := m.adoptOne(ctx, j, i, d, p, in, pr); err != nil {
			m.step(j, i, "failed", err.Error())
			continue
		}
		j.Pods = append(j.Pods, p.Pod)
		m.step(j, i, "done", "adopted")
	}
	m.finish(j, nil)
}

func (m *Module) adoptOne(ctx context.Context, j *Job, i int, d *docker, p DockerPlan, in AdoptInput, pr *authz.Principal) error {
	if p.LocalOnly {
		m.step(j, i, "running", "copying the image from Docker")
		if err := m.copyImage(ctx, d, p.Image); err != nil {
			return fmt.Errorf("image: %w", err)
		}
	}
	if !in.KeepDocker {
		m.step(j, i, "running", "stopping it in Docker")
		// Docker must not start it again at boot: Cloudify runs it now.
		_ = d.do(ctx, "POST", "/containers/"+p.ID+"/update", map[string]any{"RestartPolicy": map[string]string{"Name": "no"}}, nil)
		if err := d.do(ctx, "POST", "/containers/"+p.ID+"/stop?t=30", nil, nil); err != nil {
			return err
		}
	}
	for _, c := range p.Copies {
		// Checked by the spec's validation already; they become folders here.
		if !api.ValidName(p.Pod) || !api.ValidName(c.Volume) {
			return fmt.Errorf("invalid pod or volume name %q/%q", p.Pod, c.Volume)
		}
		m.step(j, i, "running", "copying "+c.From)
		dst := filepath.Join(m.pods.PodDir(p.Pod), "volumes", c.Volume)
		if err := copyTree(c.From, dst); err != nil {
			return fmt.Errorf("copy %s: %w", c.From, err)
		}
	}
	if p.Spec.Project != "" {
		if err := m.ensureProject(p.Spec.Project, pr.UserID); err != nil {
			return err
		}
	}
	if _, err := m.pods.Create(p.Spec, pr); err != nil {
		return err
	}
	if in.Domain != "" && m.Endpoints != nil {
		for _, pub := range p.Publish {
			if err := m.Endpoints(ctx, p.Pod+"."+strings.TrimPrefix(in.Domain, "."), p.Pod, pub, pr.UserID); err != nil {
				p.Notes = append(p.Notes, err.Error())
				m.step(j, i, "running", fmt.Sprintf("port %d not published: %v", pub.Public, err))
			}
		}
	}
	return nil
}

// ensureProject creates a compose project's Cloudify project when missing.
func (m *Module) ensureProject(id, by string) error {
	if _, ok := m.pods.GetProject(id); ok {
		return nil
	}
	now := time.Now().UTC()
	return m.pods.PutProject(pods.Project{ID: id, Name: id, Environments: []string{pods.DefaultEnvironment}, CreatedAt: now, UpdatedAt: now, CreatedBy: by})
}

// copyImage moves a locally built image from Docker into containerd.
func (m *Module) copyImage(ctx context.Context, d *docker, ref string) error {
	jobs, ok := m.pods.JobRuntime()
	if !ok {
		return errors.New("this server cannot import images")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", d.base+"/images/"+url.PathEscape(ref)+"/get", nil)
	if err != nil {
		return err
	}
	resp, err := d.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("docker could not export %s: %d", ref, resp.StatusCode)
	}
	_, err = jobs.ImportImage(ctx, resp.Body, ref)
	return err
}

// copyTree copies a folder with owners, modes and links (cp -a). Both sides
// go through an os.Root: the source is a running container's volume, and a
// link in it (or a folder swapped for one mid-copy) must neither pull host
// files into the copy nor make a write land outside dst. Links are copied
// as links, never followed.
func copyTree(src, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	from, err := os.OpenRoot(src)
	if err != nil {
		return err
	}
	defer from.Close()
	to, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer to.Close()
	return fs.WalkDir(from.FS(), ".", func(p string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.FromSlash(p)
		info, err := from.Lstat(rel)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			link, err := from.Readlink(rel)
			if err != nil {
				return err
			}
			_ = to.Remove(rel)
			if err := to.Symlink(link, rel); err != nil {
				return err
			}
		case info.IsDir():
			if err := to.MkdirAll(rel, info.Mode().Perm()|0o700); err != nil {
				return err
			}
			_ = to.Chmod(rel, info.Mode().Perm())
		case info.Mode().IsRegular():
			if err := copyFile(from, to, rel, info.Mode().Perm()); err != nil {
				return err
			}
		default:
			return nil // sockets, pipes, devices
		}
		chownAs(to, rel, info)
		return nil
	})
}

// copyFile copies name from one root to the other.
func copyFile(from, to *os.Root, name string, mode os.FileMode) error {
	in, err := from.Open(name)
	if err != nil {
		return err
	}
	defer in.Close()
	if fi, err := in.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil // swapped for something else since the walk saw it
	}
	out, err := to.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func dirSize(dir string) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, de fs.DirEntry, err error) error {
		if err == nil && de.Type().IsRegular() {
			if i, err := de.Info(); err == nil {
				n += i.Size()
			}
		}
		return nil
	})
	return n
}
