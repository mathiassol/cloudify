package backup

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/recovery"
)

func podRes(r *http.Request) string { return "pod:" + chi.URLParam(r, "id") }

func (m *Module) Routes(r chi.Router) {
	r.Route("/backups", func(r chi.Router) {
		r.Use(authz.Authenticated, authz.Require(ActManage, authz.Any))
		r.Get("/", api.Handler(m.handleOverview))
		r.Post("/destinations", api.Handler(m.handleCreateDest))
		r.Patch("/destinations/{dest}", api.Handler(m.handleUpdateDest))
		r.Delete("/destinations/{dest}", api.Handler(m.handleDeleteDest))
		r.Post("/destinations/{dest}/check", api.Handler(m.handleCheckDest))
		r.Post("/destinations/{dest}/recovery-key", api.Handler(m.handleRecoveryKey))
		r.Post("/destinations/{dest}/cluster-state", api.Handler(m.handleClusterState))
		r.Get("/destinations/{dest}/snapshots", api.Handler(m.handleDestSnapshots))
		r.Post("/restore", api.Handler(m.handleRestoreAny))
		r.Get("/runs/{run}", api.Handler(m.handleRun))
	})
	r.Route("/pods/{id}/backup", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.With(authz.Require(pods.ActView, podRes)).Get("/", api.Handler(m.handlePod))
		r.With(authz.Require(pods.ActView, podRes)).Get("/snapshots", api.Handler(m.handlePodSnapshots))
		r.With(authz.Require(pods.ActManage, podRes)).Put("/", api.Handler(m.handleSetPlan))
		r.With(authz.Require(pods.ActManage, podRes)).Delete("/", api.Handler(m.handleDeletePlan))
		r.With(authz.Require(pods.ActManage, podRes)).Post("/run", api.Handler(m.handleRunNow))
		r.With(authz.Require(pods.ActManage, podRes)).Post("/verify", api.Handler(m.handleVerifyNow))
		r.With(authz.Require(pods.ActManage, podRes)).Post("/restore", api.Handler(m.handleRestorePod))
	})
}

// DestinationView hides credentials.
type DestinationView struct {
	Destination
	Location string `json:"location"`
	Pods     int    `json:"pods"` // plans that use it
}

func (m *Module) view(d Destination) DestinationView {
	v := DestinationView{Destination: d, Location: location(d)}
	v.Secret = ""
	plans, _ := m.plans.List()
	for _, p := range plans {
		if p.Destination == d.ID {
			v.Pods++
		}
	}
	return v
}

// PlanView is a plan with its latest outcome.
type PlanView struct {
	Plan
	PodExists  bool   `json:"podExists"`
	Node       string `json:"node,omitempty"`
	App        string `json:"app,omitempty"`
	LastRun    *Run   `json:"lastRun,omitempty"`
	LastOK     *Run   `json:"lastOk,omitempty"`
	LastVerify *Run   `json:"lastVerify,omitempty"`
	NextAt     string `json:"nextAt,omitempty"`
}

func (m *Module) planView(pl Plan) PlanView {
	v := PlanView{Plan: pl}
	if p, ok := m.pods.Get(pl.Pod); ok {
		v.PodExists, v.Node = true, p.Node
		if pl.Dumps != "off" {
			if k := detect(p); k != nil {
				v.App = k.Name
			}
		}
	}
	if r, ok := m.lastRun(pl.Pod, "backup", false); ok {
		v.LastRun = &r
	}
	if r, ok := m.lastRun(pl.Pod, "backup", true); ok {
		v.LastOK = &r
	}
	if r, ok := m.lastRun(pl.Pod, "verify", false); ok {
		v.LastVerify = &r
	}
	if pl.Enabled {
		var last time.Time
		if v.LastRun != nil {
			last = v.LastRun.StartedAt
		}
		v.NextAt = nextRun(pl, last, m.Now()).Format(time.RFC3339)
	}
	return v
}

// nextRun estimates when the scheduler starts the next backup.
func nextRun(pl Plan, last, now time.Time) time.Time {
	t := now.UTC().Truncate(time.Minute)
	for i := 0; i < 8*24*60; i += 5 {
		c := t.Add(time.Duration(i) * time.Minute)
		if due(pl, last, c) {
			return c
		}
	}
	return t
}

