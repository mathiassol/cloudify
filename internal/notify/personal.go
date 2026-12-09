package notify

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/store"
)

// Personal is a channel someone set up for themselves. It receives alerts
// about what its owner may see, optionally narrowed to some projects or pods.
// Personal channels live in their own collection, so servers on older
// versions never deliver them (they would not check what the owner may see).
type Personal struct {
	Channel
	Owner    string   `json:"owner"`
	Projects []string `json:"projects,omitempty"`
	Pods     []string `json:"pods,omitempty"`
}

// PersonalInput creates or changes a personal channel.
type PersonalInput struct {
	ChannelInput
	Projects *[]string `json:"projects"`
	Pods     *[]string `json:"pods"`
}

// principals finds the current permissions of a user (the auth module).
type principals interface {
	PrincipalForUser(id string) (*authz.Principal, bool)
}

var personalTypes = []string{TypeEmail, TypeTelegram, TypeNtfy, TypeDiscord, TypeSlack, TypeWebhook}

func (m *Module) personal() store.Collection[Personal] {
	return store.NewCollection[Personal](m.c.Store, "notify_personal")
}

// visibleTo reports whether an alert is about something p may see.
func visibleTo(p *authz.Principal, a core.Alert) bool {
	switch {
	case strings.HasPrefix(a.Resource, "pod:"):
		return p.Can("pods.view", a.Resource)
	case strings.HasPrefix(a.Resource, "node:"):
		return p.Can("nodes.view", "*")
	default: // cluster-wide: backups, updates, disks, SSH keys
		return p.Can(ActManage, "*")
	}
}

// inScope applies a personal channel's project and pod filters.
func (m *Module) inScope(ch Personal, a core.Alert) bool {
	if len(ch.Projects) == 0 && len(ch.Pods) == 0 {
		return true
	}
	pod, ok := strings.CutPrefix(a.Resource, "pod:")
	if !ok {
		return false
	}
	if contains(ch.Pods, pod) {
		return true
	}
	if len(ch.Projects) > 0 {
		var doc struct {
			Project string `json:"project"`
		}
		if raw, ok, _ := m.c.Store.GetRaw("pods", pod); ok && json.Unmarshal(raw, &doc) == nil && doc.Project != "" {
			return contains(ch.Projects, doc.Project)
		}
	}
	return false
}

// deliverPersonal sends a to every personal channel that wants it.
func (m *Module) deliverPersonal(ctx context.Context, a core.Alert) {
	if a.Kind == "test" || m.users == nil {
		return
	}
	all, _ := m.personal().List()
	msg := m.message(a)
	var wg sync.WaitGroup
	for _, ch := range all {
		if !ch.matches(a) || (a.Severity != core.SeverityCritical && ch.Quiet.Active(time.Now())) || !m.inScope(ch, a) {
			continue
		}
		p, ok := m.users.PrincipalForUser(ch.Owner)
		if !ok || !visibleTo(p, a) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := m.sendPersonal(ctx, ch, msg, false)
			if err != nil {
				m.log.Warn("personal notification not delivered", "channel", ch.ID, "kind", a.Kind, "err", err)
				_ = m.personal().Patch(ch.ID, map[string]any{"lastError": err.Error()})
			} else {
				_ = m.personal().Patch(ch.ID, map[string]any{"lastSentAt": time.Now().UTC(), "lastError": ""})
			}
		}()
	}
	wg.Wait()
}

