package notify

import (
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/auth"
	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/store"
)

func TestIsPublic(t *testing.T) {
	for ip, want := range map[string]bool{
		"1.1.1.1": true, "2606:4700::1111": true,
		"127.0.0.1": false, "10.89.1.2": false, "192.168.1.1": false, "169.254.169.254": false, "100.64.0.1": false,
		"::1": false, "fd00::1": false, "fe80::1": false, "0.0.0.0": false, "::ffff:127.0.0.1": false, "203.0.113.5": false,
	} {
		if got := isPublic(net.ParseIP(ip)); got != want {
			t.Errorf("isPublic(%s) = %v", ip, got)
		}
	}
	if err := publicOnly("tcp", "127.0.0.1:443", nil); err == nil {
		t.Fatal("loopback dial allowed for personal channels")
	}
}

// tlsRecorder is a webhook receiver over HTTPS (personal webhooks need https).
type tlsRecorder struct {
	mu     sync.Mutex
	bodies []string
	srv    *httptest.Server
}

func (r *tlsRecorder) got() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.bodies...)
}

func newTLSRecorder(t *testing.T) *tlsRecorder {
	r := &tlsRecorder{}
	r.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.bodies = append(r.bodies, string(b))
		r.mu.Unlock()
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func TestPersonalChannels(t *testing.T) {
	allowPrivate = true
	tr := publicClient.Transport.(*http.Transport)
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	t.Cleanup(func() { allowPrivate, tr.TLSClientConfig = false, nil })
	e := newEnv(t)
	am := e.c.Module("auth").(*auth.Module)
	ann, _ := am.CreateUser(auth.CreateUserInput{Username: "ann", Password: "supersecret123",
		Grants: []authz.Grant{{Action: "pods.view", Resource: "project:shop"}}})
	_, annTok, _ := am.CreatePAT(ann.ID, "t", time.Hour, nil)
	authz.SetParents(func(res string) []string {
		if res == "pod:web" {
			return []string{"project:shop/production", "project:shop"}
		}
		return nil
	})
	t.Cleanup(func() { authz.SetParents(func(string) []string { return nil }) })
	annEnv := *e
	annEnv.tok = annTok

	// Plain http and private-network targets are refused for personal channels.
	if st, _ := annEnv.call(t, "POST", "/my/notifications", map[string]any{"type": "webhook", "secrets": map[string]string{"url": "http://example.com/x"}}); st != 400 {
		t.Fatalf("http webhook accepted: %d", st)
	}
	if st, _ := annEnv.call(t, "POST", "/my/notifications", map[string]any{"type": "email", "settings": map[string]string{"to": "ann@example.com"}}); st != 400 {
		t.Fatalf("email accepted without a mail server: %d", st)
	}
	rec := newTLSRecorder(t)
	st, out := annEnv.call(t, "POST", "/my/notifications", map[string]any{"type": "webhook", "name": "mine", "minSeverity": "info", "secrets": map[string]string{"url": rec.srv.URL}})
	if st != 201 {
		t.Fatalf("create: %d %v", st, out)
	}
	id := out["channel"].(map[string]any)["id"].(string)
	if st, _ := annEnv.call(t, "POST", "/my/notifications/"+id+"/test", nil); st != 200 || len(rec.got()) != 1 {
		t.Fatalf("test send: %d %v", st, rec.got())
	}
	// The owner sees only their own channels here, and admins' lists do not
	// include personal ones.
	if st, out := e.call(t, "GET", "/my/notifications", nil); st != 200 || len(out["channels"].([]any)) != 0 {
		t.Fatalf("another user sees ann's channel: %v", out)
	}
	if st, _ := e.call(t, "DELETE", "/my/notifications/"+id, nil); st != 404 {
		t.Fatalf("another user deleted ann's channel: %d", st)
	}

	ctx := t.Context()
	e.m.deliverPersonal(ctx, core.Alert{Kind: "pod.crashed", Severity: "warning", Title: "web crashed", Resource: "pod:web"})
	e.m.deliverPersonal(ctx, core.Alert{Kind: "pod.crashed", Severity: "warning", Title: "secret-pod crashed", Resource: "pod:other"})
	e.m.deliverPersonal(ctx, core.Alert{Kind: "node.offline", Severity: "critical", Title: "server down", Resource: "node:n2"})
	e.m.deliverPersonal(ctx, core.Alert{Kind: "backup.failed", Severity: "warning", Title: "backups failing"})
	got := rec.got()
	if len(got) != 2 || !strings.Contains(got[1], "web crashed") {
		t.Fatalf("ann should get only the alert about her pod: %q", got)
	}

	// A pod filter narrows it further.
	if st, _ := annEnv.call(t, "PATCH", "/my/notifications/"+id, map[string]any{"pods": []string{"api"}}); st != 200 {
		t.Fatal("patch")
	}
	e.m.deliverPersonal(ctx, core.Alert{Kind: "pod.crashed", Severity: "warning", Title: "web crashed again", Resource: "pod:web"})
	if len(rec.got()) != 2 {
		t.Fatal("pod filter ignored")
	}
	_, _ = annEnv.call(t, "PATCH", "/my/notifications/"+id, map[string]any{"pods": []string{}})

	// An alert raised by a server on an older version (it writes only the
	// history entry) is delivered by this server.
	nm := e.c.Module("nodes").(*nodes.Module)
	_ = nm.Collection().Put("n0", nodes.Node{ID: "n0", Name: "old", SubnetIndex: 2, LastSeen: time.Now()})
	_ = nm.Collection().Put("n1", nodes.Node{ID: "n1", Name: "srv1", SubnetIndex: 1, LastSeen: time.Now(), Features: nodes.Features})
	entry := Entry{ID: "e-old-1", Time: time.Now().UTC(), Kind: "pod.crashed", Category: "pods", Severity: "warning", Title: "web crashed on old", Node: "old", Resource: "pod:web", Deliveries: []Delivery{}}
	var changes []store.Change
	raw, _ := json.Marshal(entry)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	for f, v := range fields {
		changes = append(changes, store.Change{Col: "notify_log", ID: entry.ID, Field: f, Value: v, HLC: e.c.Store.Clock().Now(), Origin: "n0"})
	}
	if _, err := e.c.Store.Apply(changes); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(rec.got()) < 3 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if g := rec.got(); len(g) != 3 || !strings.Contains(g[2], "web crashed on old") {
		t.Fatalf("alert from an older server not bridged: %q", g)
	}
}
