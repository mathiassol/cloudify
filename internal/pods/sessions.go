package pods

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/store"
)

// Session is a live SSH or web-terminal session into a pod (replicated so
// every server can show all of them).
type Session struct {
	ID        string    `json:"id"`
	Pod       string    `json:"pod"`
	Kind      string    `json:"kind"` // ssh | terminal
	UserID    string    `json:"userId,omitempty"`
	Username  string    `json:"username,omitempty"`
	From      string    `json:"from,omitempty"`
	Node      string    `json:"node"`
	StartedAt time.Time `json:"startedAt"`
}

func (m *Module) sessionsCol() store.Collection[Session] {
	return store.NewCollection[Session](m.c.Store, "pod_sessions")
}

// beginSession records a session and returns its end function; it also
// writes an audit entry.
func (m *Module) beginSession(r *http.Request, pod, kind string) func() {
	s := Session{ID: ids.New(), Pod: pod, Kind: kind, From: requestIP(r), Node: m.c.NodeID, StartedAt: time.Now().UTC()}
	if p := authz.From(r.Context()); p != nil {
		s.UserID, s.Username = p.UserID, p.Username
	}
	col := m.sessionsCol()
	_ = col.Put(s.ID, s)
	m.c.Audit(r, "pod."+kind, pod, map[string]any{"from": s.From})
	return func() { _ = col.Delete(s.ID) }
}

// clearStaleSessions removes sessions left by a previous run of this node.
func (m *Module) clearStaleSessions() {
	col := m.sessionsCol()
	l, _ := col.FindBy("node", m.c.NodeID)
	for _, s := range l {
		_ = col.Delete(s.ID)
	}
}

// Sessions lists live pod sessions on every server, newest first.
func (m *Module) Sessions() []Session {
	l, _ := m.sessionsCol().List()
	sort.Slice(l, func(i, j int) bool { return l[i].StartedAt.After(l[j].StartedAt) })
	return l
}

// SSHHostFingerprint is the fingerprint of the pod SSH gateway's host key
// (the same on every server), shown so users can verify it.
func (m *Module) SSHHostFingerprint() string {
	s, err := m.hostSigner()
	if err != nil {
		return ""
	}
	return ssh.FingerprintSHA256(s.PublicKey())
}

func requestIP(r *http.Request) string {
	if ip := r.Header.Get("CF-Connecting-IP"); ip != "" {
		return ip
	}
	if xf := r.Header.Get("X-Forwarded-For"); xf != "" {
		return strings.TrimSpace(strings.Split(xf, ",")[0])
	}
	host := r.RemoteAddr
	if i := strings.LastIndexByte(host, ':'); i > 0 {
		host = host[:i]
	}
	return strings.Trim(host, "[]")
}
