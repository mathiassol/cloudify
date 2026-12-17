package builds

import (
	"context"
	"encoding/json"

	"github.com/mathiassol/cloudify/internal/core"
)

// Reseal implements core.Resealer: repository credentials, webhook secrets,
// status tokens, the compose sources kept for rollbacks, and Git host
// accounts (access tokens, GitHub App keys and webhook secrets).
func (m *Module) Reseal(ctx context.Context, shared bool) (core.ResealStats, error) {
	return m.c.ResealFields(ctx, shared,
		core.SealedField{Col: "git_accounts", Field: "sealed", AD: core.ADField("git-account:", "id")},
		core.SealedField{Col: "repos", Field: "sealed", AD: core.ADField("repo:", "id")},
		core.SealedField{Col: "repos", Field: "hookSealed", AD: core.ADField("repo-hook:", "id")},
		core.SealedField{Col: "repos", Field: "statusSealed", AD: core.ADField("repo-status:", "id")},
		core.SealedField{Col: "repo_deploys", Field: "source", AD: deploySourceAD})
}

// deploySourceAD: a rollback deploy keeps the source sealed for the deploy it
// rolls back (see rollback).
func deploySourceAD(id string, doc map[string]json.RawMessage) []byte {
	if raw, ok := doc["rollbackOf"]; ok {
		var of string
		if json.Unmarshal(raw, &of) == nil && of != "" {
			return []byte("deploy-src:" + of)
		}
	}
	return core.ADField("deploy-src:", "id")(id, doc)
}
