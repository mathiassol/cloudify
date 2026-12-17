package backup

import (
	"context"

	"github.com/mathiassol/cloudify/internal/core"
)

// Reseal implements core.Resealer (destination credentials). The pod secrets
// a restore writes belong to the secrets module.
func (m *Module) Reseal(ctx context.Context, shared bool) (core.ResealStats, error) {
	return m.c.ResealFields(ctx, shared, core.SealedField{Col: "backup_destinations", Field: "secret", AD: core.ADField("backup:", "id")})
}
