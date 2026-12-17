package builds

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// TestFetchRef checks out a pull request's head (not a branch) and refuses
// a commit other than the approved one.
func TestFetchRef(t *testing.T) {
	origin := t.TempDir()
	r, err := git.PlainInit(origin, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, _ := r.Worktree()
	commit := func(msg string) plumbing.Hash {
		if err := os.WriteFile(filepath.Join(origin, "f.txt"), []byte(msg), 0o644); err != nil {
			t.Fatal(err)
		}
		_, _ = wt.Add("f.txt")
		h, err := wt.Commit(msg, &git.CommitOptions{Author: &object.Signature{Name: "Eve", Email: "e@x", When: time.Now()}})
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	commit("base")
	pr := commit("from the fork")
	if err := r.Storer.SetReference(plumbing.NewHashReference("refs/pull/4/head", pr)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "src")
	c, _, err := clone(context.Background(), dir, cloneOpts{URL: origin, Auth: AuthNone, Ref: "refs/pull/4/head", Commit: pr.String()})
	if err != nil {
		t.Fatal(err)
	}
	if c.Hash != pr.String() || c.Message != "from the fork" || c.Author != "Eve" {
		t.Fatalf("commit %+v", c)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "f.txt")); string(b) != "from the fork" {
		t.Fatalf("checked out %q", b)
	}
	// The pull request moved on after the approval.
	_, _, err = clone(context.Background(), filepath.Join(t.TempDir(), "src"), cloneOpts{URL: origin, Auth: AuthNone, Ref: "refs/pull/4/head", Commit: "0123456789012345678901234567890123456789"})
	if err != errMoved {
		t.Fatalf("moved ref: %v", err)
	}
	for _, bad := range []string{"main", "refs/pull/4/head:refs/heads/x", "refs/../x"} {
		if _, _, err := clone(context.Background(), filepath.Join(t.TempDir(), "src"), cloneOpts{URL: origin, Auth: AuthNone, Ref: bad}); err == nil {
			t.Fatalf("ref %q accepted", bad)
		}
	}
}
