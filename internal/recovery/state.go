package recovery

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/mathiassol/cloudify/internal/cluster"
	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/nodes"
	"github.com/mathiassol/cloudify/internal/store"
)

// Build collects the running cluster's identity and state.
func Build(c *core.Core, version string) (*Bundle, error) {
	keys := c.Cfg.DataPath("keys")
	caCert, err := os.ReadFile(filepath.Join(keys, "ca.crt"))
	if err != nil {
		return nil, fmt.Errorf("read cluster CA: %w", err)
	}
	caKey, err := os.ReadFile(filepath.Join(keys, "ca.key"))
	if err != nil {
		return nil, fmt.Errorf("read cluster CA key: %w", err)
	}
	docs, err := c.Store.ExportDocs(Keep)
	if err != nil {
		return nil, err
	}
	// Every generation, pending ones too (marked as such): during a rotation
	// other servers may already seal with a generation this one has not made
	// current yet, and the rebuilt cluster must open all of it.
	ks := c.Keys.Export()
	b := &Bundle{Format: FormatFor(ks), CreatedAt: time.Now().UTC(), FromNode: c.NodeID, Version: version,
		MasterKey: c.Keys.Master(), Keys: &ks, CACert: caCert, CAKey: caKey, Docs: docs}
	if raw, ok, _ := c.Store.GetRaw("settings", "cluster"); ok {
		var s struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(raw, &s) == nil {
			b.ClusterName = s.Name
		}
	}
	ns, _ := store.NewCollection[nodes.Node](c.Store, "nodes").List()
	for _, n := range ns {
		if !n.Removed {
			b.Servers = append(b.Servers, Server{ID: n.ID, Name: n.Name})
		}
	}
	return b, nil
}

// WriteKeys puts the cluster's keys into a fresh data directory, so the
// server that starts there is part of the same cluster: it opens the
// secrets sealed with the master key and issues itself a certificate from
// the cluster CA.
func WriteKeys(b *Bundle, dataDir string) error {
	keys := filepath.Join(dataDir, "keys")
	for _, f := range []string{"master.key", "ca.crt", "ca.key", "node.crt", "node.key"} {
		if _, err := os.Stat(filepath.Join(keys, f)); err == nil {
			return fmt.Errorf("%s already has cluster keys; restore into an empty data directory", keys)
		}
	}
	if b.Keys != nil && len(b.Keys.Generations) > 0 {
		// The rebuilt cluster has no rotation in progress: a pending
		// generation is held for opening data only, and the transition is
		// over (only the current generation verifies signatures).
		ks := *b.Keys
		ks.Pending, ks.MACFloor = 0, ks.Current
		if err := keyring.WriteExport(keys, ks); err != nil {
			return err
		}
	} else if err := keyring.Save(filepath.Join(keys, "master.key"), b.MasterKey); err != nil {
		return err
	}
	return cluster.WriteCA(keys, b.CACert, b.CAKey)
}

// Imported summarises what a restore brought back.
type Imported struct {
	Docs  int
	Pods  []string // pods that ran on the old servers (their data comes from backups)
	Users int
}

// ImportState writes the bundle's documents into a new store.
func ImportState(st *store.Store, b *Bundle) (Imported, error) {
	var out Imported
	if st == nil {
		return out, errors.New("no store")
	}
	for _, d := range b.Docs {
		if !Keep(d.Col) {
			continue
		}
		if err := st.ImportDoc(d.Col, d.ID, d.JSON); err != nil {
			return out, err
		}
		out.Docs++
		switch d.Col {
		case "pods":
			out.Pods = append(out.Pods, d.ID)
		case "users":
			out.Users++
		}
	}
	return out, nil
}
