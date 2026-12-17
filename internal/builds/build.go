package builds

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/mathiassol/cloudify/internal/compose"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// buildSpec is one image to build.
type buildSpec struct {
	kind       string // dockerfile | railpack
	src        string // clone on the host
	context    string // build folder, relative to the repository
	dockerfile string // relative to the repository
	args       map[string]string
	target     string
	ref        string
}

// railpackSums are the SHA-256 sums of the pinned Railpack release archives.
var railpackSums = map[string]string{
	"x86_64": "7a3849a68b2f142dcd9cfae68c91c5d5cb3bab4b1e749fc796cd9190a3811ea0",
	"arm64":  "54b50c7ee1cbf2598a41db1e60652d66f9cd19864580a10457dcb533bb848d5a",
}

// shq quotes a string for sh.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// build runs BuildKit in a job and imports the image.
func (m *Module) build(ctx context.Context, jobs rt.Jobs, d *Deploy, b buildSpec) error {
	work := filepath.Join(m.dir, "work", d.ID)
	out := filepath.Join(work, "out-"+ids.Random(4))
	plan := filepath.Join(work, "plan-"+ids.Random(4))
	cache := filepath.Join(m.dir, "cache")
	for _, p := range []string{out, plan, cache} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			return err
		}
	}
	ctxDir := path.Join("/src", b.context)
	var script strings.Builder
	script.WriteString("set -e\n")
	mounts := []rt.JobMount{
		{Source: b.src, Dest: "/src", ReadOnly: true},
		{Source: out, Dest: "/out"},
		{Source: plan, Dest: "/plan"},
		{Source: cache, Dest: "/var/lib/buildkit"},
	}
	cmd := []string{"buildctl-daemonless.sh", "build", "--progress=plain", "--local", "context=" + ctxDir}
	switch b.kind {
	case KindRailpack:
		tool, err := m.railpack(ctx)
		if err != nil {
			return fmt.Errorf("Railpack: %w", err)
		}
		mounts = append(mounts, rt.JobMount{Source: filepath.Dir(tool), Dest: "/tools", ReadOnly: true})
		prep := []string{"/tools/railpack", "prepare", ctxDir, "--plan-out", "/plan/railpack-plan.json", "--info-out", "/plan/railpack-info.json"}
		for _, k := range sortedKeys(b.args) {
			prep = append(prep, "--env", k+"="+b.args[k])
		}
		script.WriteString(quoteAll(prep) + "\n")
		cmd = append(cmd, "--frontend=gateway.v0", "--opt", "source="+RailpackFront, "--local", "dockerfile=/plan")
	default:
		dir, name := path.Split(b.dockerfile)
		cmd = append(cmd, "--frontend=dockerfile.v0", "--local", "dockerfile="+path.Join("/src", dir), "--opt", "filename="+name)
		for _, k := range sortedKeys(b.args) {
			cmd = append(cmd, "--opt", "build-arg:"+k+"="+b.args[k])
		}
		if b.target != "" {
			cmd = append(cmd, "--opt", "target="+b.target)
		}
	}
	cmd = append(cmd, "--output", "type=oci,dest=/out/image.tar")
	script.WriteString("exec " + quoteAll(cmd) + "\n")
	if err := os.WriteFile(filepath.Join(plan, "build.sh"), []byte(script.String()), 0o755); err != nil {
		return err
	}
	jobLog := m.logPath(d.ID) + ".build"
	_ = os.Remove(jobLog)
	code, err := jobs.RunJob(ctx, rt.Job{Name: "build-" + d.ID, Image: BuildKitImage, Args: []string{"sh", "/plan/build.sh"},
		Mounts: mounts, Privileged: true, LogPath: jobLog, Registries: m.pm.Registries})
	m.appendJobLog(d.ID)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("the build failed (exit code %d); the log shows why", code)
	}
	f, err := os.Open(filepath.Join(out, "image.tar"))
	if err != nil {
		return fmt.Errorf("the build produced no image: %w", err)
	}
	defer f.Close()
	digest, err := jobs.ImportImage(ctx, f, b.ref)
	if err != nil {
		return fmt.Errorf("storing the image: %w", err)
	}
	m.logf(d.ID, "Image %s (%s)\n", b.ref, short(strings.TrimPrefix(digest, "sha256:")))
	_ = os.RemoveAll(out)
	return nil
}

