package compose

import (
	"context"

	"github.com/mathiassol/cloudify/internal/core"
)

// Reseal implements core.Resealer (stack sources hold their env values).
func (m *Module) Reseal(ctx context.Context, shared bool) (core.ResealStats, error) {
	return m.c.ResealFields(ctx, shared, core.SealedField{Col: "stacks", Field: "source", AD: core.ADField("stack:", "id")})
}
