package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/mathiassol/cloudify/internal/cluster"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/mesh"
)

// writeMeshBootstrap saves the peers' mesh identities from the join bundle.
func writeMeshBootstrap(dataDir string, b cluster.JoinBundle) error {
	var peers []mesh.Bootstrap
	for _, p := range b.MeshPeers() {
		peers = append(peers, mesh.Bootstrap{ID: p.ID, Name: p.Name, WGPublicKey: p.WGPublicKey,
			SubnetIndex: p.SubnetIndex, Endpoints: p.MeshEndpoints, RelayHost: p.RelayHost})
	}
	return mesh.WriteBootstrap(dataDir, peers)
}

func joinCmd() *cobra.Command {
	var url, token, caFP, peers, cfgPath, dataDir, name, listen string
	cmd := &cobra.Command{
		Use:   "join",
		Short: "Join an existing Cloudify cluster (used by the join command from the console)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if _, err := os.Stat(cfgPath); err == nil {
				return fmt.Errorf("%s exists: this server already belongs to a cluster", cfgPath)
			}
			if token == "" {
				return fmt.Errorf("--token is required")
			}
			if name == "" {
				name, _ = os.Hostname()
			}
			cfg := core.Config{NodeID: ids.New(), NodeName: name, DataDir: dataDir, PeerListen: ":7443", Listen: listen}
			cfg.Defaults()
			cfg.UpdateKeys = append(cfg.UpdateKeys, extraKeysFromEnv()...)
			cfg.AdvertiseAddrs = cluster.AdvertiseAddrs(cluster.DefaultPeerPort)
			var peerList []string
			for _, p := range strings.Split(peers, ",") {
				if p = strings.TrimSpace(p); p != "" {
					peerList = append(peerList, p)
				}
			}
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			wgPub, err := mesh.PrepareJoin(cfg.DataDir)
			if err != nil {
				return fmt.Errorf("mesh key: %w", err)
			}
			meshEPs := mesh.EndpointsFor(cfg.AdvertiseAddrs, mesh.DefaultPort)
			if pub, err := mesh.DiscoverPublic(mesh.DefaultPort, 3*time.Second); err == nil {
				meshEPs = append(meshEPs, pub.String())
			}
			fmt.Println("  Contacting the cluster…")
			res, err := cluster.Join(ctx, cluster.JoinOptions{URL: url, Token: token, CAFP: caFP, Peers: peerList,
				NodeID: cfg.NodeID, Name: name, Addresses: cfg.AdvertiseAddrs,
				WGPublicKey: wgPub, MeshEndpoints: meshEPs, WaitApproval: 7 * 24 * time.Hour,
				OnPending: func() {
					fmt.Println("  Waiting for approval: approve this server in the console under Nodes.")
				}})
			if err != nil {
				return err
			}
			b := res.Bundle
			keys := filepath.Join(cfg.DataDir, "keys")
			if err := cluster.WriteJoined(keys, []byte(b.CACert), []byte(b.CAKey), []byte(b.NodeCert), res.NodeKey); err != nil {
				return err
			}
			mk, err := base64.StdEncoding.DecodeString(b.MasterKey)
			if err != nil {
				return err
			}
			if err := keyring.Save(filepath.Join(keys, "master.key"), mk); err != nil {
				return err
			}
			if err := writeMeshBootstrap(cfg.DataDir, b); err != nil {
				return err
			}
			cfg.SubnetIndex = b.SubnetIndex
			if err := cfg.Save(cfgPath); err != nil {
				return err
			}
			fmt.Printf("  Joined as %s (pod subnet 10.89.%d.0/24) with %d peer(s).\n", name, b.SubnetIndex, len(b.Peers))
			return nil
		},
	}
	cmd.Flags().StringVar(&url, "url", "", "console URL")
	cmd.Flags().StringVar(&token, "token", "", "join token")
	cmd.Flags().StringVar(&caFP, "ca-fp", "", "expected cluster CA fingerprint")
	cmd.Flags().StringVar(&peers, "peers", "", "comma-separated peer addresses")
	cmd.Flags().StringVar(&cfgPath, "config", core.DefaultConfigPath, "config file to write")
	cmd.Flags().StringVar(&dataDir, "data", "/var/lib/cloudify", "data directory")
	cmd.Flags().StringVar(&name, "name", "", "node name (default: hostname)")
	cmd.Flags().StringVar(&listen, "listen", "", "HTTP listen address (LAN-mode clusters)")
	return cmd
}

// extraKeysFromEnv returns additional trusted release keys passed to the
// installer (CLOUDIFY_EXTRA_KEYS, private release channels). They are saved in
// the config so the updater trusts them and join scripts hand them on.
func extraKeysFromEnv() []string {
	var out []string
	for _, k := range strings.Fields(os.Getenv("CLOUDIFY_EXTRA_KEYS")) {
		if raw, err := base64.StdEncoding.DecodeString(k); err == nil && len(raw) == 32 {
			out = append(out, k)
		}
	}
	return out
}
