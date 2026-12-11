// Package backup sends encrypted, deduplicated, incremental backups of pods
// to off-site destinations (S3-compatible storage, SFTP, a local folder) on
// a schedule, takes consistent database dumps, restores onto any server or
// into a new pod, and verifies that restores work.
package backup

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/mathiassol/cloudify/internal/cluster"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/fsutil"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/secrets"
	"github.com/mathiassol/cloudify/internal/store"
)

// ActManage manages destinations. Anything that exposes the cluster keys
// (cluster state at a destination, recovery keys) also needs an owner.
const ActManage = "settings.manage"

// Destination types.
const (
	TypeS3    = "s3"
	TypeSFTP  = "sftp"
	TypeLocal = "local"
)

// Destination is where backups go (replicated). Credentials and the
// repository password are sealed with the cluster key.
type Destination struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	Endpoint string `json:"endpoint,omitempty"` // s3: https://s3.eu-central-1.amazonaws.com
	Bucket   string `json:"bucket,omitempty"`
	Region   string `json:"region,omitempty"`
	Host     string `json:"host,omitempty"` // sftp
	Port     int    `json:"port,omitempty"`
	User     string `json:"user,omitempty"`
	Path     string `json:"path,omitempty"` // s3 prefix, sftp folder, local folder
	// PublicKey is the SSH key Cloudify made for an SFTP destination; it must
	// be added to the SFTP account's authorized keys.
	PublicKey string `json:"publicKey,omitempty"`
	Secret    string `json:"secret,omitempty"`
	Ready     bool   `json:"ready"` // the repository was opened at least once
	// ClusterState stores a daily recovery file of the cluster here
	// (encrypted with this destination's recovery key). Default on.
	ClusterState *bool             `json:"clusterState,omitempty"`
	Status       DestinationStatus `json:"status"`
	CreatedAt    time.Time         `json:"createdAt"`
	CreatedBy    string            `json:"createdBy,omitempty"`
}

// DestinationStatus is updated by connection tests and weekly maintenance.
type DestinationStatus struct {
	CheckedAt    time.Time `json:"checkedAt,omitempty"`
	Error        string    `json:"error,omitempty"`
	Size         int64     `json:"size,omitempty"` // stored bytes, after dedup and compression
	MaintainedAt time.Time `json:"maintainedAt,omitempty"`
	// The daily copy of the cluster recovery file.
	ClusterStateAt    time.Time `json:"clusterStateAt,omitempty"`
	ClusterStateError string    `json:"clusterStateError,omitempty"`
}

type destSecret struct {
	AccessKey  string `json:"accessKey,omitempty"`
	SecretKey  string `json:"secretKey,omitempty"`
	PrivateKey string `json:"privateKey,omitempty"`
	Password   string `json:"password"` // repository password (the recovery key)
}

// Plan is a pod's backup plan (replicated, id = pod name).
type Plan struct {
	Pod         string    `json:"pod"`
	Destination string    `json:"destination"`
	Enabled     bool      `json:"enabled"`
	EveryHours  int       `json:"everyHours"` // 1-24, or 168 (weekly)
	Hour        int       `json:"hour"`       // UTC hour for daily and weekly backups
	Retention   Retention `json:"retention"`
	// Mode "live" backs up while the pod runs; "stop" stops it for the
	// duration (consistent files for apps without a known hook).
	Mode string `json:"mode"`
	// Dumps "auto" takes database dumps for known images; "off" backs up
	// files only.
	Dumps    string `json:"dumps"`
	PreHook  string `json:"preHook,omitempty"`
	PostHook string `json:"postHook,omitempty"`
	Verify   bool   `json:"verify"` // weekly test restore
	// PointInTime ships the database's change log between backups so a
	// restore can stop at any moment (PostgreSQL, MySQL, MariaDB).
	PointInTime bool `json:"pointInTime,omitempty"`
	// WindowDays is how far back the change log is kept (default 7).
	WindowDays int       `json:"windowDays,omitempty"`
	UpdatedAt  time.Time `json:"updatedAt"`
	UpdatedBy  string    `json:"updatedBy,omitempty"`
}

