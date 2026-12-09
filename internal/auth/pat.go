package auth

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/store"
)

// CreatePAT mints a token for user and returns (record, plaintext token).
func (m *Module) CreatePAT(userID, name string, ttl time.Duration, grants []authz.Grant) (*PAT, string, error) {
	id := ids.New()
	secret := ids.Random(24)
	pat := PAT{ID: id, UserID: userID, Name: truncate(strings.TrimSpace(name), 80), Hash: sha(secret), CreatedAt: m.now().UTC(), Grants: normGrants(grants)}
	if len(pat.Grants) == 0 {
		pat.Grants = nil
	}
	if ttl > 0 {
		exp := m.now().UTC().Add(ttl)
		pat.ExpiresAt = &exp
	}
	if err := m.pats.Put(id, pat); err != nil {
		return nil, "", err
	}
	return &pat, PATPrefix + id + "_" + secret, nil
}

type patView struct {
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	CreatedAt  time.Time     `json:"createdAt"`
	ExpiresAt  *time.Time    `json:"expiresAt,omitempty"`
	LastUsedAt *time.Time    `json:"lastUsedAt,omitempty"`
	Grants     []authz.Grant `json:"grants,omitempty"`
	Current    bool          `json:"current"`
}

func (m *Module) handleTokenList(w http.ResponseWriter, r *http.Request) error {
	p := authz.From(r.Context())
	l, err := m.pats.FindBy("userId", p.UserID)
	if err != nil {
		return err
	}
	out := []patView{}
	for _, t := range l {
		if t.Revoked {
			continue
		}
		v := patView{ID: t.ID, Name: t.Name, CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt, Grants: t.Grants, Current: t.ID == p.TokenID}
		if !t.LastUsedAt.IsZero() {
			x := t.LastUsedAt
			v.LastUsedAt = &x
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	api.OK(w, map[string]any{"tokens": out})
	return nil
}

func (m *Module) handleTokenCreate(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name          string        `json:"name"`
		ExpiresInDays int           `json:"expiresInDays"`
		Grants        []authz.Grant `json:"grants"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	p := authz.From(r.Context())
	if p.TokenID != "" {
		return api.E(http.StatusForbidden, "forbidden", "tokens cannot mint other tokens; use the console")
	}
	if in.Name == "" {
		return api.BadRequest("name is required")
	}
	if err := checkDelegation(p, normGrants(in.Grants)); err != nil {
		return err
	}
	pat, tok, err := m.CreatePAT(p.UserID, in.Name, time.Duration(in.ExpiresInDays)*24*time.Hour, in.Grants)
	if err != nil {
		return err
	}
	m.Audit(r, "tokens.created", pat.Name, nil)
	api.JSON(w, http.StatusCreated, map[string]any{"token": tok, "id": pat.ID})
	return nil
}

func (m *Module) handleTokenRevoke(w http.ResponseWriter, r *http.Request) error {
	p := authz.From(r.Context())
	t, err := m.pats.MustGet(chi.URLParam(r, "id"))
	if err != nil || (t.UserID != p.UserID && !p.Can(ActUsersManage, "*")) {
		return api.ErrNotFound
	}
	if err := m.pats.Patch(t.ID, map[string]any{"revoked": true}); err != nil {
		return err
	}
	m.Audit(r, "tokens.revoked", t.Name, nil)
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// ---- device flow (CLI login) ----

// DeviceStartResponse is returned to the CLI.
type DeviceStartResponse struct {
	DeviceCode      string `json:"deviceCode"`
	UserCode        string `json:"userCode"`
	VerificationURL string `json:"verificationUrl"`
	Interval        int    `json:"interval"`
	ExpiresIn       int    `json:"expiresIn"`
}

func (m *Module) handleDeviceStart(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		ClientName string `json:"clientName"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	if m.throttle.blocked("device|"+clientIP(r), m.now()) {
		return errThrottled
	}
	m.throttle.fail("device|"+clientIP(r), m.now()) // counts starts; 5 per 15 min per IP
	code := ids.Secret("cfy_dev_", 24)
	d := DeviceCode{ID: sha(code), UserCode: ids.Short(), ClientName: truncate(in.ClientName, 80), Status: "pending",
		CreatedAt: m.now().UTC(), ExpiresAt: m.now().UTC().Add(10 * time.Minute), IP: clientIP(r)}
	if d.ClientName == "" {
		d.ClientName = "cloudify CLI"
	}
	if err := m.devices.Put(d.ID, d); err != nil {
		return err
	}
	api.OK(w, DeviceStartResponse{DeviceCode: code, UserCode: d.UserCode, VerificationURL: BaseURL(r) + "/device?code=" + d.UserCode, Interval: 2, ExpiresIn: 600})
	return nil
}

func (m *Module) handleDevicePoll(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		DeviceCode string `json:"deviceCode"`
	}
	if err := api.Decode(r, &in); err != nil {
		return err
	}
	d, ok, _ := m.devices.Get(sha(in.DeviceCode))
	if !ok || m.now().After(d.ExpiresAt) {
		return api.E(http.StatusGone, "expired", "login request expired; run login again")
	}
	switch d.Status {
	case "pending":
		// 400 like RFC 8628 (a 2xx made v0.1.2 CLIs take the reply as the token).
		return api.E(http.StatusBadRequest, "authorization_pending", "waiting for approval in the console")
	case "denied":
		return api.E(http.StatusForbidden, "denied", "login was denied")
	case "consumed":
		return api.E(http.StatusGone, "expired", "token already issued")
	}
	tok, err := m.keys.Open(d.TokenSeal, []byte("device:"+d.ID))
	if err != nil {
		return err
	}
	if err := m.devices.Patch(d.ID, map[string]any{"status": "consumed", "tokenSeal": nil}); err != nil {
		return err
	}
	u, _ := m.users.MustGet(d.UserID)
	v := m.view(&u)
	api.OK(w, map[string]any{"token": string(tok), "user": v})
	return nil
}

func (m *Module) deviceByUserCode(code string) (*DeviceCode, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	l, err := m.devices.FindBy("userCode", code)
	if err != nil {
		return nil, err
	}
	for _, d := range l {
		if d.Status == "pending" && m.now().Before(d.ExpiresAt) {
			return &d, nil
		}
	}
	return nil, api.E(http.StatusNotFound, "not_found", "no pending login with that code")
}

func (m *Module) handleDeviceInfo(w http.ResponseWriter, r *http.Request) error {
	d, err := m.deviceByUserCode(chi.URLParam(r, "code"))
	if err != nil {
		return err
	}
	api.OK(w, map[string]any{"userCode": d.UserCode, "clientName": d.ClientName, "ip": d.IP, "createdAt": d.CreatedAt})
	return nil
}

func (m *Module) handleDeviceApprove(w http.ResponseWriter, r *http.Request) error {
	p := authz.From(r.Context())
	if p.TokenID != "" {
		return api.E(http.StatusForbidden, "forbidden", "approve logins from the console")
	}
	d, err := m.deviceByUserCode(chi.URLParam(r, "code"))
	if err != nil {
		return err
	}
	name := d.ClientName + " (" + m.now().Format("2006-01-02") + ")"
	pat, tok, err := m.CreatePAT(p.UserID, name, 0, nil)
	if err != nil {
		return err
	}
	sealed, err := m.keys.Seal([]byte(tok), []byte("device:"+d.ID))
	if err != nil {
		return err
	}
	if err := m.devices.Patch(d.ID, map[string]any{"status": "approved", "userId": p.UserID, "tokenId": pat.ID, "tokenSeal": sealed}); err != nil {
		return err
	}
	m.Audit(r, "auth.device_approved", d.ClientName, map[string]any{"ip": d.IP})
	api.OK(w, map[string]any{"ok": true})
	return nil
}

func (m *Module) handleDeviceDeny(w http.ResponseWriter, r *http.Request) error {
	if authz.From(r.Context()).TokenID != "" {
		return api.E(http.StatusForbidden, "forbidden", "deny logins from the console")
	}
	d, err := m.deviceByUserCode(chi.URLParam(r, "code"))
	if err != nil {
		return err
	}
	if err := m.devices.Patch(d.ID, map[string]any{"status": "denied"}); err != nil {
		return err
	}
	api.OK(w, map[string]any{"ok": true})
	return nil
}

// ---- audit ----

// auditFilter selects audit entries (query parameters of GET /audit).
type auditFilter struct {
	since, until time.Time
	actor        string // username
	action       string // exact, or a prefix ending in "."
	target       string // exact, or "project:<p>" for the project and its pods
	q            string // free text in action, target, actor and details
}

func parseAuditFilter(r *http.Request) (auditFilter, error) {
	q := r.URL.Query()
	f := auditFilter{actor: q.Get("actor"), action: q.Get("action"), target: q.Get("target"), q: strings.ToLower(q.Get("q"))}
	for _, p := range []struct {
		key string
		dst *time.Time
	}{{"since", &f.since}, {"until", &f.until}} {
		if v := q.Get(p.key); v != "" {
			t, err := parseWhen(v, time.Now())
			if err != nil {
				return f, api.BadRequest("%s: %v", p.key, err)
			}
			*p.dst = t
		}
	}
	return f, nil
}

// parseWhen accepts RFC 3339, a date (2026-12-01) or a duration ago (24h, 7d).
func parseWhen(v string, now time.Time) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, nil
	}
	if t, err := time.Parse("2006-01-02", v); err == nil {
		return t, nil
	}
	s := strings.TrimSuffix(strings.TrimSpace(v), " ago")
	if days, ok := strings.CutSuffix(s, "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n >= 0 {
			return now.Add(-time.Duration(n) * 24 * time.Hour), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return now.Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("use a time like 2026-12-01, 2026-12-01T10:00:00Z, 24h or 7d")
}

