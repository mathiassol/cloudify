package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/auth"
	"github.com/mathiassol/cloudify/internal/cluster"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/nodes"
)

func keysOf(tn *testNode) *keyring.Keyring { return tn.n.Core.Keys }

func gen(tn *testNode) int { g, _ := keysOf(tn).Current(); return g }

func rotationOf(tn *testNode) cluster.KeyRotationStatus {
	return tn.n.Core.Module("cluster").(*cluster.Module).KeyStatus()
}

func nodeRec(tn *testNode, id string) nodes.Node {
	n, _ := tn.n.Core.Module("nodes").(*nodes.Module).Get(id)
	return n
}

func sealedField(t *testing.T, tn *testNode, col, id, field string) string {
	t.Helper()
	raw, ok, _ := tn.n.Core.Store.GetRaw(col, id)
	if !ok {
		return ""
	}
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	s, _ := doc[field].(string)
	return s
}

// login signs in over HTTP and returns the session cookie.
func login(t *testing.T, tn *testNode, user, pass string) *http.Cookie {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"username": user, "password": pass})
	resp, err := http.Post("http://"+tn.cfg.Listen+"/api/v1/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	for _, c := range resp.Cookies() {
		if c.Name == auth.SessionCookie {
			return c
		}
	}
	t.Fatalf("login %s: HTTP %d, no session cookie", user, resp.StatusCode)
	return nil
}

