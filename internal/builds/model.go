// Package builds deploys apps from Git repositories: it clones a branch,
// builds images with BuildKit (from a Dockerfile, a compose file's build:
// sections, or detected with Railpack when there is neither), stores them in
// the cluster (copied to every server, no registry needed) and runs them as a
// project.
package builds

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing/transport"
	"golang.org/x/crypto/ssh"

	"github.com/mathiassol/cloudify/internal/api"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// How a repository is built.
const (
	KindAuto       = "auto"       // Dockerfile, else compose file, else Railpack
	KindDockerfile = "dockerfile" // one image from a Dockerfile
	KindCompose    = "compose"    // a compose file; services with build: are built
	KindRailpack   = "railpack"   // detect the language and build without a Dockerfile
	// KindConfig applies a project file (cloudify apply) on every push: GitOps.
	KindConfig = "config"
)

// How Cloudify logs in to the Git host.
const (
	AuthNone  = "none"  // public repository
	AuthToken = "token" // HTTPS with a username and an access token
	AuthSSH   = "ssh"   // a deploy key Cloudify generates
	// AuthAccount clones with a connected Git host account (see Account).
	AuthAccount = "account"
)

// Deploy states.
const (
	StateQueued     = "queued"
	StateCloning    = "cloning"
	StateBuilding   = "building"
	StateDeploying  = "deploying"
	StateLive       = "live"
	StateFailed     = "failed"
	StateCancelled  = "cancelled"
	StateSuperseded = "superseded" // was live, a newer deploy replaced it
	// StateAwaiting: a pull request from a fork; it builds once someone
	// approves it (POST .../deploys/{id}/approve).
	StateAwaiting = "awaiting-approval"
)

// Repo is an app deployed from a Git repository. Its ID is also the name of
// the project (and of the pod, for a single-image app).
type Repo struct {
	ID          string `json:"id"`
	URL         string `json:"url"`
	Branch      string `json:"branch,omitempty"` // default branch when empty
	Environment string `json:"environment"`      // project environment

	Auth      string `json:"auth"`
	Username  string `json:"username,omitempty"`  // token auth
	Sealed    string `json:"sealed,omitempty"`    // token or SSH private key
	PublicKey string `json:"publicKey,omitempty"` // SSH deploy key to add to the repository
	HostKey   string `json:"hostKey,omitempty"`   // SSH host key seen on the first clone

	// Added from a connected account (auth "account"): clones, statuses,
	// comments and the webhook use the account's credentials.
	Account      string `json:"account,omitempty"`
	Remote       string `json:"remote,omitempty"`       // owner/name (GitLab: group/project) on the host
	RemoteID     int64  `json:"remoteId,omitempty"`     // the host's repository (GitLab: project) id
	Installation int64  `json:"installation,omitempty"` // GitHub App installation that reaches it
	RemoteHook   int64  `json:"remoteHook,omitempty"`   // webhook Cloudify created on the host (removed with the repo)

	Kind      string            `json:"kind"`
	Path      string            `json:"path,omitempty"`    // Dockerfile or compose file, relative to the repository
	Context   string            `json:"context,omitempty"` // build folder (Dockerfile and Railpack), default the repository root
	BuildArgs map[string]string `json:"buildArgs,omitempty"`

	// For a single-image app.
	Port       int               `json:"port,omitempty"`       // the port the app listens on
	HealthPath string            `json:"healthPath,omitempty"` // HTTP health check path; empty: TCP check on Port
	Env        map[string]string `json:"env,omitempty"`        // also the compose file's ${VARIABLES}
	Volumes    []rt.Volume       `json:"volumes,omitempty"`
	MemoryMB   int               `json:"memoryMB,omitempty"`
	CPU        float64           `json:"cpu,omitempty"`

	Node string `json:"node"` // the server that builds (and first runs) the app

	// Push to deploy.
	AutoDeploy   bool   `json:"autoDeploy,omitempty"`   // deploy when the branch is pushed
	HookSealed   string `json:"hookSealed,omitempty"`   // webhook secret
	Provider     string `json:"provider,omitempty"`     // github | gitlab | gitea | forgejo (seen on a webhook)
	StatusSealed string `json:"statusSealed,omitempty"` // API token for commit statuses (when auth is not a token)

	// Preview environments: each pull request gets environment pr-<n>.
	Previews bool `json:"previews,omitempty"`
	// Prune (config): delete the project's pods and endpoints the file leaves out.
	Prune       bool   `json:"prune,omitempty"`
	PreviewHost string `json:"previewHost,omitempty"` // e.g. pr-{n}.app.example.com ({n} is the pull request number)

	CreatedAt time.Time `json:"createdAt"`
	CreatedBy string    `json:"createdBy,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
	Last      *Summary  `json:"last,omitempty"`
}

// Summary is the latest deploy of a repo.
type Summary struct {
	ID     string    `json:"id"`
	State  string    `json:"state"`
	Commit string    `json:"commit,omitempty"`
	At     time.Time `json:"at"`
}

// Deploy is one build and rollout of a commit.
type Deploy struct {
	ID      string            `json:"id"`
	Repo    string            `json:"repo"`
	Node    string            `json:"node"`
	Branch  string            `json:"branch,omitempty"`
	Commit  string            `json:"commit,omitempty"`
	Message string            `json:"message,omitempty"`
	Author  string            `json:"author,omitempty"`
	Kind    string            `json:"kind,omitempty"` // what was detected
	Trigger string            `json:"trigger"`        // manual | push | api
	By      string            `json:"by,omitempty"`
	State   string            `json:"state"`
	Step    string            `json:"step,omitempty"`
	Images  map[string]string `json:"images,omitempty"` // service -> image
	Error   string            `json:"error,omitempty"`
	// RollbackOf is the earlier deploy whose images this one runs again.
	RollbackOf string `json:"rollbackOf,omitempty"`
	// Environment is where it deploys (a preview: pr-<n>); empty means the repo's.
	Environment string `json:"environment,omitempty"`
	PR          int    `json:"pr,omitempty"`
	URL         string `json:"url,omitempty"` // a preview's address
	// Ref is fetched instead of the branch (a fork's pull request:
	// refs/pull/<n>/head); with Commit set, the build refuses any other commit.
	Ref        string    `json:"ref,omitempty"`
	Fork       string    `json:"fork,omitempty"` // the fork a pull request comes from
	ApprovedBy string    `json:"approvedBy,omitempty"`
	ApprovedAt time.Time `json:"approvedAt,omitzero"`
	// Source is the sealed compose source of a compose deploy (for rollbacks).
	Source     string    `json:"source,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
	StartedAt  time.Time `json:"startedAt,omitzero"`
	FinishedAt time.Time `json:"finishedAt,omitzero"`
}

