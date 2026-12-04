package access

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/auth"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/store"
)

// ManagedAccount is the account Cloudify installs keys for on every server.
const ManagedAccount = "root"

// Key is a user's SSH public key.
type Key struct {
	ID          string    `json:"id"`
	UserID      string    `json:"userId"`
	Name        string    `json:"name"`
	Key         string    `json:"key"` // "type base64"
	Type        string    `json:"type"`
	Fingerprint string    `json:"fingerprint"`
	Comment     string    `json:"comment,omitempty"`
	Source      string    `json:"source,omitempty"` // "github:<user>" | "server:<node>" | ""
	CreatedAt   time.Time `json:"createdAt"`
}

// HostReport is what a server reports about its SSH access (replicated).
type HostReport struct {
	Node         string     `json:"node"`
	Supported    bool       `json:"supported"`
	ScannedAt    time.Time  `json:"scannedAt"`
	Keys         []FoundKey `json:"keys"`
	SSHD         SSHD       `json:"sshd"`
	Logins       []Login    `json:"logins"`
	LoginsSince  time.Time  `json:"loginsSince,omitempty"`
	Failed24h    int        `json:"failed24h"`
	FailedIPs24h int        `json:"failedIps24h"`
	Problems     []string   `json:"problems,omitempty"`
}

// SSHD is the effective sshd configuration of a server.
type SSHD struct {
	Installed     bool   `json:"installed"`
	Port          string `json:"port,omitempty"`
	PasswordLogin bool   `json:"passwordLogin"`
	RootLogin     string `json:"rootLogin,omitempty"` // yes | prohibit-password | no | forced-commands-only
	ManagedByUs   bool   `json:"managedByUs,omitempty"`
}

// Policy is the cluster-wide SSH policy.
type Policy struct {
	DisablePasswordLogin bool      `json:"disablePasswordLogin"`
	UpdatedBy            string    `json:"updatedBy,omitempty"`
	UpdatedAt            time.Time `json:"updatedAt,omitempty"`
}

