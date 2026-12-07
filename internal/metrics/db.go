// Package metrics keeps CPU, memory, disk and network history for each
// server and its pods: 1-minute points for a day, 5-minute points for a
// week and hourly points for a month, in a small local database on the
// server that measured them.
package metrics

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Resolutions in seconds and how long each is kept.
const (
	ResMinute = 60
	ResFive   = 300
	ResHour   = 3600
)

var keep = map[int]time.Duration{
	ResMinute: 26 * time.Hour,
	ResFive:   8 * 24 * time.Hour,
	ResHour:   31 * 24 * time.Hour,
}

// DB is the local time-series store.
type DB struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS points(
  series TEXT NOT NULL, res INTEGER NOT NULL, ts INTEGER NOT NULL, v REAL NOT NULL,
  PRIMARY KEY(series, res, ts)) WITHOUT ROWID;
`

// OpenDB opens (creating) the database at path; ":memory:" for tests.
func OpenDB(path string) (*DB, error) {
	dsn := "file:" + path
	if path == ":memory:" {
		dsn = "file::memory:"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("metrics: schema: %w", err)
	}
	return &DB{db: db}, nil
}

func (d *DB) Close() error { return d.db.Close() }

// Point is one value at a time (unix seconds).
type Point struct {
	T int64   `json:"t"`
	V float64 `json:"v"`
}

// Write stores 1-minute points for the minute that starts at ts.
func (d *DB) Write(ts int64, values map[string]float64) error {
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	st, err := tx.Prepare(`INSERT OR REPLACE INTO points(series,res,ts,v) VALUES(?,?,?,?)`)
	if err != nil {
		return err
	}
	defer st.Close()
	for s, v := range values {
		if _, err := st.Exec(s, ResMinute, ts, v); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Rollup averages the finer points of the bucket ending at end into res
// points (5-minute from 1-minute, hourly from 5-minute).
func (d *DB) Rollup(res int, end int64) error {
	from := map[int]int{ResFive: ResMinute, ResHour: ResFive}[res]
	if from == 0 {
		return fmt.Errorf("metrics: no rollup for %d", res)
	}
	start := end - int64(res)
	_, err := d.db.Exec(`INSERT OR REPLACE INTO points(series,res,ts,v)
		SELECT series, ?, ?, AVG(v) FROM points WHERE res=? AND ts>=? AND ts<? GROUP BY series`,
		res, start, from, start, end)
	return err
}

// Prune drops points older than their resolution keeps.
func (d *DB) Prune(now time.Time) error {
	for res, age := range keep {
		if _, err := d.db.Exec(`DELETE FROM points WHERE res=? AND ts<?`, res, now.Add(-age).Unix()); err != nil {
			return err
		}
	}
	return nil
}

// Forget removes every series with the given prefix (a deleted pod).
func (d *DB) Forget(prefix string) error {
	_, err := d.db.Exec(`DELETE FROM points WHERE series>=? AND series<?`, prefix, prefix+"\xff")
	return err
}

// Range picks the resolution for a time range.
func Range(name string) (time.Duration, int, error) {
	switch name {
	case "", "1h":
		return time.Hour, ResMinute, nil
	case "6h":
		return 6 * time.Hour, ResMinute, nil
	case "24h", "1d":
		return 24 * time.Hour, ResMinute, nil
	case "7d":
		return 7 * 24 * time.Hour, ResFive, nil
	case "30d":
		return 30 * 24 * time.Hour, ResHour, nil
	}
	return 0, 0, fmt.Errorf("range must be 1h, 6h, 24h, 7d or 30d")
}

// Query returns the series with the given prefix ("node:" or "pod:web:")
// keyed by the rest of the name ("cpu", "mem", ...).
func (d *DB) Query(prefix string, res int, since time.Time) (map[string][]Point, error) {
	rows, err := d.db.Query(`SELECT series, ts, v FROM points WHERE series>=? AND series<? AND res=? AND ts>=? ORDER BY series, ts`,
		prefix, prefix+"\xff", res, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]Point{}
	for rows.Next() {
		var s string
		var p Point
		if err := rows.Scan(&s, &p.T, &p.V); err != nil {
			return nil, err
		}
		name := strings.TrimPrefix(s, prefix)
		if strings.Contains(name, ":") {
			continue // a deeper series (pod:web vs pod:webapp)
		}
		out[name] = append(out[name], p)
	}
	return out, rows.Err()
}

// Row is one stored point with its series and resolution (moving history).
type Row struct {
	S   string  `json:"s"`
	Res int     `json:"r"`
	T   int64   `json:"t"`
	V   float64 `json:"v"`
}

// Export returns every point of the series with the given prefix.
func (d *DB) Export(prefix string) ([]Row, error) {
	rows, err := d.db.Query(`SELECT series, res, ts, v FROM points WHERE series>=? AND series<?`, prefix, prefix+"\xff")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Row
	for rows.Next() {
		var r Row
		if err := rows.Scan(&r.S, &r.Res, &r.T, &r.V); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Import stores points, keeping any already present for the same time.
func (d *DB) Import(rows []Row) error {
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	st, err := tx.Prepare(`INSERT OR IGNORE INTO points(series,res,ts,v) VALUES(?,?,?,?)`)
	if err != nil {
		return err
	}
	defer st.Close()
	for _, r := range rows {
		if _, err := st.Exec(r.S, r.Res, r.T, r.V); err != nil {
			return err
		}
	}
	return tx.Commit()
}
