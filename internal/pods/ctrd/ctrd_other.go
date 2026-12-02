//go:build !linux

package ctrd

import (
	"context"
	"time"

	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// Runtime is a stub on non-Linux hosts.
type Runtime struct{ isolation string }

func New(isolation, socket, stateDir string) *Runtime                { return &Runtime{isolation: isolation} }
func (r *Runtime) Name() string                                      { return r.isolation }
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
func (r *Runtime) LogPath(name string) string                     { return "" }
