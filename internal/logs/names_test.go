package logs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/mathiassol/cloudify/internal/api"
)

// TestSearchRefusesPaths: the search and download routes read a deleted
// pod's logs without looking the pod up, so the name in the URL must be a
// pod name: ".." would read the day files of the folder above.
func TestSearchRefusesPaths(t *testing.T) {
	tmp := t.TempDir()
	m := &Module{dir: filepath.Join(tmp, "logs")}
	if err := os.WriteFile(filepath.Join(tmp, "2026-12-07.log"), []byte("2026-12-07T10:00:00.000Z SECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	r.Get("/pods/{id}/logs/search", api.Handler(m.handleSearch))
	r.Get("/pods/{id}/logs/download", api.Handler(m.handleDownload))
	for _, id := range []string{"..", `..\..`, "UPPER"} {
		for _, what := range []string{"search", "download"} {
			req := httptest.NewRequest(http.MethodGet, "/pods/x/logs/"+what+"?since=8760h", nil)
			req.URL.Path = "/pods/" + id + "/logs/" + what
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req) // m.pods is nil: a lookup would panic
			// not_found comes from the handler (the router's own 404 has no code).
			if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "not_found") || strings.Contains(rec.Body.String(), "SECRET") {
				t.Errorf("%s %q: %d %s", what, id, rec.Code, rec.Body.String())
			}
		}
	}
}

// TestPullHistoryRefusesPaths: the pod name comes from the server a pod
// moves from; it must be a name before it becomes a folder here.
func TestPullHistoryRefusesPaths(t *testing.T) {
	m := &Module{dir: t.TempDir()}
	// m.c is nil: getting past the check would panic.
	if err := m.PullPodHistory(context.Background(), "../x", "node1"); err == nil {
		t.Fatal("accepted a path as a pod name")
	}
}
