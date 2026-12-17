package builds

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"golang.org/x/crypto/ssh"
)

// Commit describes what was checked out.
type Commit struct {
	Hash, Message, Author, Branch string
}

// cloneOpts are what clone needs from a repo.
type cloneOpts struct {
	URL, Branch, Auth, Username, Secret string
	// HostKey pins the SSH host key (authorized_keys form); empty trusts the
	// first one seen, which is returned in Commit for storing.
	HostKey string
	// Ref is fetched instead of a branch (refs/pull/<n>/head); with Commit
	// set, any other commit there is refused.
	Ref, Commit string
}

// errMoved means a pull request got new commits after its approval.
var errMoved = errors.New("the pull request has newer commits than the approved one; approve the newest deploy instead")

// errHostKey means an SSH host key changed since the first clone.
var errHostKey = errors.New("the Git host's SSH key changed since the first deploy; if that is expected, reset it in the repository settings")

// clone checks out the branch tip (shallow) into dir. It returns the commit
// and, for SSH, the host key seen.
func clone(ctx context.Context, dir string, o cloneOpts) (Commit, string, error) {
	opts := &git.CloneOptions{URL: o.URL, Depth: 1, SingleBranch: true, Tags: git.NoTags, RecurseSubmodules: git.NoRecurseSubmodules}
	if o.Branch != "" {
		opts.ReferenceName = plumbing.NewBranchReferenceName(o.Branch)
	}
	seen := ""
	switch o.Auth {
	case AuthToken:
		user := o.Username
		if user == "" {
			user = "git" // GitHub, Gitea and Forgejo accept any user with a token; GitLab wants oauth2 or the token name
		}
		opts.Auth = &githttp.BasicAuth{Username: user, Password: o.Secret}
	case AuthSSH:
		keys, err := gitssh.NewPublicKeys("git", []byte(o.Secret), "")
		if err != nil {
			return Commit{}, "", fmt.Errorf("deploy key: %w", err)
		}
		keys.HostKeyCallback = func(_ string, _ net.Addr, key ssh.PublicKey) error {
			got := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
			seen = got
			if o.HostKey != "" && o.HostKey != got {
				return errHostKey
			}
			return nil
		}
		opts.Auth = keys
	}
	if o.Ref != "" {
		c, err := fetchRef(ctx, dir, o, opts.Auth)
		return c, seen, err
	}
	r, err := git.PlainCloneContext(ctx, dir, false, opts)
	if err != nil && o.Branch != "" && (errors.Is(err, plumbing.ErrReferenceNotFound) || strings.Contains(err.Error(), "couldn't find remote ref")) {
		// Not a branch: maybe a tag.
		_ = os.RemoveAll(dir)
		opts.ReferenceName = plumbing.NewTagReferenceName(o.Branch)
		r, err = git.PlainCloneContext(ctx, dir, false, opts)
	}
	if err != nil {
		return Commit{}, seen, explainGit(err, o)
	}
	head, err := r.Head()
	if err != nil {
		return Commit{}, seen, err
	}
	c, err := describe(r, head.Hash())
	c.Branch = head.Name().Short()
	return c, seen, err
}

// describe reads a commit's first message line and author.
func describe(r *git.Repository, h plumbing.Hash) (Commit, error) {
	c, err := r.CommitObject(h)
	if err != nil {
		return Commit{}, err
	}
	msg := strings.TrimSpace(c.Message)
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = msg[:i]
	}
	return Commit{Hash: h.String(), Message: msg, Author: c.Author.Name}, nil
}

// fetchRef checks out the tip of one ref that is not a branch (a pull
// request's head), refusing a tip other than o.Commit.
func fetchRef(ctx context.Context, dir string, o cloneOpts, auth transport.AuthMethod) (Commit, error) {
	if !strings.HasPrefix(o.Ref, "refs/") || strings.ContainsAny(o.Ref, ":*^~ \\") || strings.Contains(o.Ref, "..") {
		return Commit{}, fmt.Errorf("%q is not a Git reference", o.Ref)
	}
	r, err := git.PlainInit(dir, false)
	if err != nil {
		return Commit{}, err
	}
	if _, err := r.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{o.URL}}); err != nil {
		return Commit{}, err
	}
	local := plumbing.ReferenceName("refs/remotes/origin/cloudify-ref")
	err = r.FetchContext(ctx, &git.FetchOptions{RemoteName: "origin", Depth: 1, Tags: git.NoTags, Auth: auth,
		RefSpecs: []config.RefSpec{config.RefSpec("+" + o.Ref + ":" + local.String())}})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		if errors.Is(err, plumbing.ErrReferenceNotFound) || strings.Contains(err.Error(), "couldn't find remote ref") {
			return Commit{}, fmt.Errorf("%s does not exist on the Git host (the pull request was closed?)", o.Ref)
		}
		return Commit{}, explainGit(err, o)
	}
	ref, err := r.Reference(local, true)
	if err != nil {
		return Commit{}, err
	}
	if o.Commit != "" && !strings.EqualFold(ref.Hash().String(), o.Commit) {
		return Commit{}, errMoved
	}
	wt, err := r.Worktree()
	if err != nil {
		return Commit{}, err
	}
	if err := wt.Checkout(&git.CheckoutOptions{Hash: ref.Hash(), Force: true}); err != nil {
		return Commit{}, err
	}
	return describe(r, ref.Hash())
}

// explainGit turns go-git errors into advice.
func explainGit(err error, o cloneOpts) error {
	switch {
	case errors.Is(err, errHostKey):
		return errHostKey
	case errors.Is(err, transport.ErrAuthenticationRequired), errors.Is(err, transport.ErrAuthorizationFailed):
		if o.Auth == AuthNone {
			return fmt.Errorf("the repository is private: add a token or a deploy key (%v)", err)
		}
		return fmt.Errorf("the Git host refused the login: check the token or that the deploy key is added to the repository (%v)", err)
	case errors.Is(err, transport.ErrRepositoryNotFound):
		return fmt.Errorf("repository not found (or private without access): %v", err)
	case errors.Is(err, plumbing.ErrReferenceNotFound) || strings.Contains(err.Error(), "couldn't find remote ref"):
		return fmt.Errorf("branch or tag %q does not exist", o.Branch)
	}
	return err
}
