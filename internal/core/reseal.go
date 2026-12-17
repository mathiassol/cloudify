package core

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/store"
)

// Resealer modules re-encrypt the values they sealed with the cluster master
// key, so they use the current key generation after a key rotation (a stolen
// older key then opens nothing that is read later). The rotation calls it
// once with shared=true on one server (replicated collections) and on every
// server with shared=false (its own local collections and files). It must be
// idempotent: values already at the current generation are skipped.
type Resealer interface {
	Reseal(ctx context.Context, shared bool) (ResealStats, error)
}

// ResealStats counts what a re-seal pass did.
type ResealStats struct {
	Resealed int `json:"resealed"`
	// Failed values could not be opened (wrong associated data, damaged);
	// they stay as they were, still readable with their old generation.
	Failed int `json:"failed"`
}

// Add sums two passes.
func (s ResealStats) Add(o ResealStats) ResealStats {
	return ResealStats{Resealed: s.Resealed + o.Resealed, Failed: s.Failed + o.Failed}
}

// SealedField describes a top-level string field holding a Keys.Seal value.
type SealedField struct {
	Col   string
	Field string
	// AD returns the associated data the value was sealed with.
	AD func(id string, doc map[string]json.RawMessage) []byte
}

// ADConst is associated data that is the same for every document.
func ADConst(ad string) func(string, map[string]json.RawMessage) []byte {
	return func(string, map[string]json.RawMessage) []byte { return []byte(ad) }
}

// ADField is prefix + a string field of the document ("id" falls back to the
// document id).
func ADField(prefix, field string) func(string, map[string]json.RawMessage) []byte {
	return func(id string, doc map[string]json.RawMessage) []byte {
		var v string
		if raw, ok := doc[field]; ok {
			_ = json.Unmarshal(raw, &v)
		}
		if v == "" && field == "id" {
			v = id
		}
		return []byte(prefix + v)
	}
}

// IsLocalCollection reports whether a collection never replicates.
func IsLocalCollection(col string) bool { return strings.HasPrefix(col, store.LocalPrefix) }

// ResealFields re-seals the given fields with the current key generation:
// replicated collections when shared, local ones otherwise.
func (c *Core) ResealFields(ctx context.Context, shared bool, fields ...SealedField) (ResealStats, error) {
	var st ResealStats
	for _, f := range fields {
		if IsLocalCollection(f.Col) == shared {
			continue
		}
		docs, err := c.Store.ListRaw(f.Col)
		if err != nil {
			return st, err
		}
		var swaps []store.Swap
		for _, d := range docs {
			if err := ctx.Err(); err != nil {
				return st, err
			}
			var doc map[string]json.RawMessage
			if json.Unmarshal(d.JSON, &doc) != nil {
				continue
			}
			raw, ok := doc[f.Field]
			if !ok {
				continue
			}
			next, changed, err := ResealValue(c.Keys, raw, f.AD(d.ID, doc))
			if err != nil {
				c.Log.Warn("re-seal: cannot open a sealed value", "collection", f.Col, "id", d.ID, "field", f.Field, "err", err)
				st.Failed++
				continue
			}
			if changed {
				swaps = append(swaps, store.Swap{Col: f.Col, ID: d.ID, Field: f.Field, Old: raw, New: next})
			}
		}
		// A value changed meanwhile is skipped here, and a real edit made
		// anywhere wins over the rewrite (see store.SwapFields).
		n, err := c.Store.SwapFields(swaps)
		if err != nil {
			return st, err
		}
		st.Resealed += n
	}
	return st, nil
}

// ResealValue re-seals one stored JSON string under the current generation.
// It reports changed=false for empty values and values already current.
func ResealValue(keys *keyring.Keyring, raw json.RawMessage, ad []byte) (string, bool, error) {
	var sealed string
	if json.Unmarshal(raw, &sealed) != nil || sealed == "" {
		return "", false, nil
	}
	next, changed, err := ResealString(keys, sealed, ad)
	return next, changed, err
}

// ResealString re-seals one sealed string under the current generation.
func ResealString(keys *keyring.Keyring, sealed string, ad []byte) (string, bool, error) {
	if sealed == "" {
		return sealed, false, nil
	}
	if cur, _ := keys.Current(); keyring.GenOf(sealed) == cur {
		return sealed, false, nil
	}
	plain, err := keys.Open(sealed, ad)
	if err != nil {
		return sealed, false, err
	}
	next, err := keys.Seal(plain, ad)
	if err != nil {
		return sealed, false, err
	}
	return next, true, nil
}
