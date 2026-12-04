package ctrd

import (
	"context"
	"fmt"
	"os"
	"syscall"

	containerd "github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/core/mount"
	"github.com/containerd/containerd/v2/defaults"
	"github.com/containerd/continuity/fs"
	"github.com/opencontainers/image-spec/identity"

	"github.com/mathiassol/cloudify/internal/ids"
)

// seedVolumes gives newly created volumes what the image has at their mount
// path, the way Docker fills a new named volume: its files, and above all
// its owner and permissions. Without this, an image that runs as a non-root
// user (and expects to own its data folder) cannot write to the volume.
// dirs maps a mount path in the image to the new, empty volume folder.
func seedVolumes(ctx context.Context, c *containerd.Client, img containerd.Image, name string, dirs map[string]string) error {
	if len(dirs) == 0 {
		return nil
	}
	diffIDs, err := img.RootFS(ctx)
	if err != nil {
		return err
	}
	sn := c.SnapshotService(defaults.DefaultSnapshotter)
	key := name + "-volseed-" + ids.Random(4)
	mounts, err := sn.View(ctx, key, identity.ChainID(diffIDs).String())
	if err != nil {
		return err
	}
	defer sn.Remove(context.WithoutCancel(ctx), key)
	return mount.WithReadonlyTempMount(ctx, mounts, func(root string) error {
		for path, dst := range dirs {
			src, err := fs.RootPath(root, path)
			if err != nil {
				continue
			}
			st, err := os.Stat(src)
			if err != nil || !st.IsDir() {
				continue // not in the image: the volume stays an empty folder
			}
			if err := fs.CopyDir(dst, src); err != nil {
				return fmt.Errorf("seed volume %s: %w", path, err)
			}
			// CopyDir copies the contents; the folder itself takes the image
			// folder's owner and mode too.
			if sys, ok := st.Sys().(*syscall.Stat_t); ok {
				if err := os.Lchown(dst, int(sys.Uid), int(sys.Gid)); err != nil {
					return err
				}
			}
			if err := os.Chmod(dst, st.Mode().Perm()|st.Mode()&(os.ModeSetgid|os.ModeSticky)); err != nil {
				return err
			}
		}
		return nil
	})
}
