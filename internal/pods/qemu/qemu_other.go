//go:build !linux

package qemu

import (
	"context"
	"io"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// Runtime is a stub on non-Linux hosts.
type Runtime struct{}

func New(podDir, imagesDir string) *Runtime                          { return &Runtime{} }
func (r *Runtime) SetSigner(ssh.Signer)                              {}
func (r *Runtime) Name() string                                      { return rt.IsolationVM }
func (r *Runtime) Available(context.Context) error                   { return rt.ErrUnavailable }
func (r *Runtime) Ensure(context.Context, *rt.Instance) error        { return rt.ErrUnavailable }
func (r *Runtime) Stop(context.Context, string, time.Duration) error { return nil }
func (r *Runtime) Remove(context.Context, string) error              { return nil }
func (r *Runtime) State(context.Context, string) (rt.State, error) {
	return rt.State{Phase: rt.PhaseMissing}, nil
}
func (r *Runtime) Exec(context.Context, string, rt.ExecRequest) (rt.Process, error) {
	return nil, rt.ErrUnavailable
}
func (r *Runtime) Stats(context.Context, string) (rt.Stats, error) {
	return rt.Stats{}, rt.ErrUnavailable
}
func (r *Runtime) RootFS(context.Context, string) (string, error) { return "", rt.ErrNoRootFS }
func (r *Runtime) LogPath(string) string                          { return "" }
func (r *Runtime) SFTP(context.Context, string) (*sftp.Client, io.Closer, error) {
	return nil, nil, rt.ErrUnavailable
}