func (m *Module) sendPersonal(ctx context.Context, ch Personal, msg Message, once bool) error {
	t, err := m.personalTarget(ch)
	if err != nil {
		return err
	}
	ctx = publicOnlyCtx(ctx)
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

// mailRelay is the email channel that sends personal emails, if any.
func (m *Module) mailRelay() (Channel, bool) {
	l, _ := m.channels.List()
	sort.Slice(l, func(i, j int) bool { return l[i].ID < l[j].ID })
	for _, ch := range l {
		if ch.Type == TypeEmail && ch.MailRelay && ch.Enabled {
			return ch, true
		}
	}
	return Channel{}, false
}

func (m *Module) personalTarget(ch Personal) (target, error) {
	t, err := m.target(ch.Channel)
	if err != nil {
		return t, err
	}
	switch ch.Type {
	case TypeTelegram:
		t.URL = "" // always the real Bot API
	case TypeEmail:
		relay, ok := m.mailRelay()
		if !ok {
			return t, errors.New("no email server is set up for personal notifications (an admin turns it on for an email channel)")
		}
		rt, err := m.target(relay)
		if err != nil {
			return t, err
		}
		rt.To = t.To
		return rt, nil
	}
	return t, nil
}

// validatePersonal checks a personal channel's settings.
func validatePersonal(typ string, set map[string]string, s secrets) error {
	switch typ {
	case TypeEmail:
		to := strings.TrimSpace(set["to"])
		if a, err := mail.ParseAddress(to); err != nil || a.Address != to {
			return errors.New("enter one email address")
		}
		return nil
	case TypeDiscord, TypeSlack, TypeNtfy, TypeWebhook:
		if u, err := url.Parse(s.URL); err != nil || u.Scheme != "https" {
			return errors.New("enter the full URL, starting with https://")
		}
	}
	return validate(typ, set, s)
}

func (m *Module) applyPersonal(ch *Personal, in PersonalInput, isNew bool) error {
	if isNew && !contains(personalTypes, in.Type) {
		return api.BadRequest("type must be email, telegram, ntfy, discord, slack or webhook")
	}
	if isNew && in.Type == TypeEmail {
		if _, ok := m.mailRelay(); !ok {
			return api.BadRequest("email is not available: no email server is set up for personal notifications yet")
		}
	}
	// Only the settings personal channels use.
	if in.Settings != nil {
		keep := map[string]string{}
		for _, k := range []string{"to", "chatId"} {
			if v, ok := in.Settings[k]; ok {
				keep[k] = v
			}
		}
		in.Settings = keep
	}
	if in.Secrets != nil {
		in.Secrets.Password = ""
		if in.Type == TypeTelegram || ch.Type == TypeTelegram {
			in.Secrets.URL = ""
		}
	}
	in.MailRelay = nil
	if err := m.applyWith(&ch.Channel, in.ChannelInput, isNew, validatePersonal); err != nil {
		return err
	}
	if in.Projects != nil {
		ch.Projects = clean(*in.Projects)
	}
	if in.Pods != nil {
		ch.Pods = clean(*in.Pods)
	}
	return nil
}

func clean(l []string) []string {
	var out []string
	for _, s := range l {
		if s = strings.TrimSpace(s); s != "" && !contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// bridge delivers personal notifications for alerts that servers on older
// versions raised: they only write the history entry. The online server
// with the lowest id among those that know personal channels does it.
func (m *Module) bridge(ctx context.Context) {
	ch, unsub := m.c.Store.Subscribe()
	defer unsub()
	for {
		select {
		case <-ctx.Done():
			return
		case c, ok := <-ch:
			if !ok {
				return
			}
			if c.Col != "notify_log" || c.Field != "kind" || c.Origin == m.c.NodeID {
				continue
			}
			origin, ok := m.nodes.Get(c.Origin)
			if !ok || origin.Has(nodes.FeaturePersonalNotify) || !m.bridgeResponsible() {
				continue
			}
			e, ok, _ := m.history.Get(c.ID)
			if !ok || time.Since(e.Time) > 10*time.Minute || !m.once("personal:"+e.ID) {
				continue
			}
			a := core.Alert{Kind: e.Kind, Severity: e.Severity, Title: e.Title, Message: e.Message, Resolved: e.Resolved, Resource: e.Resource, Link: e.Link}
			go m.deliverPersonal(ctx, a)
		}
	}
}

func (m *Module) bridgeResponsible() bool {
	lowest := m.c.NodeID
	for _, n := range m.nodes.List() {
		if n.ID != m.c.NodeID && n.ID < lowest && n.Has(nodes.FeaturePersonalNotify) && m.nodes.IsOnline(n.ID) {
			lowest = n.ID
		}
	}
	return lowest == m.c.NodeID
}

// ---- API (/my/notifications: each person's own channels) ----

func (m *Module) personalRoutes(r chi.Router) {
	r.Route("/my/notifications", func(r chi.Router) {
		r.Use(authz.Authenticated)
		r.Get("/", api.Handler(m.handleMine))
		r.Post("/", api.Handler(m.handleMineCreate))
		r.Patch("/{id}", api.Handler(m.handleMineUpdate))
		r.Delete("/{id}", api.Handler(m.handleMineDelete))
		r.Post("/{id}/test", api.Handler(m.handleMineTest))
	})
}

// PersonalView masks the channel's secrets.
type PersonalView struct {
	ChannelView
	Projects []string `json:"projects,omitempty"`
	Pods     []string `json:"pods,omitempty"`
}

func (m *Module) personalView(ch Personal) PersonalView {
	v := PersonalView{ChannelView: m.view(ch.Channel), Projects: ch.Projects, Pods: ch.Pods}
	v.MailRelay = false
	return v
}

func (m *Module) mine(r *http.Request, id string) (Personal, error) {
	ch, ok, _ := m.personal().Get(id)
	if !ok || ch.Owner != authz.From(r.Context()).UserID {
		return Personal{}, api.ErrNotFound
	}
	return ch, nil
}

func (m *Module) handleMine(w http.ResponseWriter, r *http.Request) error {
	me := authz.From(r.Context()).UserID
	l, _ := m.personal().FindBy("owner", me)
	sort.Slice(l, func(i, j int) bool { return l[i].CreatedAt.Before(l[j].CreatedAt) })
	out := []PersonalView{}
	for _, ch := range l {
		out = append(out, m.personalView(ch))
	}
	types := personalTypes
	if _, ok := m.mailRelay(); !ok {
		types = types[1:]
	}
	api.OK(w, map[string]any{"channels": out, "types": types, "catalog": Catalog, "categories": Categories})
	return nil
}

func (m *Module) handleMineCreate(w http.ResponseWriter, r *http.Request) error {
	var in PersonalInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	me := authz.From(r.Context()).UserID
	if l, _ := m.personal().FindBy("owner", me); len(l) >= 10 {
		return api.BadRequest("you have 10 personal channels already")
	}
	ch := Personal{Channel: Channel{ID: ids.New(), CreatedAt: time.Now().UTC(), CreatedBy: me}, Owner: me}
	if err := m.applyPersonal(&ch, in, true); err != nil {
		return err
	}
	if err := m.personal().Put(ch.ID, ch); err != nil {
		return err
	}
	m.c.Audit(r, "notify.personal_create", ch.Name, map[string]any{"type": ch.Type})
	api.JSON(w, http.StatusCreated, map[string]any{"channel": m.personalView(ch)})
	return nil
}

func (m *Module) handleMineUpdate(w http.ResponseWriter, r *http.Request) error {
	ch, err := m.mine(r, chi.URLParam(r, "id"))
	if err != nil {
		return err
	}
	var in PersonalInput
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	in.Type = ch.Type
	if err := m.applyPersonal(&ch, in, false); err != nil {
		return err
	}
	if err := m.personal().Put(ch.ID, ch); err != nil {
		return err
	}
	api.OK(w, map[string]any{"channel": m.personalView(ch)})
	return nil
}

func (m *Module) handleMineDelete(w http.ResponseWriter, r *http.Request) error {
	ch, err := m.mine(r, chi.URLParam(r, "id"))
	if err != nil {
		return err
	}
	if err := m.personal().Delete(ch.ID); err != nil {
		return err
	}
	api.OK(w, map[string]any{"ok": true})
	return nil
}

func (m *Module) handleMineTest(w http.ResponseWriter, r *http.Request) error {
	ch, err := m.mine(r, chi.URLParam(r, "id"))
	if err != nil {
		return err
	}
	a := testAlert()
	a.Link = "/account"
	if err := m.sendPersonal(r.Context(), ch, m.message(a), true); err != nil {
		_ = m.personal().Patch(ch.ID, map[string]any{"lastError": err.Error()})
		return api.E(http.StatusBadGateway, "delivery_failed", "%s", err.Error())
	}
	_ = m.personal().Patch(ch.ID, map[string]any{"lastSentAt": time.Now().UTC(), "lastError": ""})
	api.OK(w, map[string]any{"ok": true})
	return nil
}