func signedIn(t *testing.T, tn *testNode, c *http.Cookie) bool {
	t.Helper()
	req, _ := http.NewRequest("GET", "http://"+tn.cfg.Listen+"/api/v1/auth/me", nil)
	req.AddCookie(c)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func TestMasterKeyRotation(t *testing.T) {
	if testing.Short() {
		t.Skip("cluster integration test")
	}
	cluster.RotationSettle = 300 * time.Millisecond
	a := startNode(t, nodeCfg(t, "rota"))
	if _, err := a.n.Auth.CreateUser(auth.CreateUserInput{Username: "friend", Password: "0123456789ab"}); err != nil {
		t.Fatal(err)
	}
	b := joinNode(t, a, "rotb")
	c := joinNode(t, a, "rotc")
	all := []*testNode{a, b, c}
	waitFor(t, "every server publishes its box key", 20*time.Second, func() bool {
		for _, tn := range all {
			for _, id := range []string{"rota", "rotb", "rotc"} {
				if nodeRec(tn, id).BoxKey == "" {
					return false
				}
			}
		}
		return true
	})

	// Values sealed with generation 1: a replicated secret, a local one on c,
	// and one in a collection nothing re-seals (old data a joiner must open).
	seal := func(tn *testNode, v, ad string) string {
		s, err := keysOf(tn).Seal([]byte(v), []byte(ad))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if err := a.n.Core.Store.Put("secrets", "s1", map[string]any{"id": "s1", "name": "DB", "sealed": seal(a, "hunter2", "secret:s1")}); err != nil {
		t.Fatal(err)
	}
	if err := c.n.Core.Store.Put("local.secrets", "l1", map[string]any{"id": "l1", "name": "L", "sealed": seal(c, "local", "secret:l1")}); err != nil {
		t.Fatal(err)
	}
	legacy := seal(a, "old data", "test")
	waitFor(t, "secret on every server", 15*time.Second, func() bool { return sealedField(t, c, "secrets", "s1", "sealed") != "" })
	cookie := login(t, a, "friend", "0123456789ab")
	if !signedIn(t, a, cookie) {
		t.Fatal("fresh session refused")
	}
	oldMAC := keysOf(a).MAC([]byte("tok:x"))

	// c is offline while the rotation starts: nothing switches without it.
	c.shutdown()
	ca := a.n.Core.Module("cluster").(*cluster.Module)
	if err := ca.RequestRotation("test"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a and b hold the new key", 20*time.Second, func() bool {
		pa, _ := keysOf(a).Pending()
		pb, _ := keysOf(b).Pending()
		return pa == 2 && pb == 2
	})
	time.Sleep(2 * time.Second)
	if st := rotationOf(a); gen(a) != 1 || gen(b) != 1 || st.Phase != "distributing" || len(st.Waiting) != 1 || st.Waiting[0].ID != "rotc" {
		t.Fatalf("switched without the offline server: gen a=%d b=%d status %+v", gen(a), gen(b), st)
	}
	if !signedIn(t, a, cookie) {
		t.Fatal("session dropped before the switch")
	}

	// c comes back, catches up, and the cluster switches and re-seals.
	c = startNode(t, c.cfg)
	all = []*testNode{a, b, c}
	waitFor(t, "rotation to generation 2 finished", 40*time.Second, func() bool {
		for _, tn := range all {
			if gen(tn) != 2 || keysOf(tn).MACFloor() != 2 {
				return false
			}
		}
		st := rotationOf(a)
		return st.Phase == "done" && st.Resealed
	})
	for _, tn := range all {
		if keysOf(tn).Verify([]byte("tok:x"), oldMAC) {
			t.Fatalf("%s still accepts a MAC made with the old key", tn.cfg.NodeID)
		}
	}
	if signedIn(t, a, cookie) {
		t.Fatal("old session still valid after the rotation")
	}
	if c2 := login(t, a, "friend", "0123456789ab"); !signedIn(t, b, c2) {
		t.Fatal("new session not accepted on another server")
	}
	waitFor(t, "replicated secret re-sealed everywhere", 15*time.Second, func() bool {
		for _, tn := range all {
			if keyring.GenOf(sealedField(t, tn, "secrets", "s1", "sealed")) != 2 {
				return false
			}
		}
		return true
	})
	if p, err := keysOf(b).Open(sealedField(t, b, "secrets", "s1", "sealed"), []byte("secret:s1")); err != nil || string(p) != "hunter2" {
		t.Fatalf("re-sealed secret: %q %v", p, err)
	}
	if s := sealedField(t, c, "local.secrets", "l1", "sealed"); keyring.GenOf(s) != 2 {
		t.Fatalf("c's local secret not re-sealed: %q", s)
	}
	waitFor(t, "every server reports its local values re-sealed", 15*time.Second, func() bool {
		for _, id := range []string{"rota", "rotb", "rotc"} {
			if nodeRec(a, id).KeyResealed != 2 {
				return false
			}
		}
		return true
	})
	if _, err := ca.RemoveNode("missing"); err == nil {
		t.Fatal("removing an unknown server worked")
	}

	// Removing b rotates again; b's copy of the key is useless afterwards.
	if _, err := ca.RemoveNode("rotb"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "rotation to generation 3 finished", 40*time.Second, func() bool {
		st := rotationOf(a)
		return gen(a) == 3 && gen(c) == 3 && keysOf(c).MACFloor() == 3 && st.Phase == "done" && st.Resealed
	})
	if pg, _ := keysOf(b).Pending(); pg == 3 || gen(b) > 2 {
		t.Fatalf("the removed server got generation 3")
	}
	tok := keysOf(a).MAC([]byte("tok:new-session"))
	if keysOf(b).Verify([]byte("tok:new-session"), tok) {
		t.Fatal("the removed server verifies a token signed after the rotation")
	}
	if keysOf(a).Verify([]byte("tok:forged"), keysOf(b).MAC([]byte("tok:forged"))) {
		t.Fatal("a token forged with the removed server's key is accepted")
	}
	forged := seal(b, "forged", "secret:x")
	if keyring.GenOf(forged) == 3 {
		t.Fatal("removed server seals with the new generation")
	}
	if keyring.GenOf(sealedField(t, c, "secrets", "s1", "sealed")) != 3 {
		waitFor(t, "secret re-sealed with generation 3", 15*time.Second, func() bool {
			return keyring.GenOf(sealedField(t, c, "secrets", "s1", "sealed")) == 3
		})
	}
	if _, err := keysOf(b).Open(sealedField(t, c, "secrets", "s1", "sealed"), []byte("secret:s1")); err == nil {
		t.Fatal("the removed server's key opens a value re-sealed after its removal")
	}

	// A server joining now gets every generation and opens old data.
	d := joinNode(t, a, "rotd")
	if gen(d) != 3 {
		t.Fatalf("joiner at generation %d", gen(d))
	}
	if p, err := keysOf(d).Open(legacy, []byte("test")); err != nil || string(p) != "old data" {
		t.Fatalf("joiner cannot open generation 1 data: %q %v", p, err)
	}
}