func quoteAll(a []string) string {
	q := make([]string, len(a))
	for i, s := range a {
		q[i] = shq(s)
	}
	return strings.Join(q, " ")
}

// appendJobLog moves a finished job's output into the deploy log.
func (m *Module) appendJobLog(id string) {
	jl := m.logPath(id) + ".build"
	b, err := os.ReadFile(jl)
	if err != nil {
		return
	}
	m.logf(id, "%s", b)
	_ = os.Remove(jl)
}

// railpack downloads the pinned Railpack binary once per server.
func (m *Module) railpack(ctx context.Context) (string, error) {
	arch := map[string]string{"amd64": "x86_64", "arm64": "arm64"}[runtime.GOARCH]
	sum := railpackSums[arch]
	if sum == "" {
		return "", fmt.Errorf("not available for %s", runtime.GOARCH)
	}
	dir := filepath.Join(m.dir, "tools", "railpack-"+RailpackVersion)
	bin := filepath.Join(dir, "railpack")
	if st, err := os.Stat(bin); err == nil && st.Mode()&0o111 != 0 {
		return bin, nil
	}
	name := fmt.Sprintf("railpack-%s-%s-unknown-linux-musl.tar.gz", RailpackVersion, arch)
	u := "https://github.com/railwayapp/railpack/releases/download/" + RailpackVersion + "/" + name
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	resp, err := (&http.Client{Timeout: 5 * time.Minute}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: HTTP %d", u, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 200<<20))
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(body)
	if hex.EncodeToString(h[:]) != sum {
		return "", fmt.Errorf("the downloaded archive does not match the pinned checksum")
	}
	gz, err := gzip.NewReader(strings.NewReader(string(body)))
	if err != nil {
		return "", err
	}
	tr := tar.NewReader(gz)
	for {
		hd, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		if path.Base(hd.Name) != "railpack" || hd.Typeflag != tar.TypeReg {
			continue
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
		tmp := bin + ".tmp"
		f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			return "", err
		}
		if _, err := io.Copy(f, io.LimitReader(tr, 200<<20)); err != nil {
			f.Close()
			return "", err
		}
		f.Close()
		return bin, os.Rename(tmp, bin)
	}
	return "", fmt.Errorf("no railpack binary in %s", name)
}

// loadCompose reads a compose file from the clone and lists the services to
// build. Files next to the compose file come along (env files, configs,
// mounted folders).
func loadCompose(ctx context.Context, src, file string, r Repo) (compose.Source, map[string]buildSpec, error) {
	content, err := os.ReadFile(filepath.Join(src, filepath.FromSlash(file)))
	if err != nil {
		return compose.Source{}, nil, err
	}
	rel := path.Dir(file)
	if rel == "." {
		rel = ""
	}
	files := walkFiles(filepath.Join(src, filepath.FromSlash(rel)))
	delete(files, path.Base(file))
	dotenv := files[".env"]
	delete(files, ".env")
	cs := compose.Source{Compose: string(content), DotEnv: dotenv, Files: files, Variables: r.Env}
	proj, tmp, cleanup, err := compose.Load(ctx, r.ID, cs)
	if err != nil {
		return cs, nil, err
	}
	defer cleanup()
	builds := map[string]buildSpec{}
	for name, s := range proj.Services {
		if s.Build == nil {
			continue
		}
		ctxRel, err := filepath.Rel(tmp, s.Build.Context)
		ctxPath := path.Join(rel, filepath.ToSlash(ctxRel))
		if err != nil || strings.HasPrefix(ctxPath, "..") || strings.Contains(s.Build.Context, "://") {
			return cs, nil, fmt.Errorf("service %s: the build context must be a folder in the repository", name)
		}
		if ctxPath == "." {
			ctxPath = ""
		}
		df := s.Build.Dockerfile
		if df == "" {
			df = "Dockerfile"
		}
		if filepath.IsAbs(df) {
			if r, err := filepath.Rel(s.Build.Context, df); err == nil {
				df = r
			}
		}
		args := map[string]string{}
		for k, v := range s.Build.Args {
			if v != nil {
				args[k] = *v
			}
		}
		builds[name] = buildSpec{kind: KindDockerfile, src: src, context: ctxPath, dockerfile: path.Join(ctxPath, filepath.ToSlash(df)), args: args, target: s.Build.Target}
	}
	return cs, builds, nil
}

// singleCompose describes a one-image app as a compose file, so every Git
// deploy is a compose stack (project, names, health, start order).
func singleCompose(r Repo, image, service string) (string, error) {
	// Both slots answer to "app" inside the project.
	svc := map[string]any{"image": image, "hostname": "app"}
	if len(r.Env) > 0 {
		svc["environment"] = r.Env
	}
	if r.Port > 0 {
		svc["ports"] = []string{strconv.Itoa(r.Port)}
		hc := "tcp:" + strconv.Itoa(r.Port) + " grace=120"
		if r.HealthPath != "" {
			hc = "http:" + strconv.Itoa(r.Port) + r.HealthPath + " grace=120"
		}
		svc["labels"] = map[string]string{"cloudify.health": hc}
	}
	vols := map[string]any{}
	var mounts []string
	for _, v := range r.Volumes {
		mounts = append(mounts, v.Name+":"+v.Path)
		vols[v.Name] = map[string]any{}
	}
	if len(mounts) > 0 {
		svc["volumes"] = mounts
	}
	limits := map[string]any{}
	if r.MemoryMB > 0 {
		limits["memory"] = strconv.Itoa(r.MemoryMB) + "M"
	}
	if r.CPU > 0 {
		limits["cpus"] = strconv.FormatFloat(r.CPU, 'f', -1, 64)
	}
	if len(limits) > 0 {
		svc["deploy"] = map[string]any{"resources": map[string]any{"limits": limits}}
	}
	doc := map[string]any{"services": map[string]any{service: svc}}
	if len(vols) > 0 {
		doc["volumes"] = vols
	}
	b, err := yaml.Marshal(doc)
	return string(b), err
}

// rollout applies the built images and waits until the pods run (and pass
// their health checks).
func (m *Module) rollout(ctx context.Context, d *Deploy, r Repo, source *compose.Source) error {
	if m.compose == nil {
		return fmt.Errorf("compose is not available")
	}
	by := d.By
	if by == "" {
		by = r.CreatedBy
	}
	var pr = m.principal(by)
	if pr == nil {
		return fmt.Errorf("the person who added this repository can no longer deploy (removed or disabled); edit the repository to take it over")
	}
	env := d.Environment
	if env == "" {
		env = r.Environment
	}
	apply := func(src compose.Source) (*compose.ApplyResult, error) {
		res, err := m.compose.Apply(ctx, pr, compose.ApplyInput{Project: r.ID, Environment: env, Source: src, Node: r.Node, App: "repo:" + r.ID})
		if err != nil {
			return nil, err
		}
		for _, w := range res.Plan.Warnings {
			m.logf(d.ID, "! %s\n", w)
		}
		m.logf(d.ID, "Created %d, updated %d (%d restarted). Waiting for the pods to run and pass their health checks.\n",
			len(res.Created), len(res.Updated), len(res.Restarted))
		return res, nil
	}
	if source != nil {
		// A compose file: services update in place.
		res, err := apply(*source)
		if err != nil {
			return err
		}
		if err := m.waitRunning(ctx, d, res.Stack.Services); err != nil {
			return err
		}
		m.preview(ctx, d, r, res)
		m.live(d, res.Stack.Services)
		return nil
	}
	// One image. Without volumes the new version starts next to the old one
	// (in the other of two slots), takes over its endpoints once healthy, and
	// the old one stops: no downtime. With volumes it restarts in place.
	slotA, slotB := "app", "app-b"
	current := ""
	for _, s := range []string{slotA, slotB} {
		if _, ok := m.pm.Get(compose.PodName(r.ID, env, s)); ok {
			current = s
		}
	}
	next := slotA
	zero := len(r.Volumes) == 0 && current != ""
	switch {
	case zero && current == slotA:
		next = slotB
	case !zero && current != "":
		next = current
		m.logf(d.ID, "The app has volumes, so it restarts in place (a short interruption).\n")
	}
	text, err := singleCompose(r, d.Images["app"], next)
	if err != nil {
		return err
	}
	res, err := apply(compose.Source{Compose: text, Images: map[string]string{}})
	if err != nil {
		return err
	}
	newPod := compose.PodName(r.ID, env, next)
	if err := m.waitRunning(ctx, d, map[string]string{next: newPod}); err != nil {
		if zero {
			_ = m.pm.Delete(newPod)
			return fmt.Errorf("%w; the previous version keeps running", err)
		}
		return err
	}
	if zero {
		oldPod := compose.PodName(r.ID, env, current)
		n := 0
		if m.edge != nil {
			if n, err = m.edge.Retarget(oldPod, newPod); err != nil {
				return fmt.Errorf("switching endpoints: %w", err)
			}
		}
		m.logf(d.ID, "Switched %d endpoint(s) from %s to %s; stopping the old version.\n", n, oldPod, newPod)
		// Requests in flight get a moment before the old version goes.
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
		}
		if err := m.pm.Delete(oldPod); err != nil {
			m.logf(d.ID, "! could not remove %s: %v\n", oldPod, err)
		}
	}
	m.preview(ctx, d, r, res)
	m.live(d, res.Stack.Services)
	return nil
}

