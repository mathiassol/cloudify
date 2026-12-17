package auth

import (
	"context"

	"github.com/mathiassol/cloudify/internal/core"
)

// Reseal implements core.Resealer: TOTP secrets, CLI login hand-over tokens
// and SSO client secrets. Short-lived sealed cookies (passkey and SSO
// ceremonies) are not stored; they still open with their generation.
func (m *Module) Reseal(ctx context.Context, shared bool) (core.ResealStats, error) {
	return m.c.ResealFields(ctx, shared,
		core.SealedField{Col: colUsers, Field: "totpSealed", AD: core.ADField("totp:", "id")},
		core.SealedField{Col: colUsers, Field: "totpPending", AD: core.ADField("totp:", "id")},
		core.SealedField{Col: colDevice, Field: "tokenSeal", AD: core.ADField("device:", "id")},
		core.SealedField{Col: colSSO, Field: "secretSealed", AD: core.ADField("sso:", "id")})
}
