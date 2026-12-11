package compose

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostFilesStayUnread(t *testing.T) {
	// A file on the server outside the scratch folder; its first line is
	// not KEY=value, so a dotenv parse error would quote it.
	secret := filepath.Join(t.TempDir(), "shadow")
	if err := os.WriteFile(secret, []byte("root:$6$topsecret:19000:0:99999:7:::\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	slash := filepath.ToSlash(secret)
	svc := func(extra string) string {
		return "services:\n  app:\n    image: nginx\n" + extra
	}
	bad := map[string]Source{
		"env_file absolute":   {Compose: svc("    env_file: " + slash + "\n")},
		"env_file dotdot":     {Compose: svc("    env_file: ../../../../../../../../" + strings.TrimPrefix(slash, "/") + "\n")},
		"env_file variable":   {Compose: svc("    env_file: ${F}\n"), Variables: map[string]string{"F": slash}},
		"env_file list":       {Compose: svc("    env_file:\n      - path: " + slash + "\n        required: false\n")},
		"label_file absolute": {Compose: svc("    label_file: " + slash + "\n")},
		"include absolute":    {Compose: "include:\n  - " + slash + "\n" + svc("")},
		"include variable":    {Compose: "include:\n  - ${F}\n" + svc(""), Variables: map[string]string{"F": slash}},
		"include env_file":    {Compose: "include:\n  - path: other.yaml\n    env_file: " + slash + "\n" + svc(""), Files: map[string]string{"other.yaml": "services: {}\n"}},
		"include project dir": {Compose: "include:\n  - path: other.yaml\n    project_directory: /\n" + svc(""), Files: map[string]string{"other.yaml": "services: {}\n"}},
		"extends file":        {Compose: "services:\n  app:\n    extends:\n      file: " + slash + "\n      service: x\n"},
		"nested include":      {Compose: "include:\n  - other.yaml\n" + svc(""), Files: map[string]string{"other.yaml": "include:\n  - ../x.yaml\n"}},
		"second document":     {Compose: svc("") + "---\ninclude:\n  - " + slash + "\n"},
	}
	for name, src := range bad {
		_, _, cleanup, err := Load(context.Background(), "p", src)
		cleanup()
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), "topsecret") {
			t.Errorf("%s: error quotes the file: %v", name, err)
		}
	}

	// Files that came with the compose file still work.
	p := plan(t, "p", Source{Compose: svc("    env_file: ./app.env\n    label_file: labels\n"),
		Files: map[string]string{"app.env": "GREETING=hi\n", "labels": "team=web\n"}})
	if env := p.Pods[0].Spec.Env; env["GREETING"] != "hi" {
		t.Fatalf("env_file not applied: %v", env)
	}
	// An uploaded env_file in a bad format fails without quoting it.
	_, _, cleanup, err := Load(context.Background(), "p", Source{Compose: svc("    env_file: app.env\n"), Files: map[string]string{"app.env": "'topsecret\n"}})
	cleanup()
	if err == nil || strings.Contains(err.Error(), "topsecret") {
		t.Fatalf("bad env_file: %v", err)
	}
}