// Removal asks one server to remove an unmanaged key line.
type Removal struct {
	ID          string    `json:"id"`
	Node        string    `json:"node"`
	Account     string    `json:"account"`
	Fingerprint string    `json:"fingerprint"`
	State       string    `json:"state"` // pending | done | error
	Message     string    `json:"message,omitempty"`
	RequestedBy string    `json:"requestedBy,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
}

// Module implements core.Module.
type Module struct {
	c        *core.Core
	log      *slog.Logger
	auth     *auth.Module
	nodes    *nodes.Module
	pods     *pods.Module
	keys     store.Collection[Key]
	reports  store.Collection[HostReport]
	policy   store.Collection[Policy]
	removals store.Collection[Removal]
	host     host
	cancel   context.CancelFunc
	kick     chan struct{}
	mu       sync.Mutex
	lastFull time.Time
	// GitHubBase is overridden in tests.
	GitHubBase string
}

// New returns the module.
func New() *Module { return &Module{kick: make(chan struct{}, 1), GitHubBase: "https://github.com"} }

func (m *Module) Name() string { return "access" }

func (m *Module) Init(c *core.Core) error {
	m.c = c
	m.log = c.Log.With("module", "access")
	m.auth, _ = c.Module("auth").(*auth.Module)
	m.nodes, _ = c.Module("nodes").(*nodes.Module)
	m.pods, _ = c.Module("pods").(*pods.Module)
	if m.auth == nil || m.nodes == nil {
		return errors.New("access: auth and nodes modules required")
	}
	m.keys = store.NewCollection[Key](c.Store, "ssh_keys")
	m.reports = store.NewCollection[HostReport](c.Store, "ssh_hosts")
	m.policy = store.NewCollection[Policy](c.Store, "ssh_policy")
	m.removals = store.NewCollection[Removal](c.Store, "ssh_removals")
	if m.host == nil {
		m.host = newHost()
	}
	return nil
}

func (m *Module) Start(ctx context.Context) error {
	ctx, m.cancel = context.WithCancel(ctx)
	go m.loop(ctx)
	return nil
}

func (m *Module) Stop(context.Context) error {
	if m.cancel != nil {
		m.cancel()
	}
	return nil
}

// ---- reconcile loop (every server manages itself) ----

func (m *Module) loop(ctx context.Context) {
	changes, unsub := m.c.Store.Subscribe()
	defer unsub()
	t := time.NewTicker(2 * time.Minute)
	defer t.Stop()
	m.reconcile()
	var debounce <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case ch := <-changes:
			switch ch.Col {
			case "ssh_keys", "ssh_policy", "ssh_removals", "users", "roles":
				if debounce == nil {
					debounce = time.After(2 * time.Second)
				}
			}
		case <-m.kick:
			m.reconcile()
		case <-debounce:
			debounce = nil
			m.reconcile()
		case <-t.C:
			m.reconcile()
		}
	}
}

// desiredKeys are the keys of everyone with the Server login permission.
func (m *Module) desiredKeys() []ManagedKey {
	users := m.auth.UsersWith(nodes.ActNodesSSH)
	names := map[string]string{}
	for _, u := range users {
		names[u.ID] = u.Username
	}
	all, _ := m.keys.List()
	sort.Slice(all, func(i, j int) bool { return all[i].CreatedAt.Before(all[j].CreatedAt) })
	var out []ManagedKey
	seen := map[string]bool{}
	for _, k := range all {
		if name, ok := names[k.UserID]; ok && !seen[k.Key] {
			seen[k.Key] = true
			out = append(out, ManagedKey{Key: k.Key, Comment: "cloudify:" + name + "/" + commentSafe(k.Name)})
		}
	}
	return out
}

var unsafeComment = regexp.MustCompile(`[^A-Za-z0-9._@-]+`)

func commentSafe(s string) string {
	s = unsafeComment.ReplaceAllString(strings.TrimSpace(s), "-")
	if len(s) > 40 {
		s = s[:40]
	}
	return s
}

// reconcile applies desired keys, pending removals and the password policy
// on this server, then reports what it finds.
func (m *Module) reconcile() {
	m.mu.Lock()
	defer m.mu.Unlock()
	rep := HostReport{Node: m.c.NodeID, Supported: m.host.supported(), ScannedAt: time.Now().UTC()}
	if !rep.Supported {
		_ = m.reports.Put(m.c.NodeID, rep)
		return
	}
	// Development instances only observe: they never edit the machine's keys.
	write := !m.c.Cfg.Dev
	pending := map[string][]Removal{}
	if l, err := m.removals.FindBy("node", m.c.NodeID); err == nil {
		for _, r := range l {
			if r.State == "pending" {
				pending[r.Account] = append(pending[r.Account], r)
			}
		}
	}
	want := m.desiredKeys()
	for _, a := range m.host.accounts() {
		content, err := m.host.readKeys(a)
		if err != nil {
			rep.Problems = append(rep.Problems, fmt.Sprintf("read %s keys: %v", a.Name, err))
			continue
		}
		var w []ManagedKey
		if a.Name == ManagedAccount {
			w = want
		}
		remove := map[string]bool{}
		for _, r := range pending[a.Name] {
			remove[r.Fingerprint] = true
		}
		// Only touch a file when there is something to do: managed keys for
		// root (or a block to clear) or an explicit removal.
		touch := len(remove) > 0 || (a.Name == ManagedAccount && (len(w) > 0 || strings.Contains(content, blockBegin)))
		if write && touch {
			var werr error
			if next, changed, _ := renderKeyFile(content, w, remove); changed {
				if werr = m.host.writeKeys(a, next); werr != nil {
					rep.Problems = append(rep.Problems, fmt.Sprintf("update %s keys: %v", a.Name, werr))
				} else {
					content = next
					m.log.Info("SSH keys updated", "account", a.Name, "managed", len(w), "removed", len(remove))
				}
			}
			for _, r := range pending[a.Name] {
				if werr != nil {
					_ = m.removals.Patch(r.ID, map[string]any{"state": "error", "message": werr.Error()})
				} else {
					_ = m.removals.Patch(r.ID, map[string]any{"state": "done"})
				}
			}
		}
		rep.Keys = append(rep.Keys, keysIn(a.Name, content)...)
	}
	for acc, rs := range pending {
		found := false
		for _, a := range m.host.accounts() {
			found = found || a.Name == acc
		}
		if !found {
			for _, r := range rs {
				_ = m.removals.Patch(r.ID, map[string]any{"state": "error", "message": "no such account on this server"})
			}
		}
	}
	pol, _, _ := m.policy.Get("cluster")
	if write {
		if changed, err := m.host.setPasswordLogin(pol.DisablePasswordLogin); err != nil {
			rep.Problems = append(rep.Problems, "password login policy: "+err.Error())
		} else if changed {
			m.log.Info("sshd password login updated", "disabled", pol.DisablePasswordLogin)
		}
	}
	if out, err := m.host.sshdConfig(); err == nil && strings.TrimSpace(out) != "" {
		cfg := parseSSHDConfig(out)
		rep.SSHD = SSHD{Installed: true, Port: cfg["port"], RootLogin: cfg["permitrootlogin"],
			PasswordLogin: cfg["passwordauthentication"] == "yes" || cfg["kbdinteractiveauthentication"] == "yes",
			ManagedByUs:   pol.DisablePasswordLogin}
	} else if err != nil {
		rep.Problems = append(rep.Problems, "read sshd configuration: "+strings.TrimSpace(err.Error()))
	}
	// Logs are scanned less often (they can be large).
	prev, _, _ := m.reports.Get(m.c.NodeID)
	rep.Logins, rep.LoginsSince, rep.Failed24h, rep.FailedIPs24h = prev.Logins, prev.LoginsSince, prev.Failed24h, prev.FailedIPs24h
	if time.Since(m.lastFull) > 10*time.Minute {
		m.lastFull = time.Now()
		since := time.Now().Add(-30 * 24 * time.Hour)
		if out, err := m.host.authLog(since, "Accepted "); err == nil {
			ls := parseLogins(out)
			if len(ls) > 200 {
				ls = ls[len(ls)-200:]
			}
			rep.Logins, rep.LoginsSince = ls, since.UTC()
		}
		if out, err := m.host.authLog(time.Now().Add(-24*time.Hour), "Failed |Invalid user "); err == nil {
			rep.Failed24h, rep.FailedIPs24h = countFailures(out)
		}
	}
	m.alertNewKeys(prev, rep)
	m.alertLogins(prev, rep)
	_ = m.reports.Put(m.c.NodeID, rep)
}

// alertNewKeys raises a security alert for keys that appeared on this server
// since the last scan and belong to nobody in Cloudify (the first scan only
// records what is there).
func (m *Module) alertNewKeys(prev, rep HostReport) {
	if prev.ScannedAt.IsZero() {
		return
	}
	seen := map[string]bool{}
	for _, f := range prev.Keys {
		seen[f.Account+" "+f.Fingerprint] = true
	}
	name := m.c.Cfg.NodeName
	if self, err := m.nodes.Self(); err == nil {
		name = self.Name
	}
	for _, f := range rep.Keys {
		if f.Managed || seen[f.Account+" "+f.Fingerprint] {
			continue
		}
		if l, _ := m.keys.FindBy("fingerprint", f.Fingerprint); len(l) > 0 {
			continue // a Cloudify user's key, added by hand
		}
		label := f.Comment
		if label == "" {
			label = f.Fingerprint
		}
		m.c.RaiseAlert(core.Alert{Kind: "ssh.unknown_key", Severity: core.SeverityWarning,
			Key: "ssh:" + m.c.NodeID + ":" + f.Account + ":" + f.Fingerprint, Link: "/ssh?tab=servers", Resource: "node:" + m.c.NodeID,
			Title:   fmt.Sprintf("New SSH key for %s on %s", f.Account, name),
			Message: fmt.Sprintf("%s (%s) was added outside Cloudify and is not linked to any user. If you did not add it, remove it in SSH → Server access.", label, f.Fingerprint)})
	}
}

// alertLogins reports SSH logins since the previous scan. Logins with a key
// that belongs to a Cloudify user are informational; password logins and
// unknown keys are warnings.
func (m *Module) alertLogins(prev, rep HostReport) {
	if prev.ScannedAt.IsZero() {
		return
	}
	var last time.Time
	for _, l := range prev.Logins {
		if l.Time.After(last) {
			last = l.Time
		}
	}
	if last.IsZero() {
		last = prev.ScannedAt
	}
	name := m.c.Cfg.NodeName
	if self, err := m.nodes.Self(); err == nil {
		name = self.Name
	}
	for _, l := range rep.Logins {
		if !l.Time.After(last) {
			continue
		}
		who, sev := "", core.SeverityWarning
		if l.Fingerprint != "" {
			if ks, _ := m.keys.FindBy("fingerprint", l.Fingerprint); len(ks) > 0 {
				who, sev = m.auth.UserName(ks[0].UserID), core.SeverityInfo
			}
		}
		how := l.Method
		switch {
		case who != "":
			how = who + "'s key"
		case l.Method == "publickey":
			how = "a key not linked to any Cloudify user"
		case l.Method == "password":
			how = "a password"
		}
		m.c.RaiseAlert(core.Alert{Kind: "ssh.login", Severity: sev, Link: "/ssh?tab=servers", Resource: "node:" + m.c.NodeID,
			Key:     "ssh-login:" + m.c.NodeID + ":" + l.Time.UTC().Format(time.RFC3339Nano) + ":" + l.From,
			Title:   fmt.Sprintf("SSH login to %s as %s", name, l.Account),
			Message: fmt.Sprintf("From %s at %s with %s.", l.From, l.Time.UTC().Format("15:04 MST"), how)})
	}
}

func (m *Module) poke() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// ---- API ----

func (m *Module) Routes(r chi.Router) {
	r.Route("/ssh", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/keys", api.Handler(m.handleMyKeys))
		r.Post("/keys", api.Handler(m.handleAddKey))
		r.Post("/keys/github", api.Handler(m.handleImportGitHub))
		r.Delete("/keys/{id}", api.Handler(m.handleDeleteKey))
		r.Get("/gateway", api.Handler(m.handleGateway))
		r.Group(func(r chi.Router) {
			r.Use(authz.Require(nodes.ActNodesManage, authz.Any))
			r.Get("/servers", api.Handler(m.handleServers))
			r.Post("/servers/remove", api.Handler(m.handleRemove))
			r.Post("/servers/adopt", api.Handler(m.handleAdopt))
			r.Put("/policy", api.Handler(m.handlePolicy))
		})
	})
}

// KeyView adds where a key is installed.
type KeyView struct {
	Key
	Username  string `json:"username,omitempty"`
	Installed int    `json:"installed"` // servers with the key in the managed block
	LastLogin *Login `json:"lastLogin,omitempty"`
	LastNode  string `json:"lastNode,omitempty"`
}

func (m *Module) reportsByNode() map[string]HostReport {
	out := map[string]HostReport{}
	l, _ := m.reports.List()
	for _, r := range l {
		if n, ok := m.nodes.Get(r.Node); ok && !n.Removed {
			out[r.Node] = r
		}
	}
	return out
}

func (m *Module) keyView(k Key, reps map[string]HostReport) KeyView {
	v := KeyView{Key: k, Username: m.auth.UserName(k.UserID)}
	for node, r := range reps {
		for _, f := range r.Keys {
			if f.Managed && f.Account == ManagedAccount && f.Fingerprint == k.Fingerprint {
				v.Installed++
				break
			}
		}
		for i := range r.Logins {
			l := r.Logins[i]
			if l.Fingerprint == k.Fingerprint && (v.LastLogin == nil || l.Time.After(v.LastLogin.Time)) {
				v.LastLogin, v.LastNode = &l, node
			}
		}
	}
	return v
}

func (m *Module) handleMyKeys(w http.ResponseWriter, r *http.Request) error {
	p := authz.From(r.Context())
	l, err := m.keys.FindBy("userId", p.UserID)
	if err != nil {
		return err
	}
	reps := m.reportsByNode()
	out := []KeyView{}
	for _, k := range l {
		out = append(out, m.keyView(k, reps))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	api.OK(w, map[string]any{
		"keys":        out,
		"serverLogin": p.Can(nodes.ActNodesSSH, "*"),
		"account":     ManagedAccount,
		"servers":     len(reps),
	})
	return nil
}

func (m *Module) addKey(userID, name, text, source string) (*Key, error) {
	key, typ, fp, comment, err := ParsePublicKey(text)
	if err != nil {
		return nil, api.BadRequest("%s", err.Error())
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = comment
	}
	if name == "" {
		name = strings.TrimPrefix(typ, "ssh-") + " key"
	}
	if len(name) > 60 {
		name = name[:60]
	}
	if l, _ := m.keys.FindBy("fingerprint", fp); len(l) > 0 {
		if l[0].UserID == userID {
			return nil, api.Conflict("you already added this key (%s)", l[0].Name)
		}
		return nil, api.Conflict("this key already belongs to %s", m.auth.UserName(l[0].UserID))
	}
	k := Key{ID: ids.New(), UserID: userID, Name: name, Key: key, Type: typ, Fingerprint: fp, Comment: comment, Source: source, CreatedAt: time.Now().UTC()}
	if err := m.keys.Put(k.ID, k); err != nil {
		return nil, err
	}
	m.poke()
	return &k, nil
}

func (m *Module) handleAddKey(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name      string `json:"name"`
		PublicKey string `json:"publicKey"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	p := authz.From(r.Context())
	k, err := m.addKey(p.UserID, in.Name, in.PublicKey, "")
	if err != nil {
		return err
	}
	m.c.Audit(r, "ssh.key_add", k.Name, map[string]any{"fingerprint": k.Fingerprint})
	api.JSON(w, http.StatusCreated, map[string]any{"key": k})
	return nil
}

