package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
)

// fakeDeviceServer approves the login after `pending` polls. oldServer makes
// "pending" a 202 (Cloudify <= v0.1.2), otherwise a 400 (RFC 8628 style).
func fakeDeviceServer(t *testing.T, pending int, oldServer bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var polls atomic.Int32
	const tok = "cfy_pat_abc_secret"
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("POST /api/v1/auth/device/start", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"deviceCode": "dc", "userCode": "ABCD-EFGH", "verificationUrl": "http://x/device", "interval": 1})
	})
	mux.HandleFunc("POST /api/v1/auth/device/poll", func(w http.ResponseWriter, r *http.Request) {
		if int(polls.Add(1)) <= pending {
			st := http.StatusBadRequest
			if oldServer {
				st = http.StatusAccepted
			}
			reply(w, st, map[string]any{"error": map[string]any{"code": "authorization_pending", "message": "waiting"}})
			return
		}
		reply(w, 200, map[string]any{"token": tok, "user": map[string]any{"username": "admin"}})
	})
	mux.HandleFunc("GET /api/v1/auth/me", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+tok {
			reply(w, 401, map[string]any{"error": map[string]any{"code": "unauthorized", "message": "authentication required"}})
			return
		}
		reply(w, 200, map[string]any{"user": map[string]any{"username": "admin"}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &polls
}

func TestLoginDeviceFlowWaitsForApproval(t *testing.T) {
	for _, old := range []bool{false, true} {
		name := "rfc8628-400"
		if old {
			name = "legacy-202"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("CLOUDIFY_CONFIG", filepath.Join(t.TempDir(), "cli.json"))
			srv, polls := fakeDeviceServer(t, 2, old)
			cmd := loginCmd()
			cmd.SetArgs([]string{srv.URL, "--no-browser", "--name", "test"})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("login: %v", err)
			}
			if polls.Load() != 3 {
				t.Fatalf("polls = %d, want 3 (two pending, then approved)", polls.Load())
			}
			cfg, err := LoadConfig()
			if err != nil {
				t.Fatal(err)
			}
			s := cfg.Servers["test"]
			if s == nil || s.Token != "cfy_pat_abc_secret" || s.User != "admin" || cfg.Current != "test" {
				t.Fatalf("saved config %+v", s)
			}
		})
	}
}