func (m *Module) handleOverview(w http.ResponseWriter, r *http.Request) error {
	dl, _ := m.dests.List()
	sort.Slice(dl, func(i, j int) bool { return dl[i].CreatedAt.Before(dl[j].CreatedAt) })
	dests := make([]DestinationView, 0, len(dl))
	for _, d := range dl {
		dests = append(dests, m.view(d))
	}
	pl, _ := m.plans.List()
	sort.Slice(pl, func(i, j int) bool { return pl[i].Pod < pl[j].Pod })
	plans := make([]PlanView, 0, len(pl))
	for _, p := range pl {
		plans = append(plans, m.planView(p))
	}
	rl, _ := m.runs.List()
	sort.Slice(rl, func(i, j int) bool { return rl[i].StartedAt.After(rl[j].StartedAt) })
	if len(rl) > 100 {
		rl = rl[:100]
	}
	api.OK(w, map[string]any{"destinations": dests, "plans": plans, "runs": rl})
	return nil
}

// DestinationInput creates or changes a destination.
type DestinationInput struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	Endpoint  string `json:"endpoint,omitempty"`
	Bucket    string `json:"bucket,omitempty"`
	Region    string `json:"region,omitempty"`
	AccessKey string `json:"accessKey,omitempty"`
	SecretKey string `json:"secretKey,omitempty"`
	Host      string `json:"host,omitempty"`
	Port      int    `json:"port,omitempty"`
	User      string `json:"user,omitempty"`
	Path      string `json:"path,omitempty"`
	// Password is the recovery key of an existing repository (to reconnect
	// to backups made before, e.g. by a cluster that was lost).
	Password string `json:"password,omitempty"`
	// ClusterState stores the daily cluster recovery file here (default on).
	ClusterState *bool `json:"clusterState,omitempty"`
}

func (in *DestinationInput) validate() error {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 60 {
		return api.BadRequest("name is required (at most 60 characters)")
	}
	switch in.Type {
	case TypeS3:
		if in.Bucket == "" || in.AccessKey == "" || in.SecretKey == "" {
			return api.BadRequest("an S3 destination needs a bucket, an access key and a secret key")
		}
		if err := validEndpoint(in.Endpoint); err != nil {
			return api.BadRequest("%s", err.Error())
		}
		if strings.ContainsAny(in.Bucket, "/ ") {
			return api.BadRequest("bucket is a name, without slashes (put folders in path)")
		}
	case TypeSFTP:
		if in.Host == "" || in.User == "" {
			return api.BadRequest("an SFTP destination needs a host and a user")
		}
		if strings.ContainsAny(in.Host+in.User, " @:/;'\"`$\\") {
			return api.BadRequest("host and user may not contain spaces, quotes or @ : / characters")
		}
		if in.Port < 0 || in.Port > 65535 {
			return api.BadRequest("invalid port")
		}
		if in.Path == "" {
			in.Path = "cloudify-backups"
		}
	case TypeLocal:
		// Server paths are Linux paths, whatever the API client runs on.
		if !strings.HasPrefix(in.Path, "/") || path.Clean(in.Path) == "/" {
			return api.BadRequest("a local destination needs an absolute folder, e.g. /mnt/backups/cloudify")
		}
		in.Path = path.Clean(in.Path)
	default:
		return api.BadRequest(`type must be "s3", "sftp" or "local"`)
	}
	if strings.ContainsAny(in.Path, "\n\r\x00") {
		return api.BadRequest("invalid path")
	}
	return nil
}