// Run is one backup, restore or verification (replicated).
type Run struct {
	ID          string    `json:"id"`
	Kind        string    `json:"kind"` // backup | restore | verify
	Pod         string    `json:"pod"`
	Node        string    `json:"node"`
	Destination string    `json:"destination"`
	Trigger     string    `json:"trigger"` // schedule | manual
	Status      string    `json:"status"`  // running | ok | failed
	Message     string    `json:"message,omitempty"`
	Error       string    `json:"error,omitempty"`
	StartedAt   time.Time `json:"startedAt"`
	FinishedAt  time.Time `json:"finishedAt,omitempty"`
	Snapshot    string    `json:"snapshot,omitempty"`
	Files       int       `json:"files,omitempty"`
	Bytes       int64     `json:"bytes,omitempty"`
	Added       int64     `json:"added,omitempty"`
	App         string    `json:"app,omitempty"`    // "PostgreSQL dump"
	Target      string    `json:"target,omitempty"` // restore: the pod restored into
	By          string    `json:"by,omitempty"`
	// StoppedPod records that the pod was stopped for the backup, so it is
	// started again if the server restarts mid-backup.
	StoppedPod bool `json:"stoppedPod,omitempty"`
}

const (
	RunRunning = "running"
	RunOK      = "ok"
	RunFailed  = "failed"
)

// host is the restic host name for all Cloudify snapshots; the pod is a tag.
const host = "cloudify"

func podTag(pod string) string { return "pod:" + pod }

// Module implements core.Module.
type Module struct {
	c       *core.Core
	log     *slog.Logger
	pods    *pods.Module
	nodes   *nodes.Module
	cluster *cluster.Module
	dests   store.Collection[Destination]
	plans   store.Collection[Plan]
	runs    store.Collection[Run]
	secrets store.Collection[secrets.Secret] // this server's pod secrets
	dir     string                           // <data>/backup
	podDir  string
	locks   sync.Map // pod -> *sync.Mutex
	runCtx  context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup

	// Now is the clock (tests).
	Now func() time.Time
}

// New returns the module.
func New() *Module { return &Module{Now: time.Now} }

func (m *Module) Name() string { return "backup" }

func (m *Module) Init(c *core.Core) error {
	m.c, m.log = c, c.Log.With("module", "backup")
	m.pods, _ = c.Module("pods").(*pods.Module)
	m.nodes, _ = c.Module("nodes").(*nodes.Module)
	m.cluster, _ = c.Module("cluster").(*cluster.Module)
	if m.pods == nil || m.nodes == nil {
		return errors.New("backup: pods and nodes modules required")
	}
	m.dests = store.NewCollection[Destination](c.Store, "backup_destinations")
	m.plans = store.NewCollection[Plan](c.Store, "backup_plans")
	m.runs = store.NewCollection[Run](c.Store, "backup_runs")
	m.secrets = store.NewCollection[secrets.Secret](c.Store, "local.secrets")
	m.dir = c.Cfg.DataPath("backup")
	m.podDir = c.Cfg.DataPath("pods")
	return nil
}

func (m *Module) Start(ctx context.Context) error {
	ctx, m.cancel = context.WithCancel(ctx)
	m.runCtx = ctx
	_ = os.MkdirAll(m.dir, 0o700)
	m.recoverInterrupted()
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.loop(ctx)
	}()
	return nil
}

func (m *Module) Stop(context.Context) error {
	if m.cancel != nil {
		m.cancel()
	}
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
	}
	return nil
}

// ctx is the module's lifetime context for background runs.
func (m *Module) ctx() context.Context {
	if m.runCtx == nil {
		return context.Background()
	}
	return m.runCtx
}

