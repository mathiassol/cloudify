package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The test binary doubles as the CLI for the MCP server's tool calls.
func TestMain(m *testing.M) {
	if os.Getenv("CLOUDIFY_TEST_AS_CLI") == "1" {
		os.Exit(Execute())
	}
	os.Exit(m.Run())
}

func TestMCPToolDefinitions(t *testing.T) {
	tools := mcpTools(newRoot())
	byName := map[string]mcpTool{}
	for _, tl := range tools {
		byName[tl.name()] = tl
	}
	for _, n := range []string{"pods_ls", "pods_create", "projects_share", "audit", "notify_mine_add", "agent_guide"} {
		if _, ok := byName[n]; !ok {
			t.Errorf("missing tool %s", n)
		}
	}
	for _, n := range []string{"login", "logout", "exec", "shell", "ssh", "mcp", "self_update"} {
		if _, ok := byName[n]; ok {
			t.Errorf("tool %s should not be offered", n)
		}
	}
	if d := byName["pods_ls"].tool(); !d.Annotations.ReadOnlyHint {
		t.Error("pods ls should be read-only")
	}
	if d := byName["pods_rm"].tool(); d.Annotations.ReadOnlyHint || d.Annotations.DestructiveHint == nil || !*d.Annotations.DestructiveHint {
		t.Error("pods rm should be destructive")
	}
	var schema struct {
		Properties map[string]map[string]any `json:"properties"`
	}
	_ = json.Unmarshal(byName["projects_share"].tool().InputSchema.(json.RawMessage), &schema)
	if schema.Properties["level"]["type"] != "string" || schema.Properties["args"]["type"] != "array" || schema.Properties["json"] != nil || schema.Properties["yes"] != nil {
		t.Fatalf("share schema: %v", schema.Properties)
	}
	argv, err := byName["projects_share"].argv(json.RawMessage(`{"args":["shop","ann"],"level":"admin","env":"staging"}`))
	if err != nil || strings.Join(argv, " ") != "projects share --env=staging --level=admin -- shop ann" {
		t.Fatalf("argv: %q %v", argv, err)
	}
	if _, err := byName["projects_share"].argv(json.RawMessage(`{"bogus":1}`)); err == nil {
		t.Fatal("unknown option accepted")
	}
}

func TestMCPServerRunsCommands(t *testing.T) {
	var seen []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/pods" {
			_, _ = w.Write([]byte(`{"pods":[{"name":"web","status":{"phase":"running"}}]}`))
			return
		}
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"no such pod"}}`))
	}))
	defer api.Close()
	t.Setenv("CLOUDIFY_TEST_AS_CLI", "1")
	t.Setenv("CLOUDIFY_URL", api.URL)
	t.Setenv("CLOUDIFY_TOKEN", "cfy_pat_x_y")
	exe, _ := os.Executable()

	for _, readOnly := range []bool{false, true} {
		server, n := newMCPServer(newRoot(), exe, readOnly, time.Minute)
		ct, st := mcp.NewInMemoryTransports()
		ss, err := server.Connect(t.Context(), st, nil)
		if err != nil {
			t.Fatal(err)
		}
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(t.Context(), ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		list, err := cs.ListTools(t.Context(), nil)
		if err != nil || len(list.Tools) != n || n < 20 {
			t.Fatalf("tools: %d of %d, %v", len(list.Tools), n, err)
		}
		names := []string{}
		for _, tl := range list.Tools {
			names = append(names, tl.Name)
		}
		if readOnly != !slices.Contains(names, "pods_rm") {
			t.Fatalf("read-only=%v offers pods_rm: %v", readOnly, slices.Contains(names, "pods_rm"))
		}
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "pods_ls"})
		if err != nil || res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, `"web"`) {
			t.Fatalf("pods_ls: %v %+v", err, res)
		}
		if !readOnly {
			res, err = cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "pods_rm", Arguments: map[string]any{"args": []string{"nope"}}})
			if err != nil || !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "no such pod") {
				t.Fatalf("pods_rm of a missing pod: %v %+v", err, res)
			}
		}
		cs.Close()
		ss.Wait()
	}
	if len(seen) == 0 || !strings.HasSuffix(seen[0], "Bearer cfy_pat_x_y") {
		t.Fatalf("calls did not use the person's token: %v", seen)
	}
}