func (m *Module) handleCreateDest(w http.ResponseWriter, r *http.Request) error {
	var in DestinationInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if err := in.validate(); err != nil {
		return err
	}
	// The daily cluster recovery file (cluster keys included) is sealed with
	// the destination's recovery key, so only an owner may send it somewhere
	// (the default), or choose a key someone already knows.
	if in.ClusterState == nil || *in.ClusterState {
		if err := recovery.OwnerOnly(r, "store the cluster recovery file at a destination (turn cluster state off to add it without)"); err != nil {
			return err
		}
	}
	if in.Password != "" {
		if err := recovery.OwnerOnly(r, "connect a destination with an existing recovery key"); err != nil {
			return err
		}
	}
	d := Destination{ID: ids.New(), Name: in.Name, Type: in.Type, Endpoint: strings.TrimSuffix(in.Endpoint, "/"), Bucket: in.Bucket,
		Region: in.Region, Host: in.Host, Port: in.Port, User: in.User, Path: in.Path,
		CreatedAt: m.Now().UTC(), CreatedBy: authz.From(r.Context()).UserID, ClusterState: in.ClusterState}
	sec := destSecret{AccessKey: in.AccessKey, SecretKey: in.SecretKey, Password: in.Password}
	if sec.Password == "" {
		sec.Password = newPassword()
	}
	if d.Type == TypeSFTP {
		priv, pub, err := newSSHKey("cloudify-backup")
		if err != nil {
			return err
		}
		sec.PrivateKey, d.PublicKey = priv, pub
	}
	if err := m.seal(&d, sec); err != nil {
		return err
	}
	_, err := m.connect(r.Context(), d)
	d.Status.CheckedAt = m.Now().UTC()
	if err != nil {
		if d.Type != TypeSFTP {
			return api.E(http.StatusBadRequest, "destination_failed", "%s", err.Error())
		}
		// SFTP: save it so the key can be installed, then check again.
		d.Status.Error = err.Error()
	} else {
		d.Ready = true
	}
	if err := m.dests.Put(d.ID, d); err != nil {
		return err
	}
	m.c.Audit(r, "backup.destination.create", d.ID, map[string]any{"name": d.Name, "type": d.Type})
	api.JSON(w, http.StatusCreated, map[string]any{"destination": m.view(d), "ready": d.Ready, "error": d.Status.Error})
	return nil
}

