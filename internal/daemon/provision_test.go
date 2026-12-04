package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/auth"
	"github.com/mathiassol/cloudify/internal/cluster"
)

func ownerToken(t *testing.T, n *Node) string {
	t.Helper()
	u, err := n.Auth.CreateUser(auth.CreateUserInput{Username: "owner", Password: "supersecret123", Owner: true})
	if err != nil {
		t.Fatal(err)
	}
	_, tok, err := n.Auth.CreatePAT(u.ID, "test", time.Hour, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func call(t *testing.T, base, tok, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, base+path, rd)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestSetupScriptTokens(t *testing.T) {
	a := startNode(t, nodeCfg(t, "a"))
	base := "http://" + a.cfg.Listen
	tok := ownerToken(t, a.n)
	cm := a.n.Core.Module("cluster").(*cluster.Module)
	join := func(token, id string, o cluster.JoinOptions) error {
		o.Token, o.NodeID, o.Name, o.Peers, o.CAFP = token, id, id, []string{a.cfg.PeerListen}, cm.PKI().CAFingerprint()
		_, err := cluster.Join(context.Background(), o)
		return err
	}

	// A reusable setup script for two servers.
	st, out := call(t, base, tok, "POST", "/api/v1/cluster/join-tokens", map[string]any{"script": true, "maxUses": 2, "name": "hetzner"})
	if st != 201 {
		t.Fatalf("create %d %v", st, out)
	}
	script, setup := out["script"].(string), out["token"].(string)
	if !strings.HasPrefix(script, "#!/bin/sh\n") || !strings.Contains(script, "/join/"+setup) || len(script) > 10000 {
		t.Fatalf("script (%d chars):\n%s", len(script), script)
	}
	for _, id := range []string{"b", "c"} {
		if err := join(setup, id, cluster.JoinOptions{}); err != nil {
			t.Fatalf("join %s: %v", id, err)
		}
	}
	if err := join(setup, "d", cluster.JoinOptions{}); err == nil || !strings.Contains(err.Error(), "invalid, used or expired") {
		t.Fatalf("third use of a 2-use script: %v", err)
	}
	_, out = call(t, base, tok, "GET", "/api/v1/cluster/join-tokens", nil)
	var found bool
	for _, x := range out["tokens"].([]any) {
		v := x.(map[string]any)
		if v["name"] == "hetzner" {
			found = true
			if v["uses"].(float64) != 2 || v["active"] != false || len(v["nodes"].([]any)) != 2 {
				t.Fatalf("token view %v", v)
			}
		}
	}
	if !found {
		t.Fatal("setup token not listed")
	}

	// Approval required: the server waits until someone approves it.
	_, out = call(t, base, tok, "POST", "/api/v1/cluster/join-tokens", map[string]any{"script": true, "maxUses": -1, "requireApproval": true})
	approvalTok, approvalID := out["token"].(string), out["id"].(string)
	pending := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- join(approvalTok, "e", cluster.JoinOptions{WaitApproval: 30 * time.Second, PollEvery: 50 * time.Millisecond,
			OnPending: func() { close(pending) }})
	}()
	select {
	case <-pending:
	case err := <-done:
		t.Fatalf("joined without approval: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("never reported pending")
	}
	_, out = call(t, base, tok, "GET", "/api/v1/cluster/join-requests", nil)
	reqs := out["requests"].([]any)
	if len(reqs) != 1 || reqs[0].(map[string]any)["name"] != "e" || reqs[0].(map[string]any)["publicKey"] != nil {
		t.Fatalf("pending requests %v", reqs)
	}
	if st, _ := call(t, base, tok, "POST", "/api/v1/cluster/join-requests/e/approve", nil); st != 200 {
		t.Fatalf("approve %d", st)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("approved join failed: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("join did not finish after approval")
	}

	// Denied.
	go func() {
		done <- join(approvalTok, "f", cluster.JoinOptions{WaitApproval: 30 * time.Second, PollEvery: 50 * time.Millisecond})
	}()
	waitFor(t, "pending f", 10*time.Second, func() bool {
		_, out := call(t, base, tok, "GET", "/api/v1/cluster/join-requests", nil)
		return len(out["requests"].([]any)) == 1
	})
	call(t, base, tok, "POST", "/api/v1/cluster/join-requests/f/deny", nil)
	if err := <-done; err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("denied join: %v", err)
	}

	// Revoked: the script endpoint and joins refuse it.
	if st, _ := call(t, base, tok, "DELETE", "/api/v1/cluster/join-tokens/"+approvalID, nil); st != 200 {
		t.Fatalf("revoke %d", st)
	}
	resp, err := http.Get(base + "/join/" + approvalTok)
	if err != nil || resp.StatusCode != http.StatusGone {
		t.Fatalf("revoked script endpoint: %v %v", resp.StatusCode, err)
	}
	resp.Body.Close()
	if err := join(approvalTok, "g", cluster.JoinOptions{}); err == nil {
		t.Fatal("revoked token accepted")
	}

	// One-time commands keep their limits.
	if st, _ := call(t, base, tok, "POST", "/api/v1/cluster/join-tokens", map[string]any{"expiresInMinutes": 48 * 60}); st != 400 {
		t.Fatalf("48h one-time command: %d", st)
	}
	if st, _ := call(t, base, tok, "POST", "/api/v1/cluster/join-tokens", map[string]any{"maxUses": 5}); st != 400 {
		t.Fatalf("multi-use one-time command: %d", st)
	}
}
