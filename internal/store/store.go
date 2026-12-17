// Package store implements Cloudify's replicated state store: SQLite-backed
// documents whose top-level fields are last-writer-wins registers ordered by
// hybrid logical clocks. Any node accepts writes; nodes converge by exchanging
// per-origin deltas guided by version vectors.
package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	_ "modernc.org/sqlite"
)

// LocalPrefix marks collections that never replicate to peers.
const LocalPrefix = "local."

// DeletedField is the tombstone field name.
const DeletedField = "_deleted"

// Change is one field write, the unit of replication.
type Change struct {
	Col    string          `json:"c"`
	ID     string          `json:"i"`
	Field  string          `json:"f"`
	Value  json.RawMessage `json:"v"`
	HLC    HLC             `json:"h"`
	Origin string          `json:"o"`
}

// Doc is a materialised document.
type Doc struct {
	ID   string
	JSON json.RawMessage
}

// ErrNotFound is returned when a document does not exist.
var ErrNotFound = errors.New("not found")

// Store is the replicated document store.
type Store struct {
	db     *sql.DB
	nodeID string
	clock  *Clock

	mu   sync.Mutex // serialises writers so commit order == HLC order
	subs struct {
		sync.Mutex
		next int
		m    map[int]chan Change
	}
}

const schema = `
PRAGMA journal_mode=WAL;
PRAGMA synchronous=NORMAL;
PRAGMA busy_timeout=5000;
CREATE TABLE IF NOT EXISTS fields(
  col TEXT NOT NULL, id TEXT NOT NULL, field TEXT NOT NULL,
  value BLOB NOT NULL, hlc INTEGER NOT NULL, origin TEXT NOT NULL,
  PRIMARY KEY(col,id,field));
CREATE INDEX IF NOT EXISTS fields_origin_hlc ON fields(origin,hlc);
CREATE TABLE IF NOT EXISTS docs(
  col TEXT NOT NULL, id TEXT NOT NULL, json BLOB NOT NULL, deleted INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(col,id));
CREATE TABLE IF NOT EXISTS vv(origin TEXT PRIMARY KEY, hlc INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS meta(k TEXT PRIMARY KEY, v BLOB NOT NULL);
`

// Open opens (creating if needed) the store at path. Use ":memory:" only in
// tests via OpenMemory, since database/sql pools would see separate DBs.
func Open(path, nodeID string) (*Store, error) {
	if nodeID == "" {
		return nil, errors.New("store: empty node id")
	}
	dsn := path
	if !strings.HasPrefix(dsn, "file:") {
		dsn = "file:" + path
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // single connection: simple, avoids SQLITE_BUSY across writers
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: schema: %w", err)
	}
	s := &Store{db: db, nodeID: nodeID, clock: NewClock()}
	s.subs.m = map[int]chan Change{}
	// Never issue timestamps below anything already persisted.
	var max sql.NullInt64
	if err := db.QueryRow(`SELECT MAX(hlc) FROM vv`).Scan(&max); err == nil && max.Valid {
		s.clock.Observe(HLC(max.Int64))
	}
	return s, nil
}

// OpenMemory opens a private in-memory store (tests).
func OpenMemory(nodeID string) (*Store, error) {
	return Open(fmt.Sprintf("file:mem_%s_%p?mode=memory&cache=shared", nodeID, &nodeID), nodeID)
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// NodeID returns the local origin id.
func (s *Store) NodeID() string { return s.nodeID }

// Clock exposes the store clock.
func (s *Store) Clock() *Clock { return s.clock }

// DB exposes the raw database for read-only queries by modules.
func (s *Store) DB() *sql.DB { return s.db }

// Put merges the given top-level fields into document (col,id).
func (s *Store) Put(col, id string, fields map[string]any) error {
	if col == "" || id == "" {
		return errors.New("store: empty col or id")
	}
	raw := make(map[string]json.RawMessage, len(fields))
	for k, v := range fields {
		b, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("store: marshal %s: %w", k, err)
		}
		raw[k] = b
	}
	return s.putRaw(col, id, raw)
}

func (s *Store) putRaw(col, id string, fields map[string]json.RawMessage) error {
	if len(fields) == 0 {
		return nil
	}
	s.undeleteIfNeeded(col, id, fields)
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	changes := make([]Change, 0, len(keys))
	for _, k := range keys {
		changes = append(changes, Change{Col: col, ID: id, Field: k, Value: fields[k], HLC: s.clock.Now(), Origin: s.nodeID})
	}
	applied, err := s.applyLocked(changes)
	if err != nil {
		return err
	}
	s.publish(applied)
	return nil
}