func (m *Module) handleUpdateDest(w http.ResponseWriter, r *http.Request) error {
	d, ok, _ := m.dests.Get(chi.URLParam(r, "dest"))
	if !ok {
		return api.ErrNotFound
	}
	var in struct {
		Name         *string `json:"name"`
		AccessKey    string  `json:"accessKey"`
		SecretKey    string  `json:"secretKey"`
		ClusterState *bool   `json:"clusterState"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if n == "" || len(n) > 60 {
			return api.BadRequest("name is required (at most 60 characters)")
		}
		d.Name = n
	}
	if in.ClusterState != nil {
		if *in.ClusterState && !d.ClusterStateOn() {
			if err := recovery.OwnerOnly(r, "store the cluster recovery file at a destination"); err != nil {
				return err
			}
		}
		d.ClusterState = in.ClusterState
	}
	if in.AccessKey != "" || in.SecretKey != "" {
		if d.Type != TypeS3 || in.AccessKey == "" || in.SecretKey == "" {
			return api.BadRequest("new S3 credentials need both an access key and a secret key")
		}
		sec, err := m.secret(d)
		if err != nil {
			return err
		}
		sec.AccessKey, sec.SecretKey = in.AccessKey, in.SecretKey
		if err := m.seal(&d, sec); err != nil {
			return err
		}
		if _, err := m.connect(r.Context(), d); err != nil {
			return api.E(http.StatusBadRequest, "destination_failed", "%s", err.Error())
		}
	}
	if err := m.dests.Put(d.ID, d); err != nil {
		return err
	}
	api.OK(w, map[string]any{"destination": m.view(d)})
	return nil
}

func (m *Module) handleDeleteDest(w http.ResponseWriter, r *http.Request) error {
	d, ok, _ := m.dests.Get(chi.URLParam(r, "dest"))
	if !ok {
		return api.ErrNotFound
	}
	if v := m.view(d); v.Pods > 0 && r.URL.Query().Get("force") != "true" {
		return api.E(http.StatusConflict, "in_use", "pods back up to this destination; change their plans first")
	}
	plans, _ := m.plans.List()
	for _, p := range plans {
		if p.Destination == d.ID {
			_ = m.plans.Delete(p.Pod)
		}
	}
	if err := m.dests.Delete(d.ID); err != nil {
		return err
	}
	m.c.Audit(r, "backup.destination.delete", d.ID, map[string]any{"name": d.Name})
	api.OK(w, map[string]any{"ok": true, "note": "The backups themselves stay at the destination."})
	return nil
}

func (m *Module) handleCheckDest(w http.ResponseWriter, r *http.Request) error {
	d, ok, _ := m.dests.Get(chi.URLParam(r, "dest"))
	if !ok {
		return api.ErrNotFound
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	repo, err := m.connect(ctx, d)
	st := d.Status
	st.CheckedAt, st.Error = m.Now().UTC(), ""
	if err == nil {
		err = repo.check(ctx, "")
		if size, serr := repo.stats(ctx); serr == nil {
			st.Size = size
		}
	}
	if err != nil {
		st.Error = err.Error()
	}
	patch := map[string]any{"status": st}
	if err == nil {
		patch["ready"] = true
		d.Ready = true
	}
	_ = m.dests.Patch(d.ID, patch)
	d.Status = st
	api.OK(w, map[string]any{"destination": m.view(d), "ok": err == nil, "error": st.Error})
	return nil
}

// handleClusterState stores the cluster recovery file at a destination now.
func (m *Module) handleClusterState(w http.ResponseWriter, r *http.Request) error {
	d, ok, _ := m.dests.Get(chi.URLParam(r, "dest"))
	if !ok {
		return api.ErrNotFound
	}
	if err := recovery.OwnerOnly(r, "store the cluster recovery file"); err != nil {
		return err
	}
	if !d.ClusterStateOn() {
		return api.BadRequest("cluster state is off for %s", d.Name)
	}
	if !d.Ready {
		return api.BadRequest("%s is not connected yet", d.Name)
	}
	m.storeClusterState(r.Context(), d)
	d, _, _ = m.dests.Get(d.ID)
	if d.Status.ClusterStateError != "" {
		return api.E(http.StatusBadGateway, "cluster_state_failed", "%s", d.Status.ClusterStateError)
	}
	api.OK(w, map[string]any{"destination": m.view(d)})
	return nil
}

func (m *Module) handleRecoveryKey(w http.ResponseWriter, r *http.Request) error {
	d, ok, _ := m.dests.Get(chi.URLParam(r, "dest"))
	if !ok {
		return api.ErrNotFound
	}
	// The key decrypts the cluster recovery files stored there (or stored
	// there later, once cluster state is turned on).
	if err := recovery.OwnerOnly(r, "reveal a recovery key"); err != nil {
		return err
	}
	sec, err := m.secret(d)
	if err != nil {
		return err
	}
	m.c.Audit(r, "backup.recovery_key.reveal", d.ID, map[string]any{"name": d.Name})
	api.OK(w, map[string]any{
		"recoveryKey": sec.Password,
		"repository":  location(d),
		"note": "Keep this key somewhere safe outside Cloudify. With it you can reconnect a new cluster to these backups " +
			"(add the destination again and enter the key), or read them with restic directly: " +
			"RESTIC_REPOSITORY=" + location(d) + " RESTIC_PASSWORD=<key> restic snapshots",
	})
	return nil
}

func (m *Module) handleDestSnapshots(w http.ResponseWriter, r *http.Request) error {
	d, ok, _ := m.dests.Get(chi.URLParam(r, "dest"))
	if !ok {
		return api.ErrNotFound
	}
	var tags []string
	if pod := r.URL.Query().Get("pod"); pod != "" {
		tags = []string{podTag(pod)}
	}
	return m.listSnapshots(w, r, d, tags)
}

// SnapshotView is a backup as the console shows it.
type SnapshotView struct {
	Snapshot
	Pod string `json:"pod"`
}

func (m *Module) listSnapshots(w http.ResponseWriter, r *http.Request, d Destination, tags []string) error {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	repo, err := m.repoFor(ctx, d)
	if err != nil {
		return err
	}
	snaps, err := repo.snapshots(ctx, host, tags)
	if err != nil {
		return api.E(http.StatusBadGateway, "destination_failed", "%s", explain(d, err).Error())
	}
	out := make([]SnapshotView, 0, len(snaps))
	for _, s := range snaps {
		v := SnapshotView{Snapshot: s}
		for _, t := range s.Tags {
			if strings.HasPrefix(t, "pod:") {
				v.Pod = strings.TrimPrefix(t, "pod:")
			}
		}
		if v.Pod == "" {
			continue // cluster recovery files, not pod backups
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	api.OK(w, map[string]any{"snapshots": out, "destination": d.ID})
	return nil
}

func (m *Module) handleRun(w http.ResponseWriter, r *http.Request) error {
	run, ok, _ := m.runs.Get(chi.URLParam(r, "run"))
	if !ok {
		return api.ErrNotFound
	}
	api.OK(w, map[string]any{"run": run})
	return nil
}

// ---- per pod ----

func (m *Module) handlePod(w http.ResponseWriter, r *http.Request) error {
	pod := chi.URLParam(r, "id")
	out := map[string]any{"runs": nonNil(m.podRuns(pod))}
	if len(out["runs"].([]Run)) > 30 {
		out["runs"] = out["runs"].([]Run)[:30]
	}
	if pl, ok := m.PlanFor(pod); ok {
		out["plan"] = m.planView(pl)
	}
	if p, ok := m.pods.Get(pod); ok {
		if k := detect(p); k != nil {
			app := map[string]any{"name": k.Name, "dump": k.Dump != ""}
			if k.Dump != "" {
				app["excluded"] = k.dataVolumes(p)
			}
			app["pointInTime"] = pitrEngine(p) != ""
			out["app"] = app
		}
	}
	if st, ok, _ := m.pitrStates().Get(pod); ok {
		// Restorable from when logging became active (and a backup exists
		// since) up to the last shipped change log.
		out["pointInTime"] = st
	}
	dl, _ := m.dests.List()
	type opt struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Type  string `json:"type"`
		Ready bool   `json:"ready"`
	}
	opts := []opt{}
	for _, d := range dl {
		opts = append(opts, opt{d.ID, d.Name, d.Type, d.Ready})
	}
	out["destinations"] = opts
	api.OK(w, out)
	return nil
}

func nonNil(l []Run) []Run {
	if l == nil {
		return []Run{}
	}
	return l
}

func (m *Module) handleSetPlan(w http.ResponseWriter, r *http.Request) error {
	pod := chi.URLParam(r, "id")
	if _, ok := m.pods.Get(pod); !ok {
		return api.ErrNotFound
	}
	var pl Plan
	if err := api.Decode(r, &pl); err != nil {
		return err
	}
	pl.Pod = pod
	d, ok, _ := m.dests.Get(pl.Destination)
	if !ok {
		return api.BadRequest("choose a backup destination (Settings → Backups)")
	}
	if !d.Ready {
		return api.BadRequest("destination %s is not connected yet; check it first", d.Name)
	}
	if err := normalizePlan(&pl); err != nil {
		return api.BadRequest("%s", err.Error())
	}
	if pl.PointInTime {
		p, _ := m.pods.Get(pod)
		if pitrEngine(p) == "" {
			return api.BadRequest("point-in-time restore works for PostgreSQL, MySQL and MariaDB images")
		}
		if pl.Dumps == "off" {
			return api.BadRequest("point-in-time restore needs database dumps on")
		}
	}
	if pl.WindowDays < 0 || pl.WindowDays > 35 {
		return api.BadRequest("keep the change log 1 to 35 days")
	}
	pl.UpdatedAt, pl.UpdatedBy = m.Now().UTC(), authz.From(r.Context()).UserID
	if err := m.plans.Put(pod, pl); err != nil {
		return err
	}
	m.c.Audit(r, "backup.plan.set", "pod:"+pod, map[string]any{"destination": d.Name, "enabled": pl.Enabled, "everyHours": pl.EveryHours})
	api.OK(w, map[string]any{"plan": m.planView(pl)})
	return nil
}

func (m *Module) handleDeletePlan(w http.ResponseWriter, r *http.Request) error {
	pod := chi.URLParam(r, "id")
	if _, ok := m.PlanFor(pod); !ok {
		return api.ErrNotFound
	}
	if err := m.plans.Delete(pod); err != nil {
		return err
	}
	m.c.Audit(r, "backup.plan.delete", "pod:"+pod, nil)
	api.OK(w, map[string]any{"ok": true, "note": "Existing backups stay at the destination."})
	return nil
}

func (m *Module) forward(w http.ResponseWriter, r *http.Request, node string, body any) bool {
	if node == "" || node == m.c.NodeID {
		return false
	}
	if m.cluster == nil {
		api.Error(w, http.StatusServiceUnavailable, "node_unreachable", "that server is unreachable")
		return true
	}
	if body != nil {
		b, _ := json.Marshal(body)
		r.Body = io.NopCloser(strings.NewReader(string(b)))
		r.ContentLength = int64(len(b))
	}
	m.cluster.Forward(w, r, node)
	return true
}

func (m *Module) handleRunNow(w http.ResponseWriter, r *http.Request) error {
	pod := chi.URLParam(r, "id")
	p, ok := m.pods.Get(pod)
	if !ok {
		return api.ErrNotFound
	}
	if m.forward(w, r, p.Node, nil) {
		return nil
	}
	run, err := m.StartBackup(pod, "manual", authz.From(r.Context()).UserID)
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusAccepted, map[string]any{"run": run})
	return nil
}

func (m *Module) handleVerifyNow(w http.ResponseWriter, r *http.Request) error {
	pod := chi.URLParam(r, "id")
	p, ok := m.pods.Get(pod)
	if !ok {
		return api.ErrNotFound
	}
	if m.forward(w, r, p.Node, nil) {
		return nil
	}
	run, err := m.StartVerify(pod, "manual", authz.From(r.Context()).UserID)
	if err != nil {
		return err
	}
	api.JSON(w, http.StatusAccepted, map[string]any{"run": run})
	return nil
}

func (m *Module) handlePodSnapshots(w http.ResponseWriter, r *http.Request) error {
	pod := chi.URLParam(r, "id")
	destID := r.URL.Query().Get("destination")
	if destID == "" {
		pl, ok := m.PlanFor(pod)
		if !ok {
			api.OK(w, map[string]any{"snapshots": []SnapshotView{}})
			return nil
		}
		destID = pl.Destination
	}
	d, ok, _ := m.dests.Get(destID)
	if !ok {
		return api.ErrNotFound
	}
	return m.listSnapshots(w, r, d, []string{podTag(pod)})
}

// resolveNode turns a server name or id into an id. Empty picks the backed-up
// pod's server when it is online; for a pod that is gone, the server that
// last backed it up to this destination (the only one that can reach a
// local-folder backup); otherwise this server.
func (m *Module) resolveNode(name, pod, dest string) (string, error) {
	if name == "" {
		up := func(id string) bool { return id != "" && (id == m.c.NodeID || m.nodes.IsOnline(id)) }
		if p, ok := m.pods.Get(pod); ok && up(p.Node) {
			return p.Node, nil
		}
		for _, r := range m.podRuns(pod) {
			if r.Kind == "backup" && r.Status == RunOK && r.Destination == dest && up(r.Node) {
				return r.Node, nil
			}
		}
		return m.c.NodeID, nil
	}
	for _, n := range m.nodes.List() {
		if n.ID == name || strings.EqualFold(n.Name, name) {
			if n.ID != m.c.NodeID && !m.nodes.IsOnline(n.ID) {
				return "", api.E(http.StatusConflict, "node_offline", "%s is offline", n.Name)
			}
			return n.ID, nil
		}
	}
	return "", api.BadRequest("no server %s", name)
}

func (m *Module) handleRestorePod(w http.ResponseWriter, r *http.Request) error {
	var in RestoreInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	in.Pod = chi.URLParam(r, "id")
	if in.Destination == "" {
		pl, ok := m.PlanFor(in.Pod)
		if !ok {
			return api.BadRequest("choose the destination to restore from")
		}
		in.Destination = pl.Destination
	}
	if in.As != "" && !authz.From(r.Context()).Can(pods.ActManage, "pod:"+in.As) {
		return api.ErrForbidden
	}
	return m.doRestore(w, r, in)
}

func (m *Module) handleRestoreAny(w http.ResponseWriter, r *http.Request) error {
	var in RestoreInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if in.Pod == "" || in.Destination == "" {
		return api.BadRequest("pod and destination are required")
	}
	return m.doRestore(w, r, in)
}

func (m *Module) doRestore(w http.ResponseWriter, r *http.Request, in RestoreInput) error {
	if _, ok, _ := m.dests.Get(in.Destination); !ok {
		return api.BadRequest("no such destination")
	}
	if !api.ValidName(in.Pod) {
		return api.BadRequest("invalid pod name")
	}
	in.As = strings.ToLower(strings.TrimSpace(in.As))
	if in.As == in.Pod {
		in.As = ""
	}
	if in.As != "" {
		if !api.ValidName(in.As) {
			return api.BadRequest("the new pod name must be a DNS label: lowercase letters, digits and '-'")
		}
		if _, exists := m.pods.Get(in.As); exists {
			return api.E(http.StatusConflict, "exists", "a pod named %s already exists", in.As)
		}
	}
	// By default a restore runs where the backed-up pod lives, also when it
	// becomes a new pod.
	node, err := m.resolveNode(in.Node, in.Pod, in.Destination)
	if err != nil {
		return err
	}
	in.Node = node
	if m.forward(w, r, node, in) {
		return nil
	}
	run, err := m.StartRestore(in, authz.From(r.Context()).UserID)
	if err != nil {
		return err
	}
	m.c.Audit(r, "backup.restore", "pod:"+run.Target, map[string]any{"from": in.Pod, "snapshot": in.Snapshot, "node": node})
	api.JSON(w, http.StatusAccepted, map[string]any{"run": run})
	return nil
}