var ghUser = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

func (m *Module) handleImportGitHub(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Username string `json:"username"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	u := strings.TrimPrefix(strings.TrimSpace(in.Username), "@")
	if !ghUser.MatchString(u) {
		return api.BadRequest("not a GitHub username")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, m.GitHubBase+"/"+u+".keys", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return api.E(http.StatusBadGateway, "github_unreachable", "could not reach GitHub: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return api.E(http.StatusNotFound, "not_found", "GitHub user %s not found", u)
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	p := authz.From(r.Context())
	added, skipped := []Key{}, 0
	for i, line := range strings.Split(string(body), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		k, err := m.addKey(p.UserID, fmt.Sprintf("github:%s #%d", u, i+1), line, "github:"+u)
		if err != nil {
			skipped++
			continue
		}
		added = append(added, *k)
	}
	if len(added) == 0 && skipped == 0 {
		return api.BadRequest("GitHub user %s has no public SSH keys", u)
	}
	m.c.Audit(r, "ssh.key_import", "github:"+u, map[string]any{"added": len(added)})
	api.OK(w, map[string]any{"added": added, "skipped": skipped})
	return nil
}

func (m *Module) handleDeleteKey(w http.ResponseWriter, r *http.Request) error {
	k, ok, _ := m.keys.Get(chi.URLParam(r, "id"))
	if !ok {
		return api.ErrNotFound
	}
	p := authz.From(r.Context())
	if k.UserID != p.UserID && !p.Can(nodes.ActNodesManage, "*") {
		return api.ErrForbidden
	}
	if err := m.keys.Delete(k.ID); err != nil {
		return err
	}
	m.poke()
	m.c.Audit(r, "ssh.key_delete", k.Name, map[string]any{"fingerprint": k.Fingerprint, "user": m.auth.UserName(k.UserID)})
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// ServerKeyView groups one key across servers.
type ServerKeyView struct {
	Fingerprint string   `json:"fingerprint"`
	Type        string   `json:"type"`
	Comment     string   `json:"comment,omitempty"`
	Key         string   `json:"key"`
	Managed     bool     `json:"managed"`
	Restricted  bool     `json:"restricted,omitempty"`
	OwnerID     string   `json:"ownerId,omitempty"`
	Owner       string   `json:"owner,omitempty"`
	KeyName     string   `json:"keyName,omitempty"`
	Places      []Place  `json:"places"`
	LastLogin   *Login   `json:"lastLogin,omitempty"`
	LastNode    string   `json:"lastNode,omitempty"`
	Accounts    []string `json:"accounts"`
}

// Place is where a key is installed.
type Place struct {
	Node     string `json:"node"`
	NodeName string `json:"nodeName"`
	Account  string `json:"account"`
	Managed  bool   `json:"managed"`
}

// ServerView summarises one server.
type ServerView struct {
	HostReport
	Name   string `json:"name"`
	Online bool   `json:"online"`
}

func (m *Module) handleServers(w http.ResponseWriter, r *http.Request) error {
	reps := m.reportsByNode()
	all, _ := m.keys.List()
	byFP := map[string]Key{}
	for _, k := range all {
		byFP[k.Fingerprint] = k
	}
	groups := map[string]*ServerKeyView{}
	servers := []ServerView{}
	type loginRow struct {
		Login
		Node     string `json:"node"`
		NodeName string `json:"nodeName"`
		Owner    string `json:"owner,omitempty"`
		KeyName  string `json:"keyName,omitempty"`
	}
	logins := []loginRow{}
	for node, rep := range reps {
		n, _ := m.nodes.Get(node)
		servers = append(servers, ServerView{HostReport: rep, Name: n.Name, Online: m.nodes.IsOnline(node)})
		for _, f := range rep.Keys {
			g := groups[f.Fingerprint]
			if g == nil {
				g = &ServerKeyView{Fingerprint: f.Fingerprint, Type: f.Type, Comment: f.Comment, Key: f.Key, Places: []Place{}, Accounts: []string{}}
				if k, ok := byFP[f.Fingerprint]; ok {
					g.OwnerID, g.Owner, g.KeyName = k.UserID, m.auth.UserName(k.UserID), k.Name
				}
				groups[f.Fingerprint] = g
			}
			g.Managed = g.Managed || f.Managed
			g.Restricted = g.Restricted || f.Restricted
			g.Places = append(g.Places, Place{Node: node, NodeName: n.Name, Account: f.Account, Managed: f.Managed})
			if !contains(g.Accounts, f.Account) {
				g.Accounts = append(g.Accounts, f.Account)
			}
		}
		for _, l := range rep.Logins {
			row := loginRow{Login: l, Node: node, NodeName: n.Name}
			if k, ok := byFP[l.Fingerprint]; ok && l.Fingerprint != "" {
				row.Owner, row.KeyName = m.auth.UserName(k.UserID), k.Name
			}
			logins = append(logins, row)
			if g := groups[l.Fingerprint]; g != nil && (g.LastLogin == nil || l.Time.After(g.LastLogin.Time)) {
				ll := l
				g.LastLogin, g.LastNode = &ll, n.Name
			}
		}
	}
	keys := make([]ServerKeyView, 0, len(groups))
	for _, g := range groups {
		sort.Slice(g.Places, func(i, j int) bool {
			return g.Places[i].NodeName+g.Places[i].Account < g.Places[j].NodeName+g.Places[j].Account
		})
		keys = append(keys, *g)
	}
	sort.Slice(keys, func(i, j int) bool {
		if (keys[i].Owner == "") != (keys[j].Owner == "") {
			return keys[i].Owner == "" // unknown keys first: they need attention
		}
		return keys[i].Owner+keys[i].Comment < keys[j].Owner+keys[j].Comment
	})
	sort.Slice(servers, func(i, j int) bool { return servers[i].Name < servers[j].Name })
	sort.Slice(logins, func(i, j int) bool { return logins[i].Time.After(logins[j].Time) })
	if len(logins) > 50 {
		logins = logins[:50]
	}
	pol, _, _ := m.policy.Get("cluster")
	people := []map[string]any{}
	for _, u := range m.auth.UsersWith(nodes.ActNodesSSH) {
		n := 0
		for _, k := range all {
			if k.UserID == u.ID {
				n++
			}
		}
		people = append(people, map[string]any{"id": u.ID, "username": u.Username, "keys": n, "owner": u.Owner})
	}
	removals, _ := m.removals.List()
	pending := []Removal{}
	for _, rm := range removals {
		if rm.State != "done" && time.Since(rm.CreatedAt) < 24*time.Hour {
			pending = append(pending, rm)
		}
	}
	api.OK(w, map[string]any{"servers": servers, "keys": keys, "logins": logins, "policy": pol,
		"serverLogin": people, "account": ManagedAccount, "removals": pending})
	return nil
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func (m *Module) handleRemove(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Fingerprint string `json:"fingerprint"`
		Node        string `json:"node,omitempty"`    // "" = every server
		Account     string `json:"account,omitempty"` // "" = every account
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	reps := m.reportsByNode()
	p := authz.From(r.Context())
	var created []Removal
	for node, rep := range reps {
		if in.Node != "" && node != in.Node {
			continue
		}
		perAccount := map[string]int{}
		var targets []FoundKey
		for _, f := range rep.Keys {
			perAccount[f.Account]++
			if f.Fingerprint == in.Fingerprint && (in.Account == "" || f.Account == in.Account) {
				if f.Managed {
					return api.Conflict("this key is managed by Cloudify; remove it from its owner's keys (or their Server login permission) instead")
				}
				targets = append(targets, f)
			}
		}
		for _, f := range targets {
			// Lock-out guard: never remove the last key of root while password
			// login is off (or unknown) on that server.
			if f.Account == ManagedAccount && perAccount[f.Account] <= 1 && !rep.SSHD.PasswordLogin {
				n, _ := m.nodes.Get(node)
				return api.Conflict("this is the only key that can log in as %s on %s; add another key first so you are not locked out", f.Account, n.Name)
			}
			rm := Removal{ID: ids.New(), Node: node, Account: f.Account, Fingerprint: f.Fingerprint, State: "pending", RequestedBy: p.UserID, CreatedAt: time.Now().UTC()}
			if err := m.removals.Put(rm.ID, rm); err != nil {
				return err
			}
			created = append(created, rm)
		}
	}
	if len(created) == 0 {
		return api.ErrNotFound
	}
	m.poke()
	m.c.Audit(r, "ssh.server_key_remove", in.Fingerprint, map[string]any{"places": len(created)})
	api.OK(w, map[string]any{"removals": created})
	return nil
}

// handleAdopt assigns a key found on servers to a user: it becomes managed
// (installed everywhere while they have Server login, removed when they lose it).
func (m *Module) handleAdopt(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Fingerprint string `json:"fingerprint"`
		UserID      string `json:"userId"`
		Name        string `json:"name"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if m.auth.UserName(in.UserID) == "" {
		return api.BadRequest("unknown user")
	}
	for node, rep := range m.reportsByNode() {
		for _, f := range rep.Keys {
			if f.Fingerprint == in.Fingerprint {
				name := in.Name
				if name == "" {
					name = f.Comment
				}
				k, err := m.addKey(in.UserID, name, f.Key, "server:"+node)
				if err != nil {
					return err
				}
				m.c.Audit(r, "ssh.key_adopt", k.Name, map[string]any{"fingerprint": k.Fingerprint, "user": m.auth.UserName(in.UserID)})
				api.OK(w, map[string]any{"key": k})
				return nil
			}
		}
	}
	return api.ErrNotFound
}

