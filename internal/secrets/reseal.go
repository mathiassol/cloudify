package secrets

import (
	"context"

	"github.com/mathiassol/cloudify/internal/core"
)

// Reseal implements core.Resealer: cluster-wide secrets on one server, each
// server's local secrets on that server.
func (m *Module) Reseal(ctx context.Context, shared bool) (core.ResealStats, error) {
	return m.c.ResealFields(ctx, shared,
		core.SealedField{Col: "secrets", Field: "sealed", AD: core.ADField("secret:", "id")},
		core.SealedField{Col: "local.secrets", Field: "sealed", AD: core.ADField("secret:", "id")})
}
