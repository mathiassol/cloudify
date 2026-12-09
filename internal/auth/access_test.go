package auth

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/store"
)

func (e *env) project(id string, envs ...string) {
	e.t.Helper()
	if err := store.NewCollection[map[string]any](e.c.Store, "projects").Put(id, map[string]any{"id": id, "environments": envs}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) tokenClient(u *User) *client {
	e.t.Helper()
	_, tok, err := e.m.CreatePAT(u.ID, "t", 0, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	c := e.client()
	c.token = tok
	return c
}

func TestProjectAccess(t *testing.T) {
	e := newEnv(t)
	owner := e.owner()
	e.project("shop", "production", "staging")
	ann, _ := e.m.CreateUser(CreateUserInput{Username: "ann", Password: "0123456789ab"})
	bob, _ := e.m.CreateUser(CreateUserInput{Username: "bob", Password: "0123456789ab"})
	oc := e.tokenClient(owner)

	if st, out := oc.do("PUT", "/api/v1/access/projects/shop", map[string]any{"userId": ann.ID, "level": "admin"}); st != 200 {
		t.Fatalf("grant admin: %d %v", st, out)
	}
	if st, out := oc.do("PUT", "/api/v1/access/projects/shop", map[string]any{"userId": bob.ID, "environment": "staging", "level": "developer"}); st != 200 {
		t.Fatalf("grant developer: %d %v", st, out)
	}
	if st, _ := oc.do("PUT", "/api/v1/access/projects/shop", map[string]any{"userId": bob.ID, "environment": "nope", "level": "viewer"}); st != 400 {
		t.Fatalf("unknown environment accepted: %d", st)
	}
	st, out := oc.do("GET", "/api/v1/access/projects/shop", nil)
	members, _ := out["members"].([]any)
	if st != 200 || len(members) != 2 {
		t.Fatalf("members: %d %v", st, out)
	}
	if m := members[0].(map[string]any); m["username"] != "ann" || m["level"] != "admin" || m["environment"] != nil {
		t.Fatalf("ann: %v", m)
	}
	if m := members[1].(map[string]any); m["username"] != "bob" || m["level"] != "developer" || m["environment"] != "staging" {
		t.Fatalf("bob: %v", m)
	}

	// Bob's grants cover staging pods only (with a parent resolver standing in for pods).
	authz.SetParents(func(res string) []string {
		switch res {
		case "pod:web-staging":
			return []string{"project:shop/staging", "project:shop"}
		case "pod:web":
			return []string{"project:shop/production", "project:shop"}
		}
		return nil
	})
	defer authz.SetParents(func(string) []string { return nil })
	bp, _ := e.m.PrincipalForUser(bob.ID)
	if !bp.Can("pods.manage", "pod:web-staging") || bp.Can("pods.manage", "pod:web") || bp.Can("pods.delete", "pod:web-staging") || bp.Can("pods.view", "pod:other") {
		t.Fatal("developer on staging: wrong pods")
	}

	// Bob may not share (developer has no projects.access) and Ann, a project
	// admin, may share the project but not hand out what she lacks.
	bc, ac := e.tokenClient(bob), e.tokenClient(ann)
	if st, _ := bc.do("PUT", "/api/v1/access/projects/shop", map[string]any{"userId": bob.ID, "level": "admin"}); st != 403 {
		t.Fatalf("developer raised himself: %d", st)
	}
	if st, _ := bc.do("GET", "/api/v1/access/projects/shop", nil); st != 403 {
		t.Fatalf("developer listed members: %d", st)
	}
	if st, out := ac.do("PUT", "/api/v1/access/projects/shop", map[string]any{"userId": bob.ID, "environment": "staging", "level": "viewer"}); st != 200 {
		t.Fatalf("project admin lowered a member: %d %v", st, out)
	}
	if st, _ := ac.do("PUT", "/api/v1/access/projects/other", map[string]any{"userId": bob.ID, "level": "viewer"}); st != 404 {
		t.Fatalf("unknown project: %d", st)
	}
	e.project("other", "production")
	if st, _ := ac.do("PUT", "/api/v1/access/projects/other", map[string]any{"userId": bob.ID, "level": "viewer"}); st != 403 {
		t.Fatalf("project admin shared another project: %d", st)
	}
	if st, _ := ac.do("PUT", "/api/v1/access/projects/shop", map[string]any{"userId": owner.ID, "level": "viewer"}); st != 400 {
		t.Fatalf("owner changed: %d", st)
	}
	// Removing access keeps the person's other grants.
	_ = e.m.users.Patch(bob.ID, map[string]any{"grants": append(mustUser(t, e, bob.ID).Grants, authz.Grant{Action: "nodes.view", Resource: "*"})})
	if st, _ := ac.do("PUT", "/api/v1/access/projects/shop", map[string]any{"userId": bob.ID, "environment": "staging", "level": ""}); st != 200 {
		t.Fatalf("remove: %d", st)
	}
	if g := mustUser(t, e, bob.ID).Grants; len(g) != 1 || g[0].Action != "nodes.view" {
		t.Fatalf("after removal: %v", g)
	}
}

func mustUser(t *testing.T, e *env, id string) User {
	t.Helper()
	u, ok, err := e.m.users.Get(id)
	if err != nil || !ok {
		t.Fatal("no user", id)
	}
	return u
}

func TestAuditExport(t *testing.T) {
	e := newEnv(t)
	owner := e.owner()
	old := time.Now().Add(-48 * time.Hour).UTC()
	for _, a := range []AuditEntry{
		{ID: "a1", Time: old, Actor: "ann", Action: "pod.create", Target: "pod:web"},
		{ID: "a2", Time: time.Now().UTC(), Actor: "bob", Action: "pod.delete", Target: "pod:api", Details: map[string]any{"why": "=cmd()"}},
		{ID: "a3", Time: time.Now().UTC(), Actor: "ann", Action: "project.access", Target: "project:shop/staging"},
	} {
		_ = e.m.audit.Put(a.ID, a)
	}
	_ = store.NewCollection[map[string]any](e.c.Store, "pods").Put("api", map[string]any{"name": "api", "project": "shop"})
	oc := e.tokenClient(owner)
	count := func(q string) int {
		t.Helper()
		st, out := oc.do("GET", "/api/v1/audit?"+q, nil)
		if st != 200 {
			t.Fatalf("%s: %d %v", q, st, out)
		}
		n := 0
		for _, x := range out["entries"].([]any) {
			if x.(map[string]any)["action"] != "users.create" { // CreatePAT/CreateUser noise
				n++
			}
		}
		return n
	}
	if n := count("since=24h&action=pod."); n != 1 {
		t.Fatalf("since+action prefix: %d", n)
	}
	if n := count("actor=ann"); n != 2 {
		t.Fatalf("actor: %d", n)
	}
	if n := count("target=project:shop"); n != 2 { // the project's environment and its pod api
		t.Fatalf("project target: %d", n)
	}
	if st, _ := oc.do("GET", "/api/v1/audit?since=yesterday", nil); st != 400 {
		t.Fatalf("bad since accepted: %d", st)
	}
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/v1/audit?format=csv&actor=bob", nil)
	req.Header.Set("Authorization", "Bearer "+oc.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Disposition"), ".csv") || len(lines) != 2 ||
		!strings.HasPrefix(lines[0], "time,actor,action") || !strings.Contains(lines[1], ",bob,pod.delete,pod:api,") {
		t.Fatalf("csv: %d %q", resp.StatusCode, b)
	}
	if csvSafe("=HYPERLINK(1)") != "'=HYPERLINK(1)" || csvSafe("ann") != "ann" {
		t.Fatal("csv cells starting with = must not run as formulas")
	}
}