func (m *Module) lock(pod string) *sync.Mutex {
	v, _ := m.locks.LoadOrStore(pod, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// recoverInterrupted marks runs this server was doing when it stopped as
// failed, and starts pods a "stop" backup had stopped.
func (m *Module) recoverInterrupted() {
	l, _ := m.runs.FindBy("node", m.c.NodeID)
	for _, r := range l {
		if r.Status != RunRunning {
			continue
		}
		if r.StoppedPod {
			_ = m.pods.SetDesired(r.Pod, pods.DesiredRunning)
		}
		_ = m.runs.Patch(r.ID, map[string]any{"status": RunFailed, "error": "interrupted: the server restarted during the " + r.Kind, "finishedAt": m.Now().UTC()})
	}
}

// ---- destinations ----

func (m *Module) secret(d Destination) (destSecret, error) {
	var s destSecret
	if d.Secret == "" {
		return s, errors.New("destination has no credentials")
	}
	raw, err := m.c.Keys.Open(d.Secret, []byte("backup:"+d.ID))
	if err != nil {
		return s, fmt.Errorf("cannot open the destination's credentials: %w", err)
	}
	return s, json.Unmarshal(raw, &s)
}

func (m *Module) seal(d *Destination, s destSecret) error {
	b, _ := json.Marshal(s)
	sealed, err := m.c.Keys.Seal(b, []byte("backup:"+d.ID))
	if err != nil {
		return err
	}
	d.Secret = sealed
	return nil
}

// location is the restic repository URL of a destination.
func location(d Destination) string {
	switch d.Type {
	case TypeS3:
		ep := strings.TrimSuffix(d.Endpoint, "/")
		if ep == "" {
			ep = "https://s3.amazonaws.com"
		}
		if !strings.Contains(ep, "://") {
			ep = "https://" + ep
		}
		loc := "s3:" + ep + "/" + d.Bucket
		if p := strings.Trim(d.Path, "/"); p != "" {
			loc += "/" + p
		}
		return loc
	case TypeSFTP:
		return "sftp:" + d.User + "@" + d.Host + ":" + d.Path
	default:
		return d.Path
	}
}

// repoFor returns a restic repository handle for d.
func (m *Module) repoFor(ctx context.Context, d Destination) (*repo, error) {
	s, err := m.secret(d)
	if err != nil {
		return nil, err
	}
	bin, err := resticPath(ctx, m.c.Cfg.DataDir)
	if err != nil {
		return nil, err
	}
	r := &repo{bin: bin, location: location(d), cacheDir: filepath.Join(m.dir, "cache"), env: []string{"RESTIC_PASSWORD=" + s.Password}}
	switch d.Type {
	case TypeS3:
		r.env = append(r.env, "AWS_ACCESS_KEY_ID="+s.AccessKey, "AWS_SECRET_ACCESS_KEY="+s.SecretKey)
		if d.Region != "" {
			r.env = append(r.env, "AWS_DEFAULT_REGION="+d.Region)
		}
	case TypeSFTP:
		keyFile := filepath.Join(m.dir, "keys", d.ID)
		if err := os.MkdirAll(filepath.Dir(keyFile), 0o700); err != nil {
			return nil, err
		}
		if cur, err := os.ReadFile(keyFile); err != nil || string(cur) != s.PrivateKey {
			if err := fsutil.WriteFile(keyFile, []byte(s.PrivateKey), 0o600); err != nil {
				return nil, err
			}
		}
		port := d.Port
		if port == 0 {
			port = 22
		}
		known := filepath.Join(m.dir, "known_hosts")
		r.extra = []string{"-o", fmt.Sprintf("sftp.command=ssh -i %s -p %d -o IdentitiesOnly=yes -o BatchMode=yes -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=%s -o ServerAliveInterval=15 -o ConnectTimeout=20 %s@%s -s sftp",
			keyFile, port, known, d.User, d.Host)}
	}
	return r, nil
}

// connect opens d's repository, creating it if the location is empty (or,
// for local folders, on every server that writes to it).
func (m *Module) connect(ctx context.Context, d Destination) (*repo, error) {
	r, err := m.repoFor(ctx, d)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if d.Type == TypeLocal {
		if err := os.MkdirAll(d.Path, 0o700); err != nil {
			return nil, err
		}
	}
	if _, err := r.open(ctx, true); err != nil {
		return nil, explain(d, err)
	}
	return r, nil
}

// explain turns common connection failures into advice.
func explain(d Destination, err error) error {
	msg := err.Error()
	switch {
	case errors.Is(err, ErrWrongPassword):
		return errors.New("a backup repository already exists here with a different recovery key; enter its recovery key, or use another bucket or folder")
	case d.Type == TypeSFTP && (strings.Contains(msg, "Permission denied") || strings.Contains(msg, "publickey") ||
		strings.Contains(msg, "unable to start the sftp session")):
		return fmt.Errorf("could not log in to %s@%s over SSH: add Cloudify's public key to the account's authorized keys, and check the host, port and user", d.User, d.Host)
	case d.Type == TypeSFTP && strings.Contains(msg, "Host key verification failed"):
		return fmt.Errorf("the SSH host key of %s changed since Cloudify first connected; if that is expected, remove it from %s", d.Host, "known_hosts in Cloudify's backup folder")
	case strings.Contains(msg, "InvalidAccessKeyId") || strings.Contains(msg, "SignatureDoesNotMatch") || strings.Contains(msg, "Access Denied") || strings.Contains(msg, "AccessDenied"):
		return errors.New("the storage provider refused the access key; check the key, the secret and the key's permissions on this bucket")
	case strings.Contains(msg, "NoSuchBucket") || strings.Contains(msg, "bucket does not exist"):
		return fmt.Errorf("bucket %q does not exist and could not be created; create it at your provider first", d.Bucket)
	case strings.Contains(msg, "no such host") || strings.Contains(msg, "connection refused") || strings.Contains(msg, "i/o timeout"):
		return fmt.Errorf("cannot reach %s: %s", firstNonEmpty(d.Endpoint, d.Host), msg)
	}
	return err
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// newPassword returns a random repository password (the recovery key).
func newPassword() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// newSSHKey returns an OpenSSH private key and its authorized_keys line.
func newSSHKey(comment string) (string, string, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	blk, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return "", "", err
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(blk)), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))) + " " + comment, nil
}