// waitRunning waits until every pod runs its newest spec and is healthy.
func (m *Module) waitRunning(ctx context.Context, d *Deploy, services map[string]string) error {
	deadline := time.Now().Add(15 * time.Minute)
	start := time.Now()
	base := map[string]int{} // restarts seen when the wait began
	for {
		pending := []string{}
		for _, name := range sortedKeys(services) {
			p, ok := m.pm.Get(services[name])
			if !ok {
				return fmt.Errorf("pod %s disappeared", services[name])
			}
			if p.Desired == pods.DesiredStopped {
				continue
			}
			if r0, ok := base[name]; !ok {
				base[name] = p.Status.Restarts
			} else if p.Status.Restarts-r0 >= 3 {
				return fmt.Errorf("%s keeps crashing (restarted %d times); its logs show why: cloudify logs %s", name, p.Status.Restarts-r0, p.Name)
			}
			if p.Status.Phase == pods.PhaseFailed && p.Status.UpdatedAt.After(start) {
				return fmt.Errorf("%s failed to start: %s", name, p.Status.Message)
			}
			up := p.Status.Phase == pods.PhaseRunning && p.Status.ObservedGeneration == p.Generation &&
				(p.HealthCheck == nil || (p.Health != nil && p.Health.Status == pods.HealthHealthy))
			if !up {
				pending = append(pending, name)
			}
		}
		if len(pending) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("not running and healthy after 15 minutes: %s", strings.Join(pending, ", "))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
}

// live records a deploy as running.
func (m *Module) live(d *Deploy, services map[string]string) {
	names := make([]string, 0, len(services))
	for _, k := range sortedKeys(services) {
		names = append(names, services[k])
	}
	m.logf(d.ID, "✓ Live: %s\n", strings.Join(names, ", "))
	m.finish(*d, StateLive, "")
	if repo, ok, _ := m.repos.Get(d.Repo); ok {
		go m.reportStatus(repo, *d, "success", "Live")
		if d.PR > 0 && d.URL != "" {
			go m.commentPreview(repo, *d)
		}
	}
	m.supersede(d.Repo, d.ID)
	m.c.RaiseAlert(core.Alert{Kind: "deploy.ok", Key: "deploy:" + d.Repo, Resolved: true, Resource: "pod:" + d.Repo,
		Title: "Deploys of " + d.Repo + " work again", Link: "/repos/" + d.Repo})
}

// supersede marks a repo's older live deploys as replaced.
func (m *Module) supersede(repo, live string) {
	all, _ := m.deploys.FindBy("repo", repo)
	for _, o := range all {
		if o.ID != live && o.State == StateLive {
			_, _ = m.deploys.PatchLive(o.ID, map[string]any{"state": StateSuperseded})
		}
	}
}
