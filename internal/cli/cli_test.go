package cli

import (
	"reflect"
	"testing"
)

func TestParseHealth(t *testing.T) {
	for in, want := range map[string]map[string]any{
		"http:8080/healthz":          {"type": "http", "port": 8080, "path": "/healthz"},
		"http:80":                    {"type": "http", "port": 80, "path": "/"},
		"tcp:25565":                  {"type": "tcp", "port": 25565},
		"cmd:pg_isready -U postgres": {"type": "command", "command": "pg_isready -U postgres"},
		"off":                        {"type": ""},
	} {
		got, err := parseHealth(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("parseHealth(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, bad := range []string{"http", "http:abc/x", "tcp:", "grpc:1"} {
		if _, err := parseHealth(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestSpecKeysCoverHealthAndSnapshots(t *testing.T) {
	have := map[string]bool{}
	for _, k := range specKeys {
		have[k] = true
	}
	for _, k := range []string{"healthCheck", "snapshots", "ports", "volumes", "secrets"} {
		if !have[k] {
			t.Errorf("specKeys misses %s: editing a pod would drop it", k)
		}
	}
}
