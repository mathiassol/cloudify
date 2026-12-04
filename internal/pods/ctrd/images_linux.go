//go:build linux

package ctrd

import (
	"context"
	"fmt"
	"strings"
	"sync"

	containerd "github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/core/images"
	"github.com/containerd/errdefs"

	"github.com/mathiassol/cloudify/internal/pods/rt"
)

var _ rt.Images = (*Runtime)(nil)

// pinName is the image record that keeps a previous image alive.
func pinName(key string) string {
	key = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '.' {
			return r
		}
		return '-'
	}, strings.ToLower(key))
	return "cloudify.local/pinned/" + key + ":previous"
}

func (r *Runtime) ImageDigest(ctx context.Context, ref string) (string, error) {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return "", err
	}
	img, err := c.ImageService().Get(ctx, normalizeRef(ref))
	if errdefs.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return img.Target.Digest.String(), nil
}

func (r *Runtime) refLock(ref string) *sync.Mutex {
	r.mu.Lock()
	defer r.mu.Unlock()
	lk := r.pulls[ref]
	if lk == nil {
		lk = &sync.Mutex{}
		r.pulls[ref] = lk
	}
	return lk
}

func (r *Runtime) PullImage(ctx context.Context, ref string, auth rt.RegistryAuth) (string, error) {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return "", err
	}
	ref = normalizeRef(ref)
	lk := r.refLock(ref)
	lk.Lock()
	defer lk.Unlock()
	img, err := c.Pull(ctx, ref, containerd.WithPullUnpack, containerd.WithResolver(rt.Resolver(auth)))
	if err != nil {
		return "", fmt.Errorf("pull %s: %w%s", ref, err, pullHint(ref, err))
	}
	return img.Target().Digest.String(), nil
}

func (r *Runtime) PinImage(ctx context.Context, ref, key string) error {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return err
	}
	is := c.ImageService()
	cur, err := is.Get(ctx, normalizeRef(ref))
	if err != nil {
		return fmt.Errorf("image %s: %w", ref, err)
	}
	pin := images.Image{Name: pinName(key), Target: cur.Target, Labels: map[string]string{"cloudify.pinned-from": cur.Name}}
	if _, err := is.Update(ctx, pin, "target", "labels"); errdefs.IsNotFound(err) {
		_, err = is.Create(ctx, pin)
		return err
	} else {
		return err
	}
}

func (r *Runtime) RestoreImage(ctx context.Context, ref, key string) error {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return err
	}
	is := c.ImageService()
	pin, err := is.Get(ctx, pinName(key))
	if err != nil {
		return fmt.Errorf("previous image: %w", err)
	}
	name := normalizeRef(ref)
	lk := r.refLock(name)
	lk.Lock()
	defer lk.Unlock()
	if _, err := is.Update(ctx, images.Image{Name: name, Target: pin.Target}, "target"); errdefs.IsNotFound(err) {
		_, err = is.Create(ctx, images.Image{Name: name, Target: pin.Target})
		return err
	} else {
		return err
	}
}

func (r *Runtime) UnpinImage(ctx context.Context, key string) error {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return err
	}
	if err := c.ImageService().Delete(ctx, pinName(key)); err != nil && !errdefs.IsNotFound(err) {
		return err
	}
	return nil
}

func (r *Runtime) MovePin(ctx context.Context, from, to string) error {
	ctx = ns(ctx)
	c, err := r.cli()
	if err != nil {
		return err
	}
	is := c.ImageService()
	src, err := is.Get(ctx, pinName(from))
	if err != nil {
		return err
	}
	dst := images.Image{Name: pinName(to), Target: src.Target, Labels: src.Labels}
	if _, err := is.Update(ctx, dst, "target", "labels"); errdefs.IsNotFound(err) {
		if _, err := is.Create(ctx, dst); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return is.Delete(ctx, pinName(from))
}
