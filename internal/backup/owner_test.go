package backup

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/authz"
	"github.com/mathiassol/cloudify/internal/store"
)

// A settings.manage user who is not an owner must not get at the cluster
// keys through a backup destination.
func TestClusterStateIsOwnerOnly(t *testing.T) {
	st, err := store.OpenMemory("backup-owner")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	m := &Module{Now: time.Now, dests: store.NewCollection[Destination](st, "backup_destinations"),
		plans: store.NewCollection[Plan](st, "backup_plans")}
	off := false
	_ = m.dests.Put("d1", Destination{ID: "d1", Name: "off", Type: TypeLocal, Path: "/mnt/b", Ready: true, ClusterState: &off})
	_ = m.dests.Put("d2", Destination{ID: "d2", Name: "on", Type: TypeLocal, Path: "/mnt/b", Ready: true})

	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			p := &authz.Principal{UserID: "u1", Grants: []authz.Grant{{Action: ActManage, Resource: "*"}}}
			next.ServeHTTP(w, req.WithContext(authz.With(req.Context(), p)))
		})
	})
	m.Routes(r)
	do := func(method, path, body string) int {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w.Code
	}
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/backups/destinations", `{"name":"x","type":"local","path":"/mnt/x"}`},
		{"POST", "/backups/destinations", `{"name":"x","type":"local","path":"/mnt/x","clusterState":true}`},
		{"POST", "/backups/destinations", `{"name":"x","type":"local","path":"/mnt/x","clusterState":false,"password":"known"}`},
		{"PATCH", "/backups/destinations/d1", `{"clusterState":true}`},
		{"POST", "/backups/destinations/d1/recovery-key", ``},
		{"POST", "/backups/destinations/d2/recovery-key", ``},
		{"POST", "/backups/destinations/d2/cluster-state", ``},
	} {
		if code := do(c.method, c.path, c.body); code != http.StatusForbidden {
			t.Errorf("%s %s %s: got %d, want 403", c.method, c.path, c.body, code)
		}
	}
	// Turning it off, or renaming, stays allowed.
	if code := do("PATCH", "/backups/destinations/d2", `{"name":"renamed","clusterState":false}`); code != http.StatusOK {
		t.Errorf("turning cluster state off: got %d", code)
	}
}