func (m *Module) handlePolicy(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		DisablePasswordLogin bool `json:"disablePasswordLogin"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if in.DisablePasswordLogin {
		// Lock-out guard: every server must have a key for root first.
		for node, rep := range m.reportsByNode() {
			if !rep.Supported || !rep.SSHD.Installed {
				continue
			}
			ok := false
			for _, f := range rep.Keys {
				ok = ok || f.Account == ManagedAccount
			}
			if !ok && len(m.desiredKeys()) == 0 {
				n, _ := m.nodes.Get(node)
				return api.Conflict("%s has no SSH key for %s yet; add your key first so you can still log in", n.Name, ManagedAccount)
			}
		}
	}
	p := authz.From(r.Context())
	pol := Policy{DisablePasswordLogin: in.DisablePasswordLogin, UpdatedBy: p.UserID, UpdatedAt: time.Now().UTC()}
	if err := m.policy.Put("cluster", pol); err != nil {
		return err
	}
	m.poke()
	m.c.Audit(r, "ssh.policy", "password login", map[string]any{"disabled": in.DisablePasswordLogin})
	api.OK(w, map[string]any{"policy": pol})
	return nil
}

func (m *Module) handleGateway(w http.ResponseWriter, r *http.Request) error {
	out := map[string]any{"sessions": []any{}}
	if m.pods != nil {
		out["fingerprint"] = m.pods.SSHHostFingerprint()
		p := authz.From(r.Context())
		sessions := []pods.Session{}
		for _, s := range m.pods.Sessions() {
			if s.UserID == p.UserID || p.Can(pods.ActView, "pod:"+s.Pod) {
				sessions = append(sessions, s)
			}
		}
		out["sessions"] = sessions
	}
	api.OK(w, out)
	return nil
}
