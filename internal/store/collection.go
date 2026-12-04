package store

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Collection is a typed view over a store collection. T must marshal to a
// JSON object; its top-level fields are the LWW registers.
type Collection[T any] struct {
	S    *Store
	Name string
}

// NewCollection returns a typed collection.
func NewCollection[T any](s *Store, name string) Collection[T] {
	return Collection[T]{S: s, Name: name}
}

// Get returns the document with id.
func (c Collection[T]) Get(id string) (T, bool, error) {
	var v T
	raw, ok, err := c.S.GetRaw(c.Name, id)
	if err != nil || !ok {
		return v, ok, err
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, false, fmt.Errorf("store: decode %s/%s: %w", c.Name, id, err)
	}
	return v, true, nil
}

// MustGet is Get returning ErrNotFound when missing.
func (c Collection[T]) MustGet(id string) (T, error) {
	v, ok, err := c.Get(id)
	if err != nil {
		return v, err
	}
	if !ok {
		return v, ErrNotFound
	}
	return v, nil
}

// List returns all live documents.
func (c Collection[T]) List() ([]T, error) {
	docs, err := c.S.ListRaw(c.Name)
	if err != nil {
		return nil, err
	}
	return decodeDocs[T](c.Name, docs)
}

// FindBy returns documents whose top-level field equals value.
func (c Collection[T]) FindBy(field string, value any) ([]T, error) {
	docs, err := c.S.FindBy(c.Name, field, value)
	if err != nil {
		return nil, err
	}
	return decodeDocs[T](c.Name, docs)
}

func decodeDocs[T any](col string, docs []Doc) ([]T, error) {
	out := make([]T, 0, len(docs))
	for _, d := range docs {
		var v T
		if err := json.Unmarshal(d.JSON, &v); err != nil {
			return nil, fmt.Errorf("store: decode %s/%s: %w", col, d.ID, err)
		}
		out = append(out, v)
	}
	return out, nil
}

// Put writes v, emitting changes only for fields that differ from the stored
// document. Fields absent from v but present before are cleared.
func (c Collection[T]) Put(id string, v T) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	var next map[string]json.RawMessage
	if err := json.Unmarshal(b, &next); err != nil {
		return fmt.Errorf("store: %s value must be a JSON object: %w", c.Name, err)
	}
	prev := map[string]json.RawMessage{}
	if raw, ok := c.S.getAnyRaw(c.Name, id); ok {
		_ = json.Unmarshal(raw, &prev)
	}
	diff := map[string]json.RawMessage{}
	for k, nv := range next {
		if pv, ok := prev[k]; !ok || !bytes.Equal(pv, nv) {
			diff[k] = nv
		}
	}
	for k := range prev {
		if _, ok := next[k]; !ok {
			diff[k] = json.RawMessage("null")
		}
	}
	if len(diff) == 0 {
		// Still make sure a tombstoned doc is revived.
		if _, live, _ := c.S.GetRaw(c.Name, id); !live {
			diff[DeletedField] = json.RawMessage("false")
		}
	}
	return c.S.putRaw(c.Name, id, diff)
}

// Patch merges individual fields. It revives a deleted document; background
// writers should use PatchLive.
func (c Collection[T]) Patch(id string, fields map[string]any) error {
	return c.S.Put(c.Name, id, fields)
}

// PatchLive merges fields only if the document exists and is not deleted.
func (c Collection[T]) PatchLive(id string, fields map[string]any) (bool, error) {
	return c.S.PatchLive(c.Name, id, fields)
}

// Delete tombstones the document.
func (c Collection[T]) Delete(id string) error { return c.S.Delete(c.Name, id) }
