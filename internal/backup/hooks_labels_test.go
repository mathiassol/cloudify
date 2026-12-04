package backup

import (
	"testing"

	"github.com/mathiassol/cloudify/internal/pods"
)

func TestBackupLabels(t *testing.T) {
	// An unknown image declared as PostgreSQL gets a dump.
	p := pods.Pod{Image: "ghcr.io/immich-app/postgres:14-vectorchord", Labels: map[string]string{LabelKind: "postgres"}}
	if k := detect(p); k == nil || k.Dump == "" {
		t.Fatal("label kind postgres not honoured")
	}
	// A real database image can opt out of dumps.
	p = pods.Pod{Image: "postgres:16", Labels: map[string]string{LabelKind: "files"}}
	if detect(p) != nil {
		t.Fatal("kind files did not turn off the dump")
	}
	// Flush commands for any app.
	p = pods.Pod{Image: "example/app", Labels: map[string]string{LabelPre: "app flush", LabelPost: "app resume"}}
	if k := detect(p); k == nil || k.Pre != "app flush" || k.Post != "app resume" || k.Dump != "" {
		t.Fatalf("pre/post labels: %+v", k)
	}
	p = pods.Pod{Labels: map[string]string{LabelSkip: "cache, thumbs ,"}}
	if s := skipped(p); len(s) != 2 || s[0] != "cache" || s[1] != "thumbs" {
		t.Fatalf("skip: %v", s)
	}
	if detect(pods.Pod{Image: "nginx"}) != nil {
		t.Fatal("plain image got a kind")
	}
}
