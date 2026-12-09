// Package notify delivers alerts (crashed pods, offline servers, full disks,
// failed backups, updates, security events) to channels people choose:
// Discord, Slack, Telegram, ntfy, webhooks and email.
package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/mail"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/edge"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/store"
	"github.com/mathiassol/cloudify/internal/updater"
)

// ActManage is required to configure notifications.
const ActManage = "settings.manage"

// Kind describes an alert kind for the catalog.
type Kind struct {
	Kind     string `json:"kind"`
	Category string `json:"category"`
	Label    string `json:"label"`
}

// Categories people subscribe channels to.
var Categories = []string{"pods", "endpoints", "servers", "disk", "backups", "updates", "security"}

// Catalog lists every alert kind.
var Catalog = []Kind{
	{"pod.crashed", "pods", "A pod crashed and was restarted"},
	{"pod.crashloop", "pods", "A pod keeps crashing"},
	{"pod.failed", "pods", "A pod cannot start"},
	{"pod.recovered", "pods", "A pod is running normally again"},
	{"pod.unhealthy", "pods", "A pod fails its health check"},
	{"pod.healthy", "pods", "A pod passes its health check again"},
	{"endpoint.unreachable", "endpoints", "A website or game endpoint stops answering"},
	{"endpoint.reachable", "endpoints", "An endpoint answers again"},
	{"node.offline", "servers", "A server went offline"},
	{"node.online", "servers", "A server is back online"},
	{"disk.low", "disk", "A server is running out of disk space"},
	{"disk.ok", "disk", "Disk space is back to normal"},
	{"pod.disk_budget", "disk", "A pod’s volumes are nearly at its disk budget"},
	{"pod.disk_ok", "disk", "A pod is back within its disk budget"},
	{"deploy.failed", "pods", "A deploy from Git failed"},
	{"deploy.ok", "pods", "Deploys from Git work again"},
	{"task.failed", "pods", "A scheduled task failed"},
	{"task.ok", "pods", "A scheduled task works again"},
	{"image.available", "pods", "A newer image is available for a pod"},
	{"image.updated", "pods", "A pod was updated to a newer image"},
	{"image.update_failed", "pods", "A pod image update failed and was rolled back"},
	{"pod.failover", "pods", "A pod was started on another server because its server is gone"},
	{"pod.fenced", "pods", "A server lost contact with the cluster and stopped its failover pods"},
	{"replica.failed", "backups", "A pod’s volumes could not be copied to another server"},
	{"replica.ok", "backups", "Copying a pod’s volumes works again"},
	{"backup.failed", "backups", "A backup failed"},
	{"backup.ok", "backups", "Backups work again"},
	{"update.available", "updates", "A Cloudify update is available"},
	{"update.done", "updates", "A Cloudify update finished"},
	{"update.failed", "updates", "A Cloudify update was rolled back"},
	{"ssh.unknown_key", "security", "An unknown SSH key appeared on a server"},
	{"ssh.login", "security", "Someone logged in to a server over SSH"},
	{"test", "", "Test message"},
}

func categoryOf(kind string) string {
	for _, k := range Catalog {
		if k.Kind == kind {
			return k.Category
		}
	}
	if i := strings.IndexByte(kind, '.'); i > 0 {
		return kind[:i]
	}
	return kind
}

var severityRank = map[string]int{core.SeverityInfo: 0, core.SeverityWarning: 1, core.SeverityCritical: 2}

// Channel is a delivery target (replicated).
type Channel struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Type        string            `json:"type"`
	Settings    map[string]string `json:"settings,omitempty"` // non-secret settings
	Secret      string            `json:"secret,omitempty"`   // sealed JSON of secret settings
	Categories  []string          `json:"categories,omitempty"`
	MinSeverity string            `json:"minSeverity"`
	Recoveries  bool              `json:"recoveries"`
	Enabled     bool              `json:"enabled"`
	CreatedAt   time.Time         `json:"createdAt"`
	CreatedBy   string            `json:"createdBy,omitempty"`
	LastSentAt  *time.Time        `json:"lastSentAt,omitempty"`
	LastError   string            `json:"lastError,omitempty"`
	Quiet       *QuietHours       `json:"quiet,omitempty"`
	// MailRelay lets people send their personal email notifications
	// through this email channel's SMTP server.
	MailRelay bool `json:"mailRelay,omitempty"`
}