// PatchLive merges fields into a document that exists and is not deleted, and
// reports whether it did. Unlike Put it never revives a tombstoned document:
// background writers (status updates) must not bring back something a user
// just deleted.
func (s *Store) PatchLive(col, id string, fields map[string]any) (bool, error) {
	if len(fields) == 0 {
		return false, nil
	}
	raw := make(map[string]json.RawMessage, len(fields))
	for k, v := range fields {
		if k == DeletedField {
			return false, errors.New("store: PatchLive cannot change the tombstone")
		}
		b, err := json.Marshal(v)
		if err != nil {
			return false, fmt.Errorf("store: marshal %s: %w", k, err)
		}
		raw[k] = b
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var deleted int
	if err := s.db.QueryRow(`SELECT deleted FROM docs WHERE col=? AND id=?`, col, id).Scan(&deleted); err != nil || deleted == 1 {
		return false, nil
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	changes := make([]Change, 0, len(keys))
	for _, k := range keys {
		changes = append(changes, Change{Col: col, ID: id, Field: k, Value: raw[k], HLC: s.clock.Now(), Origin: s.nodeID})
	}
	applied, err := s.applyLocked(changes)
	if err != nil {
		return false, err
	}
	s.publish(applied)
	return true, nil
}

// Swap replaces one field of a live document while it still holds Old (the
// exact stored JSON).
type Swap struct {
	Col, ID, Field string
	Old            json.RawMessage
	New            any
}

// SwapFields applies background rewrites that must never win over a real
// edit (re-sealing values after a key rotation). Each swap happens only while
// the field still holds Old on this server, and its write is timestamped just
// after the value it replaces (old timestamp + 1), so any genuine edit made
// anywhere after that value, even concurrently on another server, wins under
// last-writer-wins. Those timestamps are below this server's clock, so they
// are written under a fresh origin id, all in one transaction: replication
// sends every change of an origin above the peer's version vector, and a new
// origin starts at zero everywhere. It returns how many swaps were applied.
func (s *Store) SwapFields(swaps []Swap) (int, error) {
	if len(swaps) == 0 {
		return 0, nil
	}
	var rnd [6]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return 0, err
	}
	// "!" sorts below every node id, so on an equal timestamp the real edit
	// wins the tie too (After compares origins last).
	origin := "!rewrite-" + s.nodeID + "-" + hex.EncodeToString(rnd[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	var changes []Change
	for _, sw := range swaps {
		if sw.Field == DeletedField {
			return 0, errors.New("store: SwapFields cannot change the tombstone")
		}
		nv, err := json.Marshal(sw.New)
		if err != nil {
			return 0, err
		}
		var deleted int
		if err := s.db.QueryRow(`SELECT deleted FROM docs WHERE col=? AND id=?`, sw.Col, sw.ID).Scan(&deleted); err != nil || deleted == 1 {
			continue
		}
		var cur []byte
		var h int64
		if err := s.db.QueryRow(`SELECT value, hlc FROM fields WHERE col=? AND id=? AND field=?`, sw.Col, sw.ID, sw.Field).Scan(&cur, &h); err != nil {
			continue
		}
		if !bytes.Equal(cur, sw.Old) {
			continue
		}
		changes = append(changes, Change{Col: sw.Col, ID: sw.ID, Field: sw.Field, Value: nv, HLC: HLC(h) + 1, Origin: origin})
	}
	if len(changes) == 0 {
		return 0, nil
	}
	// Per origin, replication needs changes in timestamp order.
	sort.SliceStable(changes, func(i, j int) bool { return changes[i].HLC < changes[j].HLC })
	applied, err := s.applyLocked(changes)
	if err != nil {
		return 0, err
	}
	s.publish(applied)
	return len(applied), nil
}

// Doc with its collection, for export.
type ExportedDoc struct {
	Col  string          `json:"col"`
	ID   string          `json:"id"`
	JSON json.RawMessage `json:"json"`
}

// ExportDocs returns every live document whose collection passes keep.
func (s *Store) ExportDocs(keep func(col string) bool) ([]ExportedDoc, error) {
	rows, err := s.db.Query(`SELECT col, id, json FROM docs WHERE deleted=0 ORDER BY col, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ExportedDoc
	for rows.Next() {
		var d ExportedDoc
		var b []byte
		if err := rows.Scan(&d.Col, &d.ID, &b); err != nil {
			return nil, err
		}
		if keep != nil && !keep(d.Col) {
			continue
		}
		d.JSON = append(json.RawMessage(nil), b...)
		out = append(out, d)
	}
	return out, rows.Err()
}

// ImportDoc writes a whole exported document (its top-level fields) as
// new local changes, keeping numbers exactly as they were.
func (s *Store) ImportDoc(col, id string, doc json.RawMessage) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(doc, &fields); err != nil {
		return fmt.Errorf("store: import %s/%s: %w", col, id, err)
	}
	delete(fields, DeletedField)
	return s.putRaw(col, id, fields)
}

// Delete tombstones a document.
func (s *Store) Delete(col, id string) error {
	return s.putRaw(col, id, map[string]json.RawMessage{DeletedField: json.RawMessage("true")})
}

// Undelete clears a tombstone (used when re-creating a doc with the same id).
func (s *Store) undeleteIfNeeded(col, id string, fields map[string]json.RawMessage) {
	if _, ok := fields[DeletedField]; ok {
		return
	}
	var deleted int
	if err := s.db.QueryRow(`SELECT deleted FROM docs WHERE col=? AND id=?`, col, id).Scan(&deleted); err == nil && deleted == 1 {
		fields[DeletedField] = json.RawMessage("false")
	}
}

// getAnyRaw returns a document's JSON including tombstoned ones.
func (s *Store) getAnyRaw(col, id string) (json.RawMessage, bool) {
	var b []byte
	if err := s.db.QueryRow(`SELECT json FROM docs WHERE col=? AND id=?`, col, id).Scan(&b); err != nil {
		return nil, false
	}
	return b, true
}

// GetRaw returns a live document's JSON.
func (s *Store) GetRaw(col, id string) (json.RawMessage, bool, error) {
	var b []byte
	err := s.db.QueryRow(`SELECT json FROM docs WHERE col=? AND id=? AND deleted=0`, col, id).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return b, true, nil
}

// ListRaw returns all live documents in a collection ordered by id.
func (s *Store) ListRaw(col string) ([]Doc, error) {
	return s.query(`SELECT id, json FROM docs WHERE col=? AND deleted=0 ORDER BY id`, col)
}

// FindBy returns live docs whose top-level field equals value.
func (s *Store) FindBy(col, field string, value any) ([]Doc, error) {
	if strings.ContainsAny(field, `'"$.[]`) {
		return nil, errors.New("store: invalid field name")
	}
	return s.query(`SELECT id, json FROM docs WHERE col=? AND deleted=0 AND json_extract(json, '$.`+field+`')=? ORDER BY id`, col, value)
}

func (s *Store) query(q string, args ...any) ([]Doc, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Doc
	for rows.Next() {
		var d Doc
		var b []byte
		if err := rows.Scan(&d.ID, &b); err != nil {
			return nil, err
		}
		d.JSON = b
		out = append(out, d)
	}
	return out, rows.Err()
}

// FieldHLC returns the timestamp and origin of one field (for conflict resolution).
func (s *Store) FieldHLC(col, id, field string) (HLC, string, bool) {
	var h int64
	var o string
	err := s.db.QueryRow(`SELECT hlc, origin FROM fields WHERE col=? AND id=? AND field=?`, col, id, field).Scan(&h, &o)
	if err != nil {
		return 0, "", false
	}
	return HLC(h), o, true
}

// VersionVector returns the highest HLC seen per origin.
func (s *Store) VersionVector() (map[string]HLC, error) {
	rows, err := s.db.Query(`SELECT origin, hlc FROM vv`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	vv := map[string]HLC{}
	for rows.Next() {
		var o string
		var h int64
		if err := rows.Scan(&o, &h); err != nil {
			return nil, err
		}
		vv[o] = HLC(h)
	}
	return vv, rows.Err()
}

// ChangesSince returns replicated field rows the holder of vv has not seen,
// sorted per origin by HLC so any prefix is a valid delta. limit<=0 = no limit.
func (s *Store) ChangesSince(vv map[string]HLC, limit int) ([]Change, error) {
	origins, err := s.origins()
	if err != nil {
		return nil, err
	}
	var out []Change
	for _, o := range origins {
		q := `SELECT col,id,field,value,hlc,origin FROM fields WHERE origin=? AND hlc>? AND col NOT LIKE 'local.%' ORDER BY hlc`
		args := []any{o, int64(vv[o])}
		if limit > 0 {
			q += ` LIMIT ?`
			args = append(args, limit-len(out))
		}
		rows, err := s.db.Query(q, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var c Change
			var h int64
			var v []byte
			if err := rows.Scan(&c.Col, &c.ID, &c.Field, &v, &h, &c.Origin); err != nil {
				rows.Close()
				return nil, err
			}
			c.Value, c.HLC = v, HLC(h)
			out = append(out, c)
		}
		rows.Close()
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (s *Store) origins() ([]string, error) {
	rows, err := s.db.Query(`SELECT origin FROM vv ORDER BY origin`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var o string
		if err := rows.Scan(&o); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

// Apply merges remote changes. Changes must arrive per-origin in HLC order
// (as produced by ChangesSince). Returns how many rows won.
func (s *Store) Apply(changes []Change) (int, error) {
	if len(changes) == 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range changes {
		if strings.HasPrefix(c.Col, LocalPrefix) {
			return 0, fmt.Errorf("store: refusing remote write to local collection %q", c.Col)
		}
		s.clock.Observe(c.HLC)
	}
	applied, err := s.applyLocked(changes)
	if err != nil {
		return 0, err
	}
	s.publish(applied)
	return len(applied), nil
}

type docKey struct{ col, id string }

func (s *Store) applyLocked(changes []Change) ([]Change, error) {
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var applied []Change
	touched := map[docKey]bool{}
	maxSeen := map[string]HLC{}
	for _, c := range changes {
		if c.HLC > maxSeen[c.Origin] {
			maxSeen[c.Origin] = c.HLC
		}
		var h int64
		var o string
		err := tx.QueryRow(`SELECT hlc, origin FROM fields WHERE col=? AND id=? AND field=?`, c.Col, c.ID, c.Field).Scan(&h, &o)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return nil, err
		default:
			if !After(c.HLC, c.Origin, HLC(h), o) {
				continue
			}
		}
		if _, err := tx.Exec(`INSERT INTO fields(col,id,field,value,hlc,origin) VALUES(?,?,?,?,?,?)
			ON CONFLICT(col,id,field) DO UPDATE SET value=excluded.value, hlc=excluded.hlc, origin=excluded.origin`,
			c.Col, c.ID, c.Field, []byte(c.Value), int64(c.HLC), c.Origin); err != nil {
			return nil, err
		}
		applied = append(applied, c)
		touched[docKey{c.Col, c.ID}] = true
	}
	for o, h := range maxSeen {
		if _, err := tx.Exec(`INSERT INTO vv(origin,hlc) VALUES(?,?) ON CONFLICT(origin) DO UPDATE SET hlc=MAX(hlc, excluded.hlc)`, o, int64(h)); err != nil {
			return nil, err
		}
	}
	for k := range touched {
		if err := materialise(tx, k.col, k.id); err != nil {
			return nil, err
		}
	}
	return applied, tx.Commit()
}

func materialise(tx *sql.Tx, col, id string) error {
	rows, err := tx.Query(`SELECT field, value FROM fields WHERE col=? AND id=? ORDER BY field`, col, id)
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.WriteByte('{')
	deleted := false
	n := 0
	for rows.Next() {
		var f string
		var v []byte
		if err := rows.Scan(&f, &v); err != nil {
			rows.Close()
			return err
		}
		if f == DeletedField {
			deleted = string(v) == "true"
			continue
		}
		if string(v) == "null" {
			continue
		}
		if n > 0 {
			buf.WriteByte(',')
		}
		kb, _ := json.Marshal(f)
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(v)
		n++
	}
	rows.Close()
	buf.WriteByte('}')
	del := 0
	if deleted {
		del = 1
	}
	_, err = tx.Exec(`INSERT INTO docs(col,id,json,deleted) VALUES(?,?,?,?)
		ON CONFLICT(col,id) DO UPDATE SET json=excluded.json, deleted=excluded.deleted`, col, id, buf.Bytes(), del)
	return err
}

// Subscribe returns a channel receiving every applied change (local and
// remote). Delivery is best-effort: slow subscribers drop changes, so treat
// them as invalidation hints and re-read state.
func (s *Store) Subscribe() (<-chan Change, func()) {
	ch := make(chan Change, 1024)
	s.subs.Lock()
	id := s.subs.next
	s.subs.next++
	s.subs.m[id] = ch
	s.subs.Unlock()
	return ch, func() {
		s.subs.Lock()
		if c, ok := s.subs.m[id]; ok {
			delete(s.subs.m, id)
			close(c)
		}
		s.subs.Unlock()
	}
}

func (s *Store) publish(changes []Change) {
	s.subs.Lock()
	defer s.subs.Unlock()
	for _, c := range changes {
		for _, ch := range s.subs.m {
			select {
			case ch <- c:
			default:
			}
		}
	}
}

// GetMeta / SetMeta store node-local key/values outside the CRDT.
func (s *Store) GetMeta(k string) ([]byte, bool) {
	var v []byte
	if err := s.db.QueryRow(`SELECT v FROM meta WHERE k=?`, k).Scan(&v); err != nil {
		return nil, false
	}
	return v, true
}

func (s *Store) SetMeta(k string, v []byte) error {
	_, err := s.db.Exec(`INSERT INTO meta(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, k, v)
	return err
}
