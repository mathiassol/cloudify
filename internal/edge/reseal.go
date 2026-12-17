package edge

import (
	"context"
	"encoding/json"

	"github.com/mathiassol/cloudify/internal/core"
)

// Reseal implements core.Resealer: the Cloudflare API token and the console
// tunnel token (cluster settings), and this server's own relay tunnel token
// (kept outside the replicated store).
func (m *Module) Reseal(ctx context.Context, shared bool) (core.ResealStats, error) {
	st, err := m.c.ResealFields(ctx, shared,
		core.SealedField{Col: "settings", Field: "cfToken", AD: core.ADConst("cf-token")},
		core.SealedField{Col: "settings", Field: "tunnelToken", AD: core.ADConst("tunnel-token")})
	if err != nil || shared {
		return st, err
	}
	nodeTunnelMu.Lock()
	defer nodeTunnelMu.Unlock()
	b, ok := m.c.Store.GetMeta("node-tunnel")
	if !ok {
		return st, nil
	}
	var nt nodeTunnelState
	if json.Unmarshal(b, &nt) != nil {
		return st, nil
	}
	next, changed, err := core.ResealString(m.c.Keys, nt.Token, []byte("node-tunnel-token"))
	if err != nil {
		m.log.Warn("re-seal: cannot open the relay tunnel token", "err", err)
		st.Failed++
		return st, nil
	}
	if !changed {
		return st, nil
	}
	nt.Token = next
	b, _ = json.Marshal(nt)
	if err := m.c.Store.SetMeta("node-tunnel", b); err != nil {
		return st, err
	}
	st.Resealed++
	return st, nil
}
