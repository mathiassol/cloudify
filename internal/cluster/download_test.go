package cluster

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-chi/chi/v5"
)

// TestDownloadOnlyFileNames: /dl/{name} serves files of the dist folder by
// name; anything that could name another folder is not found.
func TestDownloadOnlyFileNames(t *testing.T) {
	old := DistDir
	DistDir = t.TempDir()
	t.Cleanup(func() { DistDir = old })
	if err := os.WriteFile(filepath.Join(DistDir, "cloudify-linux-amd64"), []byte("bin"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := &Module{}
	r := chi.NewRouter()
	r.Get("/dl/{name}", m.handleDownload)
	for name, want := range map[string]int{
		"cloudify-linux-amd64": http.StatusOK, "cloudify..": http.StatusNotFound,
		`cloudify\..\x`: http.StatusNotFound, "other": http.StatusNotFound,
	} {
		req := httptest.NewRequest(http.MethodGet, "/dl/x", nil)
		req.URL.Path = "/dl/" + name
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%q: %d, want %d", name, rec.Code, want)
		}
	}
}
