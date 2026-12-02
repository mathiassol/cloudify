package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/mathiassol/cloudify/internal/cluster"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/ids"
	"github.com/mathiassol/cloudify/internal/keyring"
)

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
			fmt.Println("  Contacting the cluster…")
			res, err := cluster.Join(ctx, cluster.JoinOptions{URL: url, Token: token, CAFP: caFP, Peers: peerList,
				NodeID: cfg.NodeID, Name: name, Addresses: cfg.AdvertiseAddrs})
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
