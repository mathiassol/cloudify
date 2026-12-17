package core

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mathiassol/cloudify/internal/keyring"
	"github.com/mathiassol/cloudify/internal/store"
)

func TestResealFields(t *testing.T) {
	st, err := store.OpenMemory("reseal")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	k, _ := keyring.New(keyring.Generate())
	c := New(Config{NodeID: "n1"}, st, nil)
	c.Keys = k
	seal := func(v, ad string) string { s, _ := k.Seal([]byte(v), []byte(ad)); return s }
	_ = st.Put("things", "a", map[string]any{"id": "a", "secret": seal("va", "thing:a")})
	_ = st.Put("things", "b", map[string]any{"id": "b", "secret": seal("vb", "thing:WRONG")})
	_ = st.Put("things", "c", map[string]any{"id": "c"})
	_ = st.Put("local.things", "l", map[string]any{"id": "l", "secret": seal("vl", "thing:l")})
	_ = k.AddPending(2, keyring.Generate())
	_ = k.Promote(2)
	f := []SealedField{{Col: "things", Field: "secret", AD: ADField("thing:", "id")}, {Col: "local.things", Field: "secret", AD: ADField("thing:", "id")}}
	get := func(col, id string) string {
		raw, _, _ := st.GetRaw(col, id)
		var d struct {
			Secret string `json:"secret"`
		}
		_ = json.Unmarshal(raw, &d)
		return d.Secret
	}

	s, err := c.ResealFields(context.Background(), true, f...)
	if err != nil || s.Resealed != 1 || s.Failed != 1 {
		t.Fatalf("shared pass: %+v %v", s, err)
	}
	if keyring.GenOf(get("things", "a")) != 2 || keyring.GenOf(get("local.things", "l")) != 1 {
		t.Fatal("shared pass touched the wrong values")
	}
	if p, err := k.Open(get("things", "a"), []byte("thing:a")); err != nil || string(p) != "va" {
		t.Fatalf("re-sealed value: %q %v", p, err)
	}
	if keyring.GenOf(get("things", "b")) != 1 {
		t.Fatal("a value that does not open must stay as it was")
	}
	// Idempotent: a second pass changes nothing.
	if s, _ := c.ResealFields(context.Background(), true, f...); s.Resealed != 0 {
		t.Fatalf("second pass re-sealed %d", s.Resealed)
	}
	if s, _ := c.ResealFields(context.Background(), false, f...); s.Resealed != 1 || keyring.GenOf(get("local.things", "l")) != 2 {
		t.Fatalf("local pass: %+v", s)
	}

	// SwapFields never overwrites a value changed since it was read.
	raw, _, _ := st.GetRaw("things", "a")
	var doc map[string]json.RawMessage
	_ = json.Unmarshal(raw, &doc)
	_ = st.Put("things", "a", map[string]any{"secret": seal("changed", "thing:a")})
	if n, _ := st.SwapFields([]store.Swap{{Col: "things", ID: "a", Field: "secret", Old: doc["secret"], New: "stale"},
		{Col: "things", ID: "c", Field: "secret", Old: json.RawMessage(`"x"`), New: "y"}}); n != 0 {
		t.Fatal("swap overwrote a newer value or wrote a missing field")
	}
}
