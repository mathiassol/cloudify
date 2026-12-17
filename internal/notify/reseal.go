package notify

import (
	"context"

	"github.com/mathiassol/cloudify/internal/core"
)

// Reseal implements core.Resealer (channel secrets: webhook URLs, tokens).
func (m *Module) Reseal(ctx context.Context, shared bool) (core.ResealStats, error) {
	return m.c.ResealFields(ctx, shared, core.SealedField{Col: "notify_channels", Field: "secret", AD: core.ADField("notify:", "id")})
}
