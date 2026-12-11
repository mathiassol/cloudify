// Package daemon assembles a cloudifyd node from its modules.
package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strconv"

	"github.com/mathiassol/cloudify/internal/access"
	"github.com/mathiassol/cloudify/internal/auth"
	"github.com/mathiassol/cloudify/internal/backup"
	"github.com/mathiassol/cloudify/internal/builds"
	"github.com/mathiassol/cloudify/internal/catalog"
	"github.com/mathiassol/cloudify/internal/cluster"
	"github.com/mathiassol/cloudify/internal/compose"
	"github.com/mathiassol/cloudify/internal/console"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/edge"
	"github.com/mathiassol/cloudify/internal/imageupdates"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/logs"
	"github.com/mathiassol/cloudify/internal/mesh"
	"github.com/mathiassol/cloudify/internal/metrics"
	"github.com/mathiassol/cloudify/internal/migrate"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/notify"
	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/projectconf"
	"github.com/mathiassol/cloudify/internal/recovery"
	"github.com/mathiassol/cloudify/internal/registries"
	"github.com/mathiassol/cloudify/internal/schedules"
	"github.com/mathiassol/cloudify/internal/secrets"
	"github.com/mathiassol/cloudify/internal/snapshots"
	"github.com/mathiassol/cloudify/internal/store"
	"github.com/mathiassol/cloudify/internal/templates"
	"github.com/mathiassol/cloudify/internal/updater"
	"github.com/mathiassol/cloudify/scripts"
)

// Node is an assembled daemon.
type Node struct {
	Core *core.Core
	Auth *auth.Module
}

// Build opens state and registers all modules. Callers Init/Start the core.
func Build(cfg core.Config, log *slog.Logger) (*Node, error) {
	cfg.Defaults()
	if len(cfg.AdvertiseAddrs) == 0 && cfg.PeerListen != "" {
		cfg.AdvertiseAddrs = cluster.AdvertiseAddrs(peerPort(cfg.PeerListen))
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	st, err := store.Open(cfg.DataPath("state.db"), cfg.NodeID)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	keys, err := keyring.LoadOrCreate(cfg.DataPath("keys", "master.key"))
	if err != nil {
		return nil, fmt.Errorf("keyring: %w", err)
	}
	c := core.New(cfg, st, log)
	c.Keys = keys
	n := &Node{Core: c, Auth: auth.New()}
	c.Register(n.Auth)
	for _, m := range extraModules(c) {
		c.Register(m)
	}
	cluster.InstallScript = scripts.Install
	c.Register(cluster.New(), mesh.New(), access.New(), snapshots.New(), backup.New(), recovery.New(), metrics.New(), logs.New(), compose.New(), builds.New(), catalog.New(), registries.New(), schedules.New(), imageupdates.New(), updater.New(), notify.New())
	pc := projectconf.New()
	if sm, ok := c.Module("secrets").(*secrets.Module); ok {
		pc.Secrets = sm.ProjectHas
	}
	c.Register(pc)
	mig := migrate.New()
	if em, ok := c.Module("edge").(*edge.Module); ok {
		mig.Endpoints = func(ctx context.Context, host, pod string, p migrate.Publish, by string) error {
			_, err := em.Create(ctx, edge.CreateInput{Host: host, Kind: p.Protocol, Pod: pod, Port: p.Port, PublicPort: p.Public}, by)
			return err
		}
		mig.HTTPEndpoint = func(ctx context.Context, host, pod string, port int, by string) error {
			_, err := em.Create(ctx, edge.CreateInput{Host: host, Kind: edge.KindHTTP, Pod: pod, Port: port}, by)
			return err
		}
	}
	c.Register(mig)
	c.Register(console.New()) // last: catch-all route
	return n, nil
}

// extraModules is extended as modules are added (pods, network, ...).
func extraModules(c *core.Core) []core.Module {
	return []core.Module{nodes.New(), pods.New(), secrets.New(), templates.New(), edge.New()}
}

func peerPort(listen string) int {
	_, p, err := net.SplitHostPort(listen)
	if err != nil {
		return cluster.DefaultPeerPort
	}
	n, err := strconv.Atoi(p)
	if err != nil || n == 0 {
		return cluster.DefaultPeerPort
	}
	return n
}
