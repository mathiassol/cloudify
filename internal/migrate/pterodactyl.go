package migrate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// Pterodactyl and Pelican panels share these APIs: the application API (an
// admin key, ptla_) to read servers and eggs, and the client API (a user
// key, ptlc_) to read files.

type pteroPanel struct {
	base, appKey, clientKey string
	http                    *http.Client
}

func (p *pteroPanel) get(ctx context.Context, key, path string, out any) error {
	return p.do(ctx, key, "GET", path, nil, out)
}

func (p *pteroPanel) do(ctx context.Context, key, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(p.base, "/")+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Accept", "application/json")
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode >= 300 {
		return answerError("panel "+method+" "+path, resp.StatusCode, b)
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

// pteroServer is a panel server as the application API describes it.
type pteroServer struct {
	ID          int    `json:"id"`
	Identifier  string `json:"identifier"`
	UUID        string `json:"uuid"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Suspended   bool   `json:"suspended"`
	Limits      struct {
		Memory int `json:"memory"`
		Disk   int `json:"disk"`
		CPU    int `json:"cpu"`
	} `json:"limits"`
	Egg       int `json:"egg"`
	Nest      int `json:"nest"`
	Container struct {
		StartupCommand string         `json:"startup_command"`
		Image          string         `json:"image"`
		Environment    map[string]any `json:"environment"`
	} `json:"container"`
	Relationships struct {
		Allocations struct {
			Data []struct {
				Attributes struct {
					ID       int    `json:"id"`
					Port     int    `json:"port"`
					Assigned bool   `json:"assigned"`
					IP       string `json:"ip"`
				} `json:"attributes"`
			} `json:"data"`
		} `json:"allocations"`
	} `json:"relationships"`
	Allocation int `json:"allocation"` // the default allocation id
}

// pteroEgg is an egg as the application API describes it.
type pteroEgg struct {
	Name         string            `json:"name"`
	DockerImages map[string]string `json:"docker_images"`
	Startup      string            `json:"startup"`
	Config       struct {
		Files json.RawMessage `json:"files"`
		Stop  string          `json:"stop"`
	} `json:"config"`
	Script struct {
		Install   string `json:"install"`
		Container string `json:"container"`
		Entry     string `json:"entry"`
	} `json:"script"`
	Features []string `json:"features"`
}

// PteroPlan is what a panel server becomes.
type PteroPlan struct {
	ID       int       `json:"id"`
	Name     string    `json:"name"` // panel name
	Pod      string    `json:"pod"`  // pod name
	Egg      string    `json:"egg"`
	Port     int       `json:"port"`
	MemoryMB int       `json:"memoryMB"`
	Spec     pods.Spec `json:"spec"`
	Notes    []string  `json:"notes"` // what does not map cleanly
}

func (m *Module) panel(in pteroInput) (*pteroPanel, error) {
	u, err := url.Parse(in.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, api.BadRequest("enter the panel's address, e.g. https://panel.example.com")
	}
	if in.AppKey == "" {
		return nil, api.BadRequest("an application API key (ptla_…) is needed to read the servers")
	}
	return &pteroPanel{base: strings.TrimRight(in.URL, "/"), appKey: in.AppKey, clientKey: in.ClientKey, http: m.HTTP}, nil
}

type pteroInput struct {
	URL       string `json:"url"`
	AppKey    string `json:"appKey"`
	ClientKey string `json:"clientKey"` // needed to copy files
	// Import: which servers (panel ids), on which Cloudify server.
	Servers    []PteroChoice `json:"servers"`
	Node       string        `json:"node"`
	CopyFiles  bool          `json:"copyFiles"`
	StopSource bool          `json:"stopSource"` // stop the panel server first, for a consistent copy
	Start      bool          `json:"start"`
}

// PteroChoice picks a panel server and names its pod.
type PteroChoice struct {
	ID  int    `json:"id"`
	Pod string `json:"pod"`
}

// scan lists the panel's servers and what each becomes.
func (m *Module) pteroScan(ctx context.Context, p *pteroPanel) ([]PteroPlan, error) {
	var out []PteroPlan
	eggs := map[int]*pteroEgg{}
	for page := 1; page < 50; page++ {
		var res struct {
			Data []struct {
				Attributes pteroServer `json:"attributes"`
			} `json:"data"`
			Meta struct {
				Pagination struct {
					TotalPages int `json:"total_pages"`
				} `json:"pagination"`
			} `json:"meta"`
		}
		if err := p.get(ctx, p.appKey, fmt.Sprintf("/api/application/servers?include=allocations&per_page=100&page=%d", page), &res); err != nil {
			return nil, err
		}
		for _, d := range res.Data {
			s := d.Attributes
			egg, ok := eggs[s.Egg]
			if !ok {
				egg = p.egg(ctx, s.Nest, s.Egg)
				eggs[s.Egg] = egg
			}
			out = append(out, pteroPlan(s, egg))
		}
		if page >= res.Meta.Pagination.TotalPages {
			break
		}
	}
	return out, nil
}

// egg reads an egg (Pterodactyl nests it; Pelican does not).
func (p *pteroPanel) egg(ctx context.Context, nest, id int) *pteroEgg {
	var res struct {
		Attributes pteroEgg `json:"attributes"`
	}
	if err := p.get(ctx, p.appKey, fmt.Sprintf("/api/application/nests/%d/eggs/%d", nest, id), &res); err == nil {
		return &res.Attributes
	}
	if err := p.get(ctx, p.appKey, fmt.Sprintf("/api/application/eggs/%d", id), &res); err == nil {
		return &res.Attributes
	}
	return nil
}

func pteroPlan(s pteroServer, egg *pteroEgg) PteroPlan {
	plan := PteroPlan{ID: s.ID, Name: s.Name, Pod: podName(s.Name), MemoryMB: s.Limits.Memory, Notes: []string{}}
	for _, a := range s.Relationships.Allocations.Data {
		if a.Attributes.ID == s.Allocation || plan.Port == 0 {
			plan.Port = a.Attributes.Port
		}
	}
	env := map[string]string{}
	for k, v := range s.Container.Environment {
		switch x := v.(type) {
		case nil:
		case string:
			env[k] = x
		case float64:
			env[k] = strconv.FormatFloat(x, 'f', -1, 64)
		default:
			env[k] = fmt.Sprint(x)
		}
	}
	for k := range env {
		if strings.HasPrefix(k, "P_SERVER_") {
			delete(env, k) // set by Wings, not part of the server
		}
	}
	env["STARTUP"] = s.Container.StartupCommand
	env["SERVER_MEMORY"] = strconv.Itoa(s.Limits.Memory)
	env["SERVER_IP"] = "0.0.0.0"
	env["SERVER_PORT"] = strconv.Itoa(plan.Port)
	if env["TZ"] == "" {
		env["TZ"] = "UTC"
	}
	spec := pods.Spec{Name: plan.Pod, Description: firstLine(s.Description), Image: s.Container.Image, Env: env, MemoryMB: s.Limits.Memory,
		Console: true, Restart: pods.RestartOnFailure, Volumes: []rt.Volume{{Name: "data", Path: "/home/container"}}}
	if s.Limits.CPU > 0 {
		spec.CPU = float64(s.Limits.CPU) / 100
	}
	if s.Limits.Disk > 0 {
		spec.DiskGB = (s.Limits.Disk + 1023) / 1024
	}
	if plan.Port > 0 {
		spec.Ports = []rt.Port{{Name: "game", Port: plan.Port, Protocol: "tcp"}, {Name: "game-udp", Port: plan.Port, Protocol: "udp"}}
	}
	for _, a := range s.Relationships.Allocations.Data {
		if a.Attributes.Port != plan.Port {
			plan.Notes = append(plan.Notes, fmt.Sprintf("extra port %d: added to the pod; publish it as an endpoint if players use it", a.Attributes.Port))
			spec.Ports = append(spec.Ports, rt.Port{Name: fmt.Sprintf("p%d", a.Attributes.Port), Port: a.Attributes.Port, Protocol: "tcp"})
		}
	}
	if egg != nil {
		plan.Egg = egg.Name
		e := &Egg{Name: egg.Name, Startup: egg.Startup, Features: egg.Features}
		e.Config.Files, e.Config.Stop = egg.Config.Files, egg.Config.Stop
		spec.StopCommand = egg.Config.Stop
		spec.ConfigFiles = e.configFiles()
		switch e.kind() {
		case "minecraft":
			spec.Query = &pods.GameQuery{Protocol: pods.QueryMinecraft, Port: plan.Port}
			kept := spec.Ports[:0:0] // Java edition: no UDP game port
			for _, pt := range spec.Ports {
				if pt.Name != "game-udp" {
					kept = append(kept, pt)
				}
			}
			spec.Ports = kept
		case "steam":
			spec.Query = &pods.GameQuery{Protocol: pods.QuerySource, Port: plan.Port}
		}
		if strings.TrimSpace(egg.Script.Install) != "" && egg.Script.Container != "" {
			entry := egg.Script.Entry
			if entry == "" {
				entry = "bash"
			}
			spec.Install = &rt.Install{Image: egg.Script.Container, Entrypoint: []string{entry}, Script: egg.Script.Install, Volume: "data"}
		}
	} else {
		plan.Notes = append(plan.Notes, "the egg could not be read: no install script, config files or stop command")
	}
	if s.Suspended {
		plan.Notes = append(plan.Notes, "suspended on the panel")
	}
	plan.Spec = spec
	return plan
}

var podNameRe = strings.NewReplacer(" ", "-", "_", "-", ".", "-")

func podName(s string) string {
	s = strings.ToLower(podNameRe.Replace(strings.TrimSpace(s)))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 50 {
		out = strings.Trim(out[:50], "-")
	}
	if out == "" {
		out = "server"
	}
	return out
}

func (m *Module) handlePteroScan(w http.ResponseWriter, r *http.Request) error {
	var in pteroInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	p, err := m.panel(in)
	if err != nil {
		return err
	}
	plans, err := m.pteroScan(r.Context(), p)
	if err != nil {
		return api.E(http.StatusBadGateway, "panel_error", "%v", err)
	}
	if plans == nil {
		plans = []PteroPlan{}
	}
	api.OK(w, map[string]any{"servers": plans})
	return nil
}

func (m *Module) handlePteroImport(w http.ResponseWriter, r *http.Request) error {
	var in pteroInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if m.forward(w, r, m.nodeID(in.Node)) {
		return nil
	}
	p, err := m.panel(in)
	if err != nil {
		return err
	}
	if in.CopyFiles && in.ClientKey == "" {
		return api.BadRequest("copying files needs a client API key (ptlc_…) of a user who can access the servers")
	}
	if len(in.Servers) == 0 {
		return api.BadRequest("choose the servers to import")
	}
	plans, err := m.pteroScan(r.Context(), p)
	if err != nil {
		return api.E(http.StatusBadGateway, "panel_error", "%v", err)
	}
	byID := map[int]PteroPlan{}
	for _, pl := range plans {
		byID[pl.ID] = pl
	}
	var chosen []PteroPlan
	var names []string
	for _, c := range in.Servers {
		pl, ok := byID[c.ID]
		if !ok {
			return api.BadRequest("the panel has no server %d", c.ID)
		}
		if c.Pod != "" {
			pl.Pod = c.Pod
		}
		pl.Spec.Name, pl.Spec.Node = pl.Pod, m.c.NodeID
		f := false
		pl.Spec.Start = &f
		if err := pl.Spec.Normalize(); err != nil {
			return api.BadRequest("%s: %v", pl.Name, err)
		}
		pl.Pod = pl.Spec.Name // as normalized ("Web " is web): the files go where the pod is
		if _, exists := m.pods.Get(pl.Pod); exists {
			return api.Conflict("a pod named %s exists already; give the server another name", pl.Pod)
		}
		chosen = append(chosen, pl)
		names = append(names, pl.Name+" → "+pl.Pod)
	}
	pr := authz.From(r.Context())
	job := m.newJob("pterodactyl", pr.UserID, names)
	go m.runPteroImport(context.WithoutCancel(r.Context()), &job, p, chosen, in, pr)
	m.c.Audit(r, "migrate.pterodactyl", in.URL, map[string]any{"servers": len(chosen)})
	api.JSON(w, http.StatusAccepted, map[string]any{"job": job})
	return nil
}

func (m *Module) nodeID(ref string) string {
	if ref == "" {
		return ""
	}
	for _, n := range m.nodes.List() {
		if n.ID == ref || strings.EqualFold(n.Name, ref) {
			return n.ID
		}
	}
	return ref
}

func (m *Module) runPteroImport(ctx context.Context, j *Job, p *pteroPanel, plans []PteroPlan, in pteroInput, pr *authz.Principal) {
	for i, pl := range plans {
		m.step(j, i, "running", "creating the pod")
		if err := m.pteroOne(ctx, j, i, p, pl, in, pr); err != nil {
			m.step(j, i, "failed", err.Error())
			continue
		}
		j.Pods = append(j.Pods, pl.Pod)
		m.step(j, i, "done", "imported")
	}
	m.finish(j, nil)
}

func (m *Module) pteroOne(ctx context.Context, j *Job, i int, p *pteroPanel, pl PteroPlan, in pteroInput, pr *authz.Principal) error {
	if in.CopyFiles {
		// The server's identifier (client API) from its panel id.
		var res struct {
			Attributes pteroServer `json:"attributes"`
		}
		if err := p.get(ctx, p.appKey, fmt.Sprintf("/api/application/servers/%d", pl.ID), &res); err != nil {
			return err
		}
		ident := res.Attributes.Identifier
		if in.StopSource {
			m.step(j, i, "running", "stopping it on the panel")
			if err := p.stopServer(ctx, ident); err != nil {
				return err
			}
		}
		m.step(j, i, "running", "copying its files")
		if !api.ValidName(pl.Pod) { // checked by the spec's validation already
			return fmt.Errorf("invalid pod name %q", pl.Pod)
		}
		dir := filepath.Join(m.pods.PodDir(pl.Pod), "volumes", "data")
		owner, err := p.copyFiles(ctx, ident, dir)
		if err != nil {
			return fmt.Errorf("copy files: %w", err)
		}
		// Wings runs servers as its own user: keep it, so the files stay writable.
		if owner != "" {
			pl.Spec.User = owner
		}
		if pl.Spec.Install != nil {
			// The copied files may hold a link by that name: not followed.
			_ = rt.WriteInstalledMarker(dir, []byte("imported "+time.Now().UTC().Format(time.RFC3339)+"\n"))
		}
	}
	pl.Spec.Start = &in.Start
	if _, err := m.pods.Create(pl.Spec, pr); err != nil {
		return err
	}
	return nil
}

// stopServer asks the panel to stop a server and waits until it is off.
func (p *pteroPanel) stopServer(ctx context.Context, ident string) error {
	if err := p.do(ctx, p.clientKey, "POST", "/api/client/servers/"+ident+"/power", map[string]string{"signal": "stop"}, nil); err != nil {
		return err
	}
	for i := 0; i < 60; i++ {
		var res struct {
			Attributes struct {
				CurrentState string `json:"current_state"`
			} `json:"attributes"`
		}
		if err := p.get(ctx, p.clientKey, "/api/client/servers/"+ident+"/resources", &res); err == nil && res.Attributes.CurrentState == "offline" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return errors.New("the server did not stop on the panel within two minutes")
}

// copyFiles archives the server's files on the panel, downloads the
// archive and unpacks it into dir. It returns the files' owner (uid:gid).
func (p *pteroPanel) copyFiles(ctx context.Context, ident, dir string) (string, error) {
	var list struct {
		Data []struct {
			Attributes struct {
				Name string `json:"name"`
			} `json:"attributes"`
		} `json:"data"`
	}
	if err := p.get(ctx, p.clientKey, "/api/client/servers/"+ident+"/files/list?directory=%2F", &list); err != nil {
		return "", err
	}
	var names []string
	for _, d := range list.Data {
		names = append(names, d.Attributes.Name)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	if len(names) == 0 {
		return "", nil
	}
	var arc struct {
		Attributes struct {
			Name string `json:"name"`
		} `json:"attributes"`
	}
	if err := p.do(ctx, p.clientKey, "POST", "/api/client/servers/"+ident+"/files/compress", map[string]any{"root": "/", "files": names}, &arc); err != nil {
		return "", err
	}
	archive := arc.Attributes.Name
	defer func() {
		_ = p.do(context.WithoutCancel(ctx), p.clientKey, "POST", "/api/client/servers/"+ident+"/files/delete", map[string]any{"root": "/", "files": []string{archive}}, nil)
	}()
	var dl struct {
		Attributes struct {
			URL string `json:"url"`
		} `json:"attributes"`
	}
	if err := p.get(ctx, p.clientKey, "/api/client/servers/"+ident+"/files/download?file="+url.QueryEscape("/"+archive), &dl); err != nil {
		return "", err
	}
	if u, err := url.Parse(dl.Attributes.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", fmt.Errorf("the panel gave no valid download address")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", dl.Attributes.URL, nil)
	if err != nil {
		return "", err
	}
	big := *p.http // same address checks; a long timeout for big archives
	big.Timeout = 6 * time.Hour
	resp, err := big.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("downloading the archive: HTTP %d", resp.StatusCode)
	}
	return untarGz(resp.Body, dir, archive)
}

// untarGz unpacks a .tar.gz into dir, refusing paths outside it, keeping
// owners; it skips the entry named skip (the archive itself) and returns
// the most common owner as "uid:gid". All writes go through an os.Root: the
// archive is made by the panel from files its users control, and a chain of
// links (each harmless on its own) must not let a later entry escape.
func untarGz(r io.Reader, dir, skip string) (string, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return "", err
	}
	tr := tar.NewReader(gz)
	owners := map[string]int{}
	abs, _ := filepath.Abs(dir)
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return "", err
	}
	defer root.Close()
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", err
		}
		name := filepath.Clean("/" + filepath.FromSlash(h.Name))
		if strings.TrimPrefix(filepath.ToSlash(name), "/") == skip {
			continue
		}
		rel := strings.TrimLeft(name, string(filepath.Separator))
		if rel == "" {
			rel = "."
		}
		if !filepath.IsLocal(rel) {
			return "", fmt.Errorf("unsafe path %q in the archive", h.Name)
		}
		owners[fmt.Sprintf("%d:%d", h.Uid, h.Gid)]++
		mode := os.FileMode(h.Mode).Perm()
		switch h.Typeflag {
		case tar.TypeDir:
			if err := mkParents(root, filepath.Dir(rel), h.Uid, h.Gid); err != nil {
				return "", err
			}
			if err := root.MkdirAll(rel, mode|0o700); err != nil {
				return "", err
			}
		case tar.TypeReg:
			if err := mkParents(root, filepath.Dir(rel), h.Uid, h.Gid); err != nil {
				return "", err
			}
			f, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return "", err
			}
			_, err = io.Copy(f, tr)
			f.Close()
			if err != nil {
				return "", err
			}
		case tar.TypeSymlink:
			// Only links that point inside the folder (a first filter; the
			// root is what stops chains of links from leading out).
			dest := h.Linkname
			if !filepath.IsAbs(dest) {
				dest = filepath.Join(abs, filepath.Dir(rel), dest)
			} else {
				dest = filepath.Join(abs, dest)
			}
			if dest != abs && !strings.HasPrefix(dest, abs+string(filepath.Separator)) {
				continue
			}
			_ = mkParents(root, filepath.Dir(rel), h.Uid, h.Gid)
			_ = root.Remove(rel)
			if err := root.Symlink(h.Linkname, rel); err != nil {
				return "", err
			}
		default:
			continue
		}
		_ = root.Lchown(rel, h.Uid, h.Gid)
	}
	best, n := "", 0
	for o, c := range owners {
		if c > n {
			best, n = o, c
		}
	}
	if best != "" {
		var uid, gid int
		fmt.Sscanf(best, "%d:%d", &uid, &gid)
		_ = root.Lchown(".", uid, gid)
		if uid == 0 && gid == 0 {
			return "", nil
		}
	}
	return best, nil
}

// mkParents creates the missing folders of dir (relative to root), owned
// like the entry that needs them (archives often leave folder entries out).
func mkParents(root *os.Root, dir string, uid, gid int) error {
	var missing []string
	for d := dir; d != "." && d != string(filepath.Separator); d = filepath.Dir(d) {
		if _, err := root.Lstat(d); err == nil {
			break
		}
		missing = append(missing, d)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := root.Mkdir(missing[i], 0o755); err != nil && !os.IsExist(err) {
			return err
		}
		_ = root.Lchown(missing[i], uid, gid)
	}
	return nil
}
