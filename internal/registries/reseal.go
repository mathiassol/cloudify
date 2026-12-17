package registries

import (
	"context"

	"github.com/mathiassol/cloudify/internal/core"
)

// Reseal implements core.Resealer (registry logins are bound to their host).
func (m *Module) Reseal(ctx context.Context, shared bool) (core.ResealStats, error) {
	return m.c.ResealFields(ctx, shared, core.SealedField{Col: "registries", Field: "sealed", AD: core.ADField("registry:", "host")})
}