// validEndpoint checks an S3 endpoint.
func validEndpoint(ep string) error {
	if ep == "" {
		return nil
	}
	if !strings.Contains(ep, "://") {
		ep = "https://" + ep
	}
	u, err := url.Parse(ep)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("endpoint must be a URL like https://s3.eu-central-1.amazonaws.com")
	}
	return nil
}

// ---- plans and runs ----

// PlanFor returns a pod's plan.
func (m *Module) PlanFor(pod string) (Plan, bool) {
	p, ok, _ := m.plans.Get(pod)
	return p, ok
}

// podRuns returns a pod's runs, newest first.
func (m *Module) podRuns(pod string) []Run {
	l, _ := m.runs.FindBy("pod", pod)
	sort.Slice(l, func(i, j int) bool { return l[i].StartedAt.After(l[j].StartedAt) })
	return l
}

func (m *Module) lastRun(pod, kind string, ok bool) (Run, bool) {
	for _, r := range m.podRuns(pod) {
		if r.Kind == kind && (!ok || r.Status == RunOK) {
			return r, true
		}
	}
	return Run{}, false
}

func normalizePlan(p *Plan) error {
	switch {
	case p.EveryHours == 0:
		p.EveryHours = 24
	case p.EveryHours == 168:
	case p.EveryHours < 1 || p.EveryHours > 24:
		return errors.New("everyHours must be 1 to 24, or 168 for weekly")
	}
	if p.Hour < 0 || p.Hour > 23 {
		return errors.New("hour must be 0 to 23 (UTC)")
	}
	if p.Mode == "" {
		p.Mode = "live"
	}
	if p.Mode != "live" && p.Mode != "stop" {
		return errors.New(`mode must be "live" or "stop"`)
	}
	if p.Dumps == "" {
		p.Dumps = "auto"
	}
	if p.Dumps != "auto" && p.Dumps != "off" {
		return errors.New(`dumps must be "auto" or "off"`)
	}
	r := &p.Retention
	if *r == (Retention{}) {
		*r = Retention{Last: 3, Daily: 7, Weekly: 4, Monthly: 6}
	}
	if r.Last < 0 || r.Daily < 0 || r.Weekly < 0 || r.Monthly < 0 || r.Last > 1000 || r.Daily > 1000 || r.Weekly > 1000 || r.Monthly > 1000 {
		return errors.New("retention values must be 0 to 1000")
	}
	if len(p.PreHook) > 4000 || len(p.PostHook) > 4000 {
		return errors.New("hooks are limited to 4000 characters")
	}
	return nil
}