type secrets struct {
	URL      string `json:"url,omitempty"`
	Token    string `json:"token,omitempty"`
	Password string `json:"password,omitempty"`
	Signing  string `json:"signing,omitempty"`
}

// Delivery is the outcome of sending one alert to one channel.
type Delivery struct {
	Channel string `json:"channel"`
	Name    string `json:"name"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	// Held: not sent because of the channel's quiet hours.
	Held bool `json:"held,omitempty"`
}

// QuietHours hold back everything but critical alerts during a daily window.
type QuietHours struct {
	Start    string `json:"start"`    // "22:00"
	End      string `json:"end"`      // "07:00"
	TimeZone string `json:"timeZone"` // IANA, e.g. Europe/Oslo
}

func parseClock(s string) (int, error) {
	t, err := time.Parse("15:04", s)
	if err != nil {
		return 0, fmt.Errorf("time %q: use HH:MM", s)
	}
	return t.Hour()*60 + t.Minute(), nil
}

func (q *QuietHours) validate() error {
	if _, err := parseClock(q.Start); err != nil {
		return err
	}
	if _, err := parseClock(q.End); err != nil {
		return err
	}
	if q.Start == q.End {
		return errors.New("quiet hours need different start and end times")
	}
	if q.TimeZone == "" {
		q.TimeZone = "UTC"
	}
	if _, err := time.LoadLocation(q.TimeZone); err != nil {
		return fmt.Errorf("unknown time zone %q", q.TimeZone)
	}
	return nil
}

// Active reports whether t falls inside the window (which may cross midnight).
func (q *QuietHours) Active(t time.Time) bool {
	if q == nil {
		return false
	}
	loc, err := time.LoadLocation(q.TimeZone)
	if err != nil {
		loc = time.UTC
	}
	start, err1 := parseClock(q.Start)
	end, err2 := parseClock(q.End)
	if err1 != nil || err2 != nil {
		return false
	}
	lt := t.In(loc)
	now := lt.Hour()*60 + lt.Minute()
	if start < end {
		return now >= start && now < end
	}
	return now >= start || now < end
}

// Entry is a delivered (or attempted) alert in the history (replicated).
type Entry struct {
	ID         string     `json:"id"`
	Time       time.Time  `json:"time"`
	Kind       string     `json:"kind"`
	Category   string     `json:"category"`
	Severity   string     `json:"severity"`
	Title      string     `json:"title"`
	Message    string     `json:"message,omitempty"`
	Resolved   bool       `json:"resolved,omitempty"`
	Node       string     `json:"node"`
	Resource   string     `json:"resource,omitempty"`
	Link       string     `json:"link,omitempty"`
	Deliveries []Delivery `json:"deliveries"`
}

// Module implements core.Module.
type Module struct {
	c        *core.Core
	log      *slog.Logger
	nodes    *nodes.Module
	edge     *edge.Module
	updater  *updater.Module
	users    principals
	channels store.Collection[Channel]
	history  store.Collection[Entry]
	state    store.Collection[map[string]any] // cluster-wide "already told" markers
	cancel   context.CancelFunc

	mu     sync.Mutex
	active map[string]string    // alert key -> severity of the open alert
	sent   map[string]time.Time // alert key -> last time sent (cooldown)

	// Retry delays between delivery attempts (shortened in tests).
	Retry []time.Duration
}

// New returns the module.
func New() *Module {
	return &Module{active: map[string]string{}, sent: map[string]time.Time{}, Retry: []time.Duration{5 * time.Second, 30 * time.Second}}
}

func (m *Module) Name() string { return "notify" }

func (m *Module) Init(c *core.Core) error {
	m.c = c
	m.log = c.Log.With("module", "notify")
	m.nodes, _ = c.Module("nodes").(*nodes.Module)
	m.edge, _ = c.Module("edge").(*edge.Module)
	m.updater, _ = c.Module("updater").(*updater.Module)
	m.users, _ = c.Module("auth").(principals)
	if m.nodes == nil {
		return errors.New("notify: nodes module required")
	}
	m.channels = store.NewCollection[Channel](c.Store, "notify_channels")
	m.history = store.NewCollection[Entry](c.Store, "notify_log")
	m.state = store.NewCollection[map[string]any](c.Store, "notify_state")
	return nil
}

func (m *Module) Start(ctx context.Context) error {
	ctx, m.cancel = context.WithCancel(ctx)
	alerts, unsub := m.c.Bus.Subscribe("alert.")
	go func() {
		defer unsub()
		for {
			select {
			case <-ctx.Done():
				return
			case e := <-alerts:
				if a, ok := e.Data.(core.Alert); ok {
					m.handle(ctx, a)
				}
			}
		}
	}()
	go m.watchPods(ctx)
	go m.watchNodes(ctx)
	go m.watchDisk(ctx)
	go m.watchUpdates(ctx)
	go m.watchEndpoints(ctx)
	go m.prune(ctx)
	go m.bridge(ctx)
	return nil
}

func (m *Module) Stop(context.Context) error {
	if m.cancel != nil {
		m.cancel()
	}
	return nil
}

// ---- delivery ----

// handle de-duplicates an alert and delivers it to matching channels.
func (m *Module) handle(ctx context.Context, a core.Alert) {
	now := time.Now()
	if a.Key != "" {
		m.mu.Lock()
		open, wasOpen := m.active[a.Key]
		switch {
		case a.Resolved:
			if !wasOpen {
				m.mu.Unlock()
				return // nothing was reported, nothing to resolve
			}
			delete(m.active, a.Key)
		case wasOpen && severityRank[a.Severity] <= severityRank[open] && now.Sub(m.sent[a.Key]) < 30*time.Minute:
			m.mu.Unlock()
			return // already told recently
		default:
			m.active[a.Key] = a.Severity
		}
		m.sent[a.Key] = now
		m.mu.Unlock()
	}
	m.deliver(ctx, a, nil)
}

// deliver sends a to the matching channels (or only to the given one) and
// records the outcome. It returns the deliveries.
func (m *Module) deliver(ctx context.Context, a core.Alert, only *Channel) []Delivery {
	msg := m.message(a)
	var chans []Channel
	if only != nil {
		chans = []Channel{*only}
	} else {
		all, _ := m.channels.List()
		for _, ch := range all {
			if ch.matches(a) {
				chans = append(chans, ch)
			}
		}
	}
	var wg sync.WaitGroup
	out := make([]Delivery, len(chans))
	for i, ch := range chans {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := Delivery{Channel: ch.ID, Name: ch.Name}
			if only == nil && a.Severity != core.SeverityCritical && ch.Quiet.Active(time.Now()) {
				d.Held = true
				out[i] = d
				return
			}
			err := m.sendWithRetry(ctx, ch, msg, only != nil)
			if err != nil {
				d.Error = err.Error()
				m.log.Warn("notification not delivered", "channel", ch.Name, "kind", a.Kind, "err", err)
				_ = m.channels.Patch(ch.ID, map[string]any{"lastError": err.Error()})
			} else {
				d.OK = true
				_ = m.channels.Patch(ch.ID, map[string]any{"lastSentAt": time.Now().UTC(), "lastError": ""})
			}
			out[i] = d
		}()
	}
	wg.Wait()
	if only == nil {
		go m.deliverPersonal(ctx, a) // has its own retries; do not hold up the history entry
	}
	if a.Kind != "test" {
		e := Entry{ID: ids.Sortable(), Time: msg.Time, Kind: a.Kind, Category: categoryOf(a.Kind), Severity: a.Severity, Title: a.Title,
			Message: a.Message, Resolved: a.Resolved, Node: msg.Node, Resource: a.Resource, Link: a.Link, Deliveries: out}
		_ = m.history.Put(e.ID, e)
	}
	return out
}

func (ch Channel) matches(a core.Alert) bool {
	if !ch.Enabled || a.Kind == "test" {
		return false
	}
	if a.Resolved && !ch.Recoveries {
		return false
	}
	if !a.Resolved && severityRank[a.Severity] < severityRank[ch.MinSeverity] {
		return false
	}
	if len(ch.Categories) > 0 {
		cat := categoryOf(a.Kind)
		for _, c := range ch.Categories {
			if c == cat {
				return true
			}
		}
		return false
	}
	return true
}

func (m *Module) sendWithRetry(ctx context.Context, ch Channel, msg Message, once bool) error {
	t, err := m.target(ch)
	if err != nil {
		return err
	}
	var last error
	for attempt := 0; ; attempt++ {
		sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		last = send(sctx, t, msg)
		cancel()
		if last == nil || once || attempt >= len(m.Retry) {
			return last
		}
		select {
		case <-ctx.Done():
			return last
		case <-time.After(m.Retry[attempt]):
		}
	}
}

func (m *Module) target(ch Channel) (target, error) {
	t := target{Type: ch.Type, ChatID: ch.Settings["chatId"], SMTPHost: ch.Settings["smtpHost"], SMTPPort: ch.Settings["smtpPort"],
		SMTPUser: ch.Settings["smtpUser"], SMTPTLS: ch.Settings["smtpTls"], From: ch.Settings["from"]}
	for _, r := range strings.Split(ch.Settings["to"], ",") {
		if r = strings.TrimSpace(r); r != "" {
			t.To = append(t.To, r)
		}
	}
	if ch.Secret != "" {
		raw, err := m.c.Keys.Open(ch.Secret, []byte("notify:"+ch.ID))
		if err != nil {
			return t, errors.New("cannot decrypt channel settings")
		}
		var s secrets
		_ = json.Unmarshal(raw, &s)
		t.URL, t.Token, t.Password, t.Signing = s.URL, s.Token, s.Password, s.Signing
	}
	return t, nil
}

func (m *Module) message(a core.Alert) Message {
	msg := Message{Kind: a.Kind, Severity: a.Severity, Title: a.Title, Text: a.Message, Resolved: a.Resolved, Resource: a.Resource, Time: time.Now().UTC()}
	if self, err := m.nodes.Self(); err == nil {
		msg.Node = self.Name
	}
	if m.edge != nil {
		if h := m.edge.Settings().ConsoleHost; h != "" {
			msg.Cluster = h
			if a.Link != "" {
				msg.URL = "https://" + h + a.Link
			}
		}
	}
	return msg
}

// once records a cluster-wide marker; it reports false if key was already
// marked (so a condition is announced once, even across restarts).
func (m *Module) once(key string) bool {
	if _, ok, _ := m.state.Get(key); ok {
		return false
	}
	_ = m.state.Put(key, map[string]any{"at": time.Now().UTC()})
	return true
}

// responsible reports whether this server should announce cluster-wide
// conditions: the online server with the lowest id.
func (m *Module) responsible() bool {
	lowest := m.c.NodeID
	for _, n := range m.nodes.List() {
		if n.ID != m.c.NodeID && n.ID < lowest && m.nodes.IsOnline(n.ID) {
			lowest = n.ID
		}
	}
	return lowest == m.c.NodeID
}

// prune keeps the history bounded (last 30 days, at most 500 entries).
func (m *Module) prune(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		l, _ := m.history.List()
		sort.Slice(l, func(i, j int) bool { return l[i].Time.After(l[j].Time) })
		for i, e := range l {
			if i >= 500 || time.Since(e.Time) > 30*24*time.Hour {
				_ = m.history.Delete(e.ID)
			}
		}
	}
}

// ---- API ----

func (m *Module) Routes(r chi.Router) {
	m.personalRoutes(r)
	r.Route("/notifications", func(r chi.Router) {
		r.Use(authz.Authenticated, authz.Require(ActManage, authz.Any))
		r.Get("/", api.Handler(m.handleOverview))
		r.Post("/channels", api.Handler(m.handleCreate))
		r.Patch("/channels/{id}", api.Handler(m.handleUpdate))
		r.Delete("/channels/{id}", api.Handler(m.handleDelete))
		r.Post("/channels/{id}/test", api.Handler(m.handleTest))
		r.Post("/test", api.Handler(m.handleTestUnsaved))
	})
}

// ChannelView is a channel with secrets masked.
type ChannelView struct {
	Channel
	Target string `json:"target"` // where messages go, e.g. "discord.com …/AbCd"
}

func (m *Module) view(ch Channel) ChannelView {
	v := ChannelView{Channel: ch}
	v.Secret = ""
	t, _ := m.target(ch)
	switch ch.Type {
	case TypeTelegram:
		v.Target = "chat " + t.ChatID
	case TypeEmail:
		v.Target = strings.Join(t.To, ", ")
	default:
		v.Target = maskURL(t.URL)
	}
	return v
}

func maskURL(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return ""
	}
	p := strings.Trim(u.Path, "/")
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		p = p[i+1:]
	}
	if len(p) > 4 {
		p = "…" + p[len(p)-4:]
	}
	return u.Host + " " + p
}

func (m *Module) handleOverview(w http.ResponseWriter, r *http.Request) error {
	chans, _ := m.channels.List()
	views := []ChannelView{}
	for _, ch := range chans {
		views = append(views, m.view(ch))
	}
	sort.Slice(views, func(i, j int) bool { return views[i].CreatedAt.Before(views[j].CreatedAt) })
	hist, _ := m.history.List()
	sort.Slice(hist, func(i, j int) bool { return hist[i].Time.After(hist[j].Time) })
	if len(hist) > 100 {
		hist = hist[:100]
	}
	if hist == nil {
		hist = []Entry{}
	}
	api.OK(w, map[string]any{"channels": views, "history": hist, "catalog": Catalog, "categories": Categories,
		"types": []string{TypeDiscord, TypeSlack, TypeTelegram, TypeNtfy, TypeWebhook, TypeEmail}})
	return nil
}

// ChannelInput creates or updates a channel.
type ChannelInput struct {
	Name        *string           `json:"name"`
	Type        string            `json:"type"`
	Settings    map[string]string `json:"settings"`
	Secrets     *secrets          `json:"secrets"`
	Categories  *[]string         `json:"categories"`
	MinSeverity *string           `json:"minSeverity"`
	Recoveries  *bool             `json:"recoveries"`
	Enabled     *bool             `json:"enabled"`
	// Quiet sets quiet hours; an empty start clears them.
	Quiet *QuietHours `json:"quiet"`
	// MailRelay (email channels): also send personal emails through it.
	MailRelay *bool `json:"mailRelay"`
}

var allowedSettings = map[string]bool{"chatId": true, "smtpHost": true, "smtpPort": true, "smtpUser": true, "smtpTls": true, "from": true, "to": true}

// apply validates in and applies it to ch (new or existing).
func (m *Module) apply(ch *Channel, in ChannelInput, isNew bool) error {
	if err := m.applyWith(ch, in, isNew, validate); err != nil {
		return err
	}
	if in.MailRelay != nil {
		if *in.MailRelay && ch.Type != TypeEmail {
			return api.BadRequest("only email channels can send personal emails")
		}
		ch.MailRelay = *in.MailRelay
	}
	return nil
}

// applyWith is apply with a type-specific check (personal channels have their own).
func (m *Module) applyWith(ch *Channel, in ChannelInput, isNew bool, check func(string, map[string]string, secrets) error) error {
	if isNew {
		switch in.Type {
		case TypeDiscord, TypeSlack, TypeTelegram, TypeNtfy, TypeWebhook, TypeEmail:
			ch.Type = in.Type
		default:
			return api.BadRequest("type must be discord, slack, telegram, ntfy, webhook or email")
		}
		ch.MinSeverity, ch.Recoveries, ch.Enabled = core.SeverityWarning, true, true
	}
	if in.Name != nil {
		ch.Name = strings.TrimSpace(*in.Name)
	}
	if ch.Name == "" {
		ch.Name = strings.ToUpper(ch.Type[:1]) + ch.Type[1:]
	}
	if len(ch.Name) > 60 {
		ch.Name = ch.Name[:60]
	}
	if in.Settings != nil {
		ch.Settings = map[string]string{}
		for k, v := range in.Settings {
			if allowedSettings[k] {
				ch.Settings[k] = strings.TrimSpace(v)
			}
		}
	}
	if in.Categories != nil {
		for _, c := range *in.Categories {
			if !contains(Categories, c) {
				return api.BadRequest("unknown category %q", c)
			}
		}
		ch.Categories = *in.Categories
	}
	if in.MinSeverity != nil {
		if _, ok := severityRank[*in.MinSeverity]; !ok {
			return api.BadRequest("minSeverity must be info, warning or critical")
		}
		ch.MinSeverity = *in.MinSeverity
	}
	if in.Recoveries != nil {
		ch.Recoveries = *in.Recoveries
	}
	if in.Quiet != nil {
		if in.Quiet.Start == "" {
			ch.Quiet = nil
		} else {
			q := *in.Quiet
			if err := q.validate(); err != nil {
				return api.BadRequest("quiet hours: %s", err.Error())
			}
			ch.Quiet = &q
		}
	}
	if in.Enabled != nil {
		ch.Enabled = *in.Enabled
	}
	cur, _ := m.target(*ch)
	s := secrets{URL: cur.URL, Token: cur.Token, Password: cur.Password, Signing: cur.Signing}
	if in.Secrets != nil {
		if in.Secrets.URL != "" {
			s.URL = strings.TrimSpace(in.Secrets.URL)
		}
		if in.Secrets.Token != "" {
			s.Token = strings.TrimSpace(in.Secrets.Token)
		}
		if in.Secrets.Password != "" {
			s.Password = in.Secrets.Password
		}
		if in.Secrets.Signing != "" {
			s.Signing = in.Secrets.Signing
		}
	}
	if err := check(ch.Type, ch.Settings, s); err != nil {
		return api.BadRequest("%s", err.Error())
	}
	b, _ := json.Marshal(s)
	sealed, err := m.c.Keys.Seal(b, []byte("notify:"+ch.ID))
	if err != nil {
		return err
	}
	ch.Secret = sealed
	return nil
}

func validate(typ string, set map[string]string, s secrets) error {
	httpsURL := func(prefixes ...string) error {
		u, err := url.Parse(s.URL)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return errors.New("enter the full URL, starting with https://")
		}
		if len(prefixes) == 0 {
			return nil
		}
		for _, p := range prefixes {
			if strings.HasPrefix(s.URL, p) {
				return nil
			}
		}
		return fmt.Errorf("that does not look like a %s webhook URL (%s…)", typ, prefixes[0])
	}
	switch typ {
	case TypeDiscord:
		return httpsURL("https://discord.com/api/webhooks/", "https://discordapp.com/api/webhooks/", "https://ptb.discord.com/api/webhooks/", "https://canary.discord.com/api/webhooks/")
	case TypeSlack:
		return httpsURL("https://hooks.slack.com/")
	case TypeNtfy, TypeWebhook:
		return httpsURL()
	case TypeTelegram:
		if s.Token == "" || set["chatId"] == "" {
			return errors.New("Telegram needs a bot token (from @BotFather) and a chat id")
		}
	case TypeEmail:
		if set["smtpHost"] == "" {
			return errors.New("enter the SMTP server")
		}
		if _, err := mail.ParseAddress(set["from"]); err != nil {
			return errors.New("enter a valid sender address")
		}
		n := 0
		for _, r := range strings.Split(set["to"], ",") {
			if r = strings.TrimSpace(r); r != "" {
				if _, err := mail.ParseAddress(r); err != nil {
					return fmt.Errorf("%q is not a valid email address", r)
				}
				n++
			}
		}
		if n == 0 {
			return errors.New("enter at least one recipient")
		}
		switch set["smtpTls"] {
		case "", "starttls", "tls", "none":
		default:
			return errors.New("encryption must be starttls, tls or none")
		}
	}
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

func (m *Module) handleCreate(w http.ResponseWriter, r *http.Request) error {
	var in ChannelInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	ch := Channel{ID: ids.New(), CreatedAt: time.Now().UTC(), CreatedBy: authz.From(r.Context()).UserID}
	if err := m.apply(&ch, in, true); err != nil {
		return err
	}
	if err := m.channels.Put(ch.ID, ch); err != nil {
		return err
	}
	m.c.Audit(r, "notify.channel_create", ch.Name, map[string]any{"type": ch.Type})
	api.JSON(w, http.StatusCreated, map[string]any{"channel": m.view(ch)})
	return nil
}

func (m *Module) handleUpdate(w http.ResponseWriter, r *http.Request) error {
	ch, ok, _ := m.channels.Get(chi.URLParam(r, "id"))
	if !ok {
		return api.ErrNotFound
	}
	var in ChannelInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if err := m.apply(&ch, in, false); err != nil {
		return err
	}
	if err := m.channels.Put(ch.ID, ch); err != nil {
		return err
	}
	m.c.Audit(r, "notify.channel_update", ch.Name, nil)
	api.OK(w, map[string]any{"channel": m.view(ch)})
	return nil
}

func (m *Module) handleDelete(w http.ResponseWriter, r *http.Request) error {
	ch, ok, _ := m.channels.Get(chi.URLParam(r, "id"))
	if !ok {
		return api.ErrNotFound
	}
	if err := m.channels.Delete(ch.ID); err != nil {
		return err
	}
	m.c.Audit(r, "notify.channel_delete", ch.Name, nil)
	api.OK(w, map[string]any{"ok": true})
	return nil
}

func testAlert() core.Alert {
	return core.Alert{Kind: "test", Severity: core.SeverityInfo, Title: "Test notification from Cloudify",
		Message: "If you can read this, notifications reach this channel.", Link: "/settings/notifications"}
}

func (m *Module) handleTest(w http.ResponseWriter, r *http.Request) error {
	ch, ok, _ := m.channels.Get(chi.URLParam(r, "id"))
	if !ok {
		return api.ErrNotFound
	}
	d := m.deliver(r.Context(), testAlert(), &ch)
	if len(d) == 1 && !d[0].OK {
		return api.E(http.StatusBadGateway, "delivery_failed", "%s", d[0].Error)
	}
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// handleTestUnsaved sends a test through settings that are not saved yet.
func (m *Module) handleTestUnsaved(w http.ResponseWriter, r *http.Request) error {
	var in ChannelInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	ch := Channel{ID: "test-" + ids.New()}
	if err := m.apply(&ch, in, true); err != nil {
		return err
	}
	t, err := m.target(ch)
	if err != nil {
		return err
	}
	if err := send(r.Context(), t, m.message(testAlert())); err != nil {
		return api.E(http.StatusBadGateway, "delivery_failed", "%s", err.Error())
	}
	api.OK(w, map[string]any{"ok": true})
	return nil
}
