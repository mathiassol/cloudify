package rt

import (
	"context"
	"strings"

	"github.com/containerd/containerd/v2/core/remotes"
	"github.com/containerd/containerd/v2/core/remotes/docker"
	"github.com/containerd/containerd/v2/core/remotes/docker/config"
)

// RegistryHost canonicalises a registry address: lower case, no scheme or
// path, and every Docker Hub alias becomes "docker.io".
func RegistryHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	h = strings.TrimPrefix(strings.TrimPrefix(h, "https://"), "http://")
	if i := strings.IndexByte(h, '/'); i >= 0 {
		h = h[:i]
	}
	switch h {
	case "index.docker.io", "registry-1.docker.io", "registry.hub.docker.com", "hub.docker.com":
		return "docker.io"
	}
	return h
}

// ImageHost returns the registry host of an image reference ("nginx" and
// "user/app" are on docker.io).
func ImageHost(ref string) string {
	i := strings.IndexByte(ref, '/')
	if i < 0 {
		return "docker.io"
	}
	first := ref[:i]
	if !strings.ContainsAny(first, ".:") && first != "localhost" {
		return "docker.io"
	}
	return RegistryHost(first)
}

// RegistryAuth supplies registry settings for image pulls. Hosts are
// canonical (see RegistryHost).
type RegistryAuth interface {
	// Credentials returns the login for host (empty user: anonymous).
	Credentials(host string) (user, secret string, err error)
	// Insecure reports a registry reached over plain HTTP.
	Insecure(host string) bool
}

// Resolver returns an image resolver that logs in and picks the scheme per
// registry. A nil auth pulls anonymously over HTTPS.
func Resolver(auth RegistryAuth) remotes.Resolver {
	opts := config.HostOptions{}
	if auth != nil {
		opts.Credentials = func(host string) (string, string, error) { return auth.Credentials(RegistryHost(host)) }
	}
	secure := config.ConfigureHosts(context.Background(), opts)
	opts.DefaultScheme = "http"
	plain := config.ConfigureHosts(context.Background(), opts)
	return docker.NewResolver(docker.ResolverOptions{Hosts: func(host string) ([]docker.RegistryHost, error) {
		if auth != nil && auth.Insecure(RegistryHost(host)) {
			return plain(host)
		}
		return secure(host)
	}})
}
