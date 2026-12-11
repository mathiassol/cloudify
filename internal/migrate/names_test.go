package migrate

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mathiassol/cloudify/internal/authz"
)

// TestAdoptRefusesPaths: the pod and volume names of a plan become folders
// on this server; a plan whose names are not names copies nothing.
func TestAdoptRefusesPaths(t *testing.T) {
	m, pm := newMod(t)
	vol := t.TempDir()
	_ = os.WriteFile(filepath.Join(vol, "data.db"), []byte("rows"), 0o600)
	pr := &authz.Principal{UserID: "u", Owner: true}
	for _, p := range []DockerPlan{
		{Name: "a", Pod: "../escape", Copies: []DataCopy{{From: vol, Volume: "data"}}},
		{Name: "b", Pod: "web", Copies: []DataCopy{{From: vol, Volume: "../../../escape"}}},
	} {
		job := m.newJob("docker", "u", []string{p.Name})
		m.runAdopt(context.Background(), &job, nil, []DockerPlan{p}, AdoptInput{KeepDocker: true}, pr)
		got, _, _ := m.jobs.Get(job.ID)
		if len(got.Steps) != 1 || got.Steps[0].State != "failed" {
			t.Errorf("%s: job %+v", p.Name, got)
		}
	}
	// Where both plans lead: pods/../escape and pods/web/volumes/../../../escape.
	escape := filepath.Join(filepath.Dir(filepath.Dir(pm.PodDir("x"))), "escape")
	if _, err := os.Stat(escape); err == nil {
		t.Fatal("files were copied outside the pods' folder")
	}
}
