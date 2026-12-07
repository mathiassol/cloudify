package logs

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsDayFile(t *testing.T) {
	for name, want := range map[string]bool{
		"2026-12-07.log": true, "2026-12-07.log.gz": true, ".cursor": false,
		"2026-13-07.log": false, "x2026-12-07.log": false, "2026-12-07.log.part": false,
	} {
		if got := isDayFile(name); got != want {
			t.Errorf("isDayFile(%q) = %v", name, got)
		}
	}
}

func TestPrependFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "2026-12-07.log")
	if err := os.WriteFile(p, []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := prependFile(p, strings.NewReader("old\n")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "old\nnew\n" {
		t.Fatalf("got %q", b)
	}
	// gzip members concatenate into one readable file.
	gz := func(s string) []byte {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		w.Write([]byte(s))
		w.Close()
		return b.Bytes()
	}
	g := filepath.Join(dir, "2026-12-06.log.gz")
	os.WriteFile(g, gz("b\n"), 0o600)
	if err := prependFile(g, bytes.NewReader(gz("a\n"))); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(g)
	defer f.Close()
	r, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(r); string(b) != "a\nb\n" {
		t.Fatalf("gz got %q", b)
	}
}