// Done reports whether a deploy has finished one way or another.
func (d Deploy) Done() bool {
	switch d.State {
	case StateLive, StateFailed, StateCancelled, StateSuperseded:
		return true
	}
	return false
}

var (
	refRe  = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`)
	pathRe = regexp.MustCompile(`^[A-Za-z0-9._/ -]{1,300}$`)
)

// cleanRel validates a path inside the repository.
func cleanRel(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil
	}
	c := path.Clean("/" + p)[1:]
	if !pathRe.MatchString(p) || strings.Contains(p, "..") {
		return "", fmt.Errorf("%q must be a path inside the repository", p)
	}
	return c, nil
}

// normalize validates a repo's settings.
func (r *Repo) normalize() error {
	if !api.ValidName(r.ID) {
		return api.BadRequest("name must be lowercase letters, digits and '-' (it becomes the project name)")
	}
	r.URL = strings.TrimSpace(r.URL)
	// Parse the address the way the clone will: go-git reads anything that
	// is neither a URL nor host:path as a local folder (git@x/../../etc).
	if ep, err := transport.NewEndpoint(r.URL); err != nil || ep.Host == "" || strings.HasPrefix(ep.Host, "-") ||
		(ep.Protocol != "https" && ep.Protocol != "http" && ep.Protocol != "ssh") {
		return api.BadRequest("use the repository's https:// address, or git@host:owner/repo.git with a deploy key")
	}
	switch {
	case strings.HasPrefix(r.URL, "https://") || strings.HasPrefix(r.URL, "http://"):
		u, err := url.Parse(r.URL)
		if err != nil || u.Host == "" || u.User != nil {
			return api.BadRequest("the repository address is not valid (and must not contain a password; use token auth)")
		}
		if r.Auth == AuthSSH {
			return api.BadRequest("deploy keys need the repository's SSH address (git@host:owner/repo.git)")
		}
	case strings.HasPrefix(r.URL, "git@") || strings.HasPrefix(r.URL, "ssh://"):
		if r.Auth != AuthSSH {
			return api.BadRequest("an SSH address needs auth ssh (a deploy key)")
		}
	default:
		return api.BadRequest("use the repository's https:// address, or git@host:owner/repo.git with a deploy key")
	}
	if r.Branch != "" && !refRe.MatchString(r.Branch) {
		return api.BadRequest("branch %q is not valid", r.Branch)
	}
	switch r.Auth {
	case "", AuthNone:
		r.Auth, r.Username = AuthNone, ""
	case AuthToken, AuthSSH:
	case AuthAccount:
		if r.Account == "" {
			return api.BadRequest("auth account needs a connected account")
		}
	default:
		return api.BadRequest("auth must be none, token or ssh")
	}
	if r.Auth != AuthAccount {
		r.Account, r.Remote, r.RemoteID, r.Installation = "", "", 0, 0
	}
	switch r.Kind {
	case "":
		r.Kind = KindAuto
	case KindAuto, KindDockerfile, KindCompose, KindRailpack:
	case KindConfig:
		if r.Previews {
			return api.BadRequest("previews are for apps, not project files")
		}
	default:
		return api.BadRequest("kind must be auto, dockerfile, compose, railpack or config")
	}
	var err error
	if r.Path, err = cleanRel(r.Path); err != nil {
		return api.BadRequest("path: %v", err)
	}
	if r.Context, err = cleanRel(r.Context); err != nil {
		return api.BadRequest("context: %v", err)
	}
	if r.Port < 0 || r.Port > 65535 {
		return api.BadRequest("port must be 1 to 65535")
	}
	if r.PreviewHost != "" && (!strings.Contains(r.PreviewHost, "{n}") || strings.ContainsAny(r.PreviewHost, " /:")) {
		return api.BadRequest("the preview address must contain {n} (the pull request number), e.g. pr-{n}.app.example.com")
	}
	if r.HealthPath != "" && !strings.HasPrefix(r.HealthPath, "/") {
		r.HealthPath = "/" + r.HealthPath
	}
	if r.Environment == "" {
		r.Environment = "production"
	}
	if !api.ValidName(r.Environment) {
		return api.BadRequest("environment must be a DNS label")
	}
	for k := range r.BuildArgs {
		if !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(k) {
			return api.BadRequest("build argument %q is not a valid name", k)
		}
	}
	return nil
}

// newDeployKey makes an ed25519 key pair: the private key (OpenSSH PEM) and
// the public key in authorized_keys form.
func newDeployKey(comment string) (private, public string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	block, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return "", "", err
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(block)), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))) + " " + comment, nil
}