// due reports whether a scheduled backup should start now, given when the
// last scheduled or manual backup started.
func due(p Plan, last time.Time, now time.Time) bool {
	if last.IsZero() {
		return true // first backup right away
	}
	now = now.UTC()
	if p.EveryHours < 24 {
		return now.Sub(last) >= time.Duration(p.EveryHours)*time.Hour-2*time.Minute
	}
	// Daily and weekly backups start at the chosen hour (UTC).
	slot := time.Date(now.Year(), now.Month(), now.Day(), p.Hour, 0, 0, 0, time.UTC)
	if now.Before(slot) {
		slot = slot.AddDate(0, 0, -1)
	}
	if !last.Before(slot) {
		return false
	}
	return p.EveryHours == 24 || now.Sub(last) >= 7*24*time.Hour-time.Hour
}

// loop starts due backups for pods on this server, runs weekly
// verifications, and (on one server) maintains destinations.
func (m *Module) loop(ctx context.Context) {
	t := time.NewTicker(loopEvery)
	defer t.Stop()
	running := map[string]bool{}
	var mu sync.Mutex
	start := func(pod string, f func()) {
		mu.Lock()
		if running[pod] {
			mu.Unlock()
			return
		}
		running[pod] = true
		mu.Unlock()
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			defer func() { mu.Lock(); delete(running, pod); mu.Unlock() }()
			f()
		}()
	}
	lastMaint := time.Time{}
	lastShip := map[string]time.Time{}
	lastCheck := map[string]time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := m.Now()
		plans, _ := m.plans.List()
		for _, pl := range plans {
			p, ok := m.pods.Get(pl.Pod)
			if !ok || !pl.Enabled || p.Node != m.c.NodeID {
				continue
			}
			// Point-in-time restore: keep the change log on and shipped.
			if !pl.PointInTime {
				if st, ok, _ := m.pitrStates().Get(pl.Pod); ok && st.Engine != "" {
					plan := pl
					start(pl.Pod+"#pitr", func() { m.disablePITR(ctx, plan) })
				}
			}
			if pl.PointInTime {
				st, _, _ := m.pitrStates().Get(pl.Pod)
				if !st.Active || now.Sub(lastCheck[pl.Pod]) > 10*time.Minute {
					lastCheck[pl.Pod] = now
					plan := pl
					start(pl.Pod+"#pitr", func() { m.ensurePITR(ctx, plan) })
				} else if now.Sub(lastShip[pl.Pod]) >= shipEvery {
					lastShip[pl.Pod] = now
					plan := pl
					start(pl.Pod+"#pitr", func() {
						if err := m.shipPITR(ctx, plan); err != nil {
							m.log.Warn("shipping the change log", "pod", plan.Pod, "err", err)
							_, _ = m.pitrStates().PatchLive(plan.Pod, map[string]any{"error": err.Error()})
						}
					})
				}
			}
			var last time.Time
			if r, ok := m.lastRun(pl.Pod, "backup", false); ok {
				last = r.StartedAt
				// After a failure, wait an hour before trying again.
				if r.Status == RunFailed && now.Sub(r.StartedAt) < time.Hour && r.Trigger == "schedule" {
					continue
				}
			}
			if due(pl, last, now) {
				pod := pl.Pod
				start(pod, func() { _, _ = m.Backup(ctx, pod, "schedule", "") })
				continue
			}
			if pl.Verify {
				lastOK, okb := m.lastRun(pl.Pod, "backup", true)
				lv, okv := m.lastRun(pl.Pod, "verify", false)
				if okb && (!okv || now.Sub(lv.StartedAt) > 7*24*time.Hour) && now.Sub(lastOK.FinishedAt) > 10*time.Minute {
					pod := pl.Pod
					start(pod, func() { _, _ = m.Verify(ctx, pod, "schedule", "") })
				}
			}
		}
		if now.Sub(lastMaint) > time.Hour && m.responsible() {
			lastMaint = now
			m.wg.Add(1)
			go func() {
				defer m.wg.Done()
				m.maintain(ctx)
			}()
		}
	}
}

