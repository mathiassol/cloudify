package builds

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"

	"github.com/go-git/go-git/v5"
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
}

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
	c, err := r.CommitObject(head.Hash())
	if err != nil {
		return Commit{}, seen, err
	}
	msg := strings.TrimSpace(c.Message)
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = msg[:i]
	}
	return Commit{Hash: head.Hash().String(), Message: msg, Author: c.Author.Name, Branch: head.Name().Short()}, seen, nil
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