func (f auditFilter) match(e AuditEntry, podProject func(string) string) bool {
	if !f.since.IsZero() && e.Time.Before(f.since) {
		return false
	}
	if !f.until.IsZero() && !e.Time.Before(f.until) {
		return false
	}
	if f.actor != "" && !strings.EqualFold(e.Actor, f.actor) {
		return false
	}
	if f.action != "" && e.Action != f.action && !(strings.HasSuffix(f.action, ".") && strings.HasPrefix(e.Action, f.action)) {
		return false
	}
	if f.target != "" && e.Target != f.target {
		project, ok := strings.CutPrefix(f.target, "project:")
		inProject := ok && (strings.HasPrefix(e.Target, f.target+"/") ||
			(strings.HasPrefix(e.Target, "pod:") && podProject(strings.TrimPrefix(e.Target, "pod:")) == project))
		if !inProject {
			return false
		}
	}
	if f.q != "" {
		b, _ := json.Marshal(e.Details)
		hay := strings.ToLower(e.Action + " " + e.Target + " " + e.Actor + " " + string(b))
		if !strings.Contains(hay, f.q) {
			return false
		}
	}
	return true
}

// handleAuditList lists audit entries, newest first. ?format=csv or ndjson
// downloads them (up to 100 000), for archiving or a SIEM.
func (m *Module) handleAuditList(w http.ResponseWriter, r *http.Request) error {
	f, err := parseAuditFilter(r)
	if err != nil {
		return err
	}
	format := r.URL.Query().Get("format")
	maxLimit := 1000
	if format != "" {
		maxLimit = 100000
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > maxLimit {
		limit = 200
		if format != "" {
			limit = maxLimit
		}
	}
	// Read pods before the audit query: the store may have one connection.
	projects := map[string]string{}
	if f.target != "" {
		type podDoc struct {
			Name    string `json:"name"`
			Project string `json:"project"`
		}
		l, _ := store.NewCollection[podDoc](m.c.Store, "pods").List()
		for _, p := range l {
			projects[p.Name] = p.Project
		}
	}
	podProject := func(pod string) string { return projects[pod] }
	rows, err := m.c.Store.DB().Query(`SELECT json FROM docs WHERE col=? AND deleted=0 ORDER BY id DESC`, colAudit)
	if err != nil {
		return err
	}
	defer rows.Close()
	out := []AuditEntry{}
	for rows.Next() && len(out) < limit {
		var b []byte
		if err := rows.Scan(&b); err != nil {
			return err
		}
		var e AuditEntry
		if jsonUnmarshal(b, &e) != nil {
			continue
		}
		// Ids sort by time: stop well past the start (servers' clocks differ a little).
		if !f.since.IsZero() && e.Time.Before(f.since.Add(-10*time.Minute)) {
			break
		}
		if f.match(e, podProject) {
			out = append(out, e)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	name := "cloudify-audit-" + time.Now().UTC().Format("20060102-150405")
	switch format {
	case "":
		api.OK(w, map[string]any{"entries": out})
	case "ndjson":
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.ndjson"`)
		enc := json.NewEncoder(w)
		for _, e := range out {
			_ = enc.Encode(e)
		}
	case "csv":
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.csv"`)
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"time", "actor", "action", "target", "ip", "node", "severity", "details"})
		for _, e := range out {
			d := ""
			if len(e.Details) > 0 {
				b, _ := json.Marshal(e.Details)
				d = string(b)
			}
			row := []string{e.Time.UTC().Format(time.RFC3339), e.Actor, e.Action, e.Target, e.IP, e.Node, e.Severity, d}
			for i := range row {
				row[i] = csvSafe(row[i])
			}
			_ = cw.Write(row)
		}
		cw.Flush()
	default:
		return api.BadRequest("format must be csv or ndjson")
	}
	return nil
}

// csvSafe keeps spreadsheet apps from running a cell as a formula.
func csvSafe(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// ---- username conflict resolution ----

// conflictLoop watches user changes and resolves duplicate usernames that can
// appear when two partitioned nodes create the same name. The account whose
// username field has the earliest (HLC, origin) keeps it; every node computes
// the same answer, so concurrent renames converge.
func (m *Module) conflictLoop(ctx context.Context) {
	ch, cancel := m.c.Store.Subscribe()
	defer cancel()
	m.ResolveUsernameConflicts()
	for {
		select {
		case <-ctx.Done():
			return
		case c, ok := <-ch:
			if !ok {
				return
			}
			if c.Col == colUsers && c.Field == "username" {
				m.ResolveUsernameConflicts()
			}
		}
	}
}

// ResolveUsernameConflicts renames losers of duplicate usernames.
func (m *Module) ResolveUsernameConflicts() {
	users, err := m.users.List()
	if err != nil {
		return
	}
	byName := map[string][]User{}
	for _, u := range users {
		byName[u.Username] = append(byName[u.Username], u)
	}
	for name, group := range byName {
		if len(group) < 2 {
			continue
		}
		type ranked struct {
			u User
			h store.HLC
			o string
		}
		rs := make([]ranked, 0, len(group))
		for _, u := range group {
			h, o, _ := m.c.Store.FieldHLC(colUsers, u.ID, "username")
			rs = append(rs, ranked{u, h, o})
		}
		sort.Slice(rs, func(i, j int) bool { return store.After(rs[j].h, rs[j].o, rs[i].h, rs[i].o) })
		for _, loser := range rs[1:] {
			if loser.u.Owner {
				continue // never rename the owner; owner is only created once at setup
			}
			newName := name + "-" + loser.u.ID[:4]
			_ = m.users.Patch(loser.u.ID, map[string]any{"username": newName, "renamedFrom": name})
			m.Audit(nil, "users.renamed_conflict", newName, map[string]any{"from": name})
		}
	}
}