// responsible: the online server with the lowest id maintains destinations.
func (m *Module) responsible() bool {
	lowest := m.c.NodeID
	for _, n := range m.nodes.List() {
		if n.ID != m.c.NodeID && n.ID < lowest && m.nodes.IsOnline(n.ID) {
			lowest = n.ID
		}
	}
	return lowest == m.c.NodeID
}

// maintain prunes and checks each remote destination weekly, and trims the
// run history.
func (m *Module) maintain(ctx context.Context) {
	l, _ := m.runs.List()
	sort.Slice(l, func(i, j int) bool { return l[i].StartedAt.After(l[j].StartedAt) })
	perPod := map[string]int{}
	for _, r := range l {
		perPod[r.Pod]++
		if r.Status != RunRunning && (perPod[r.Pod] > 60 || m.Now().Sub(r.StartedAt) > 90*24*time.Hour) {
			_ = m.runs.Delete(r.ID)
		}
	}
	dests, _ := m.dests.List()
	for _, d := range dests {
		if d.Ready && d.ClusterStateOn() && m.Now().Sub(d.Status.ClusterStateAt) >= 24*time.Hour {
			m.storeClusterState(ctx, d)
		}
		if !d.Ready || d.Type == TypeLocal || m.Now().Sub(d.Status.MaintainedAt) < 7*24*time.Hour {
			continue
		}
		m.maintainOne(ctx, d)
	}
}

// ClusterStateOn reports whether daily recovery files go to d.
func (d Destination) ClusterStateOn() bool { return d.ClusterState == nil || *d.ClusterState }

func (m *Module) maintainOne(ctx context.Context, d Destination) error {
	ctx, cancel := context.WithTimeout(ctx, 6*time.Hour)
	defer cancel()
	st := d.Status
	st.CheckedAt, st.MaintainedAt = m.Now().UTC(), m.Now().UTC()
	r, err := m.connect(ctx, d)
	if err == nil {
		if err = r.prune(ctx); err == nil {
			err = r.check(ctx, "2%")
		}
		if size, serr := r.stats(ctx); serr == nil {
			st.Size = size
		}
	}
	st.Error = ""
	if err != nil {
		st.Error = err.Error()
		m.c.RaiseAlert(core.Alert{Kind: "backup.failed", Severity: core.SeverityWarning, Key: "backup-dest:" + d.ID,
			Title: "Backup storage check failed: " + d.Name, Message: err.Error(), Link: "/backups"})
	} else {
		m.c.RaiseAlert(core.Alert{Kind: "backup.ok", Key: "backup-dest:" + d.ID, Resolved: true,
			Title: "Backup storage is healthy again: " + d.Name, Link: "/backups"})
	}
	_, _ = m.dests.PatchLive(d.ID, map[string]any{"status": st})
	m.log.Info("destination maintained", "destination", d.Name, "err", err)
	return err
}

// loopEvery is how often the scheduler looks for work (shortened in tests).
var loopEvery = 30 * time.Second
