package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mathiassol/cloudify/internal/core"
	"github.com/mathiassol/cloudify/internal/fsutil"
	"github.com/mathiassol/cloudify/internal/recovery"
)

// The cluster's recovery file is stored at every destination once a day,
// tagged clusterStateTag and encrypted with the destination's recovery key.
// A new server can then rebuild the whole cluster from the destination and
// the recovery key alone (cloudifyd recover).
const clusterStateTag = "cluster-state"

type bundler interface {
	Bundle() (*recovery.Bundle, error)
}

func (m *Module) storeClusterState(ctx context.Context, d Destination) {
	err := m.writeClusterState(ctx, d)
	st := d.Status
	st.ClusterStateAt, st.ClusterStateError = m.Now().UTC(), ""
	if err != nil {
		st.ClusterStateError = err.Error()
		m.log.Warn("cluster recovery copy failed", "destination", d.Name, "err", err)
		m.c.RaiseAlert(core.Alert{Kind: "backup.failed", Severity: core.SeverityWarning, Key: "cluster-state:" + d.ID,
			Title: "Could not store the cluster recovery file at " + d.Name, Message: err.Error(), Link: "/settings/backups"})
	} else {
		m.c.RaiseAlert(core.Alert{Kind: "backup.ok", Key: "cluster-state:" + d.ID, Resolved: true,
			Title: "The cluster recovery file is stored at " + d.Name + " again", Link: "/settings/backups"})
	}
	_, _ = m.dests.PatchLive(d.ID, map[string]any{"status": st})
}

func (m *Module) writeClusterState(ctx context.Context, d Destination) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	bm, ok := m.c.Module("recovery").(bundler)
	if !ok {
		return errors.New("recovery module missing")
	}
	b, err := bm.Bundle()
	if err != nil {
		return err
	}
	sec, err := m.secret(d)
	if err != nil {
		return err
	}
	data, err := recovery.Seal(b, sec.Password)
	if err != nil {
		return err
	}
	dir := filepath.Join(m.dir, "stage", "_cluster-state")
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := fsutil.WriteFile(filepath.Join(dir, "cluster.cfy"), data, 0o600); err != nil {
		return err
	}
	repo, err := m.connect(ctx, d)
	if err != nil {
		return err
	}
	if _, err := repo.backup(ctx, host, []string{"cloudify", clusterStateTag}, []string{dir}); err != nil {
		return explain(d, err)
	}
	return repo.forget(ctx, host, []string{clusterStateTag}, Retention{Last: 7, Daily: 14, Weekly: 8}, false)
}

// Source describes where to fetch a recovery file from on a fresh server.
type Source struct {
	DestinationInput
	SSHKeyFile string // SFTP: a private key that the account accepts
}

// FetchClusterState downloads the newest cluster recovery file from a
// destination, using only its location and recovery key (no cluster keys).
func FetchClusterState(ctx context.Context, dataDir string, src Source) ([]byte, time.Time, error) {
	d := Destination{ID: "recover", Type: src.Type, Endpoint: strings.TrimSuffix(src.Endpoint, "/"), Bucket: src.Bucket,
		Region: src.Region, Host: src.Host, Port: src.Port, User: src.User, Path: src.Path}
	if err := src.validate(); err != nil {
		return nil, time.Time{}, err
	}
	if src.Password == "" {
		return nil, time.Time{}, errors.New("the destination's recovery key is required")
	}
	bin, err := resticPath(ctx, dataDir)
	if err != nil {
		return nil, time.Time{}, err
	}
	work, err := os.MkdirTemp(dataDir, "recover-")
	if err != nil {
		return nil, time.Time{}, err
	}
	defer os.RemoveAll(work)
	r := &repo{bin: bin, location: location(d), cacheDir: filepath.Join(work, "cache"), env: []string{"RESTIC_PASSWORD=" + src.Password}}
	switch d.Type {
	case TypeS3:
		r.env = append(r.env, "AWS_ACCESS_KEY_ID="+src.AccessKey, "AWS_SECRET_ACCESS_KEY="+src.SecretKey)
		if d.Region != "" {
			r.env = append(r.env, "AWS_DEFAULT_REGION="+d.Region)
		}
	case TypeSFTP:
		if src.SSHKeyFile == "" {
			return nil, time.Time{}, errors.New("SFTP needs --ssh-key: a private key the SFTP account accepts")
		}
		port := d.Port
		if port == 0 {
			port = 22
		}
		r.extra = []string{"-o", fmt.Sprintf("sftp.command=ssh -i %s -p %d -o IdentitiesOnly=yes -o BatchMode=yes -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=%s %s@%s -s sftp",
			src.SSHKeyFile, port, filepath.Join(work, "known_hosts"), d.User, d.Host)}
	}
	if _, err := r.open(ctx, false); err != nil {
		if errors.Is(err, ErrNoRepo) {
			return nil, time.Time{}, errors.New("no Cloudify backups at this location")
		}
		return nil, time.Time{}, explain(d, err)
	}
	snaps, err := r.snapshots(ctx, host, []string{clusterStateTag})
	if err != nil {
		return nil, time.Time{}, explain(d, err)
	}
	if len(snaps) == 0 {
		return nil, time.Time{}, errors.New("this destination holds backups but no cluster recovery file yet (it is stored once a day)")
	}
	newest := snaps[0]
	for _, s := range snaps {
		if s.Time.After(newest.Time) {
			newest = s
		}
	}
	out := filepath.Join(work, "out")
	if err := r.restore(ctx, newest.ID, out, nil); err != nil {
		return nil, time.Time{}, explain(d, err)
	}
	var found string
	_ = filepath.WalkDir(out, func(p string, de fs.DirEntry, err error) error {
		if err == nil && !de.IsDir() && de.Name() == "cluster.cfy" {
			found = p
			return fs.SkipAll
		}
		return nil
	})
	if found == "" {
		return nil, time.Time{}, errors.New("the newest cluster-state backup has no recovery file")
	}
	data, err := os.ReadFile(found)
	return data, newest.Time, err
}
