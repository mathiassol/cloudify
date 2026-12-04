package catalog

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// TestGitFetch clones a real (local) repository the way a community catalog is fetched.
func TestGitFetch(t *testing.T) {
	dir := t.TempDir()
	r, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("apps/hello/app.yaml", "id: hello\nname: Hello\ndescription: A test app.\ncategory: Websites\n")
	write("apps/hello/compose.yaml", "services:\n  web:\n    image: nginx\n")
	wt, _ := r.Worktree()
	if _, err := wt.Add("."); err != nil {
		t.Fatal(err)
	}
	sig := &object.Signature{Name: "t", Email: "t@example.com", When: time.Now()}
	if _, err := wt.Commit("apps", &git.CommitOptions{Author: sig}); err != nil {
		t.Fatal(err)
	}
	fsys, commit, cleanup, err := gitFetch(context.Background(), dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if len(commit) != 40 {
		t.Fatalf("commit %q", commit)
	}
	if _, err := fs.Stat(fsys, "apps/hello/compose.yaml"); err != nil {
		t.Fatal(err)
	}
	apps := load(fsys, "s")
	if len(apps) != 1 || apps[0].ID != "hello" || apps[0].Error != "" {
		t.Fatalf("apps: %+v", apps)
	}
}
