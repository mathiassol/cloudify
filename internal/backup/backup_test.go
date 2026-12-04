package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mathiassol/cloudify/internal/pods"
	"github.com/mathiassol/cloudify/internal/pods/rt"
)

func TestImageName(t *testing.T) {
	for in, want := range map[string]string{
		"postgres:16":                          "postgres",
		"docker.io/library/postgres:16-alpine": "postgres",
		"ghcr.io/foo/bar:1@sha256:abc":         "foo/bar",
		"itzg/minecraft-server":                "itzg/minecraft-server",
		"localhost:5000/redis":                 "redis",
		"mariadb@sha256:0123":                  "mariadb",
	} {
		if got := imageName(in); got != want {
			t.Errorf("imageName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDetect(t *testing.T) {
	pg := pods.Pod{Image: "postgres:16", Volumes: []rt.Volume{{Name: "data", Path: "/var/lib/postgresql/data"}, {Name: "conf", Path: "/etc/app"}}}
	k := detect(pg)
	if k == nil || k.Name != kindPostgres.Name {
		t.Fatalf("postgres not detected: %+v", k)
	}
	if ex := k.dataVolumes(pg); len(ex) != 1 || ex[0] != "data" {
		t.Fatalf("excluded = %v", ex)
	}
	for img, want := range map[string]string{
		"mysql:8":                           kindMySQL.Name,
		"mariadb:11":                        kindMySQL.Name,
		"mongo:7":                           kindMongo.Name,
		"redis:7-alpine":                    kindRedis.Name,
		"valkey/valkey:8":                   kindRedis.Name,
		"itzg/minecraft-server:java21":      kindMinecraft.Name,
		"timescale/timescaledb:latest-pg16": kindPostgres.Name,
	} {
		if k := detect(pods.Pod{Image: img}); k == nil || k.Name != want {
			t.Errorf("detect(%s) = %+v, want %s", img, k, want)
		}
	}
	for _, img := range []string{"nginx", "bitnami/postgresql:16", "itzg/minecraft-bedrock-server", "ghost:5"} {
		if k := detect(pods.Pod{Image: img}); k != nil {
			t.Errorf("detect(%s) = %s, want nothing", img, k.Name)
		}
	}
}

func TestDue(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	daily := Plan{EveryHours: 24, Hour: 3}
	cases := []struct {
		p         Plan
		last, now string
		want      bool
	}{
		{daily, "", "2026-12-04T12:00:00Z", true}, // first backup right away
		{daily, "2026-12-04T03:00:10Z", "2026-12-04T12:00:00Z", false},
		{daily, "2026-12-03T03:00:10Z", "2026-12-04T02:59:00Z", false},
		{daily, "2026-12-03T03:00:10Z", "2026-12-04T03:00:00Z", true},
		{daily, "2026-12-03T12:00:00Z", "2026-12-04T03:01:00Z", true}, // first one was off-slot
		{Plan{EveryHours: 6}, "2026-12-04T06:00:00Z", "2026-12-04T11:00:00Z", false},
		{Plan{EveryHours: 6}, "2026-12-04T06:00:00Z", "2026-12-04T11:59:00Z", true},
		{Plan{EveryHours: 168, Hour: 3}, "2026-12-01T03:00:00Z", "2026-12-04T03:00:00Z", false},
		{Plan{EveryHours: 168, Hour: 3}, "2026-12-01T03:00:00Z", "2026-12-07T03:00:00Z", false},
		{Plan{EveryHours: 168, Hour: 3}, "2026-12-01T03:00:00Z", "2026-12-08T03:00:00Z", true},
	}
	for i, c := range cases {
		var last time.Time
		if c.last != "" {
			last = at(c.last)
		}
		if got := due(c.p, last, at(c.now)); got != c.want {
			t.Errorf("case %d: due = %v, want %v", i, got, c.want)
		}
	}
	// nextRun finds the slot.
	n := nextRun(daily, at("2026-12-04T03:00:10Z"), at("2026-12-04T12:00:00Z"))
	if n != at("2026-12-05T03:00:00Z") {
		t.Errorf("nextRun = %s", n)
	}
}

func TestLocation(t *testing.T) {
	for _, c := range []struct {
		d    Destination
		want string
	}{
		{Destination{Type: TypeS3, Endpoint: "https://s3.eu-central-003.backblazeb2.com/", Bucket: "b", Path: "/cluster/"}, "s3:https://s3.eu-central-003.backblazeb2.com/b/cluster"},
		{Destination{Type: TypeS3, Endpoint: "minio.internal:9000", Bucket: "b"}, "s3:https://minio.internal:9000/b"},
		{Destination{Type: TypeS3, Endpoint: "http://10.0.0.5:9000", Bucket: "b"}, "s3:http://10.0.0.5:9000/b"},
		{Destination{Type: TypeSFTP, User: "u123", Host: "u123.your-storagebox.de", Path: "cloudify"}, "sftp:u123@u123.your-storagebox.de:cloudify"},
		{Destination{Type: TypeLocal, Path: "/mnt/backup"}, "/mnt/backup"},
	} {
		if got := location(c.d); got != c.want {
			t.Errorf("location = %q, want %q", got, c.want)
		}
	}
}

func TestNormalizePlan(t *testing.T) {
	p := Plan{}
	if err := normalizePlan(&p); err != nil {
		t.Fatal(err)
	}
	if p.EveryHours != 24 || p.Mode != "live" || p.Dumps != "auto" || p.Retention.Daily != 7 {
		t.Fatalf("defaults: %+v", p)
	}
	for _, bad := range []Plan{{EveryHours: 25}, {EveryHours: 48}, {Hour: 24}, {Mode: "x"}, {Dumps: "x"}, {Retention: Retention{Last: -1}}} {
		if normalizePlan(&bad) == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestDestinationInput(t *testing.T) {
	ok := []DestinationInput{
		{Name: "b2", Type: TypeS3, Bucket: "x", AccessKey: "a", SecretKey: "s", Endpoint: "https://s3.example.com"},
		{Name: "box", Type: TypeSFTP, Host: "u1.your-storagebox.de", User: "u1", Port: 23},
		{Name: "disk", Type: TypeLocal, Path: "/mnt/b"},
	}
	for _, in := range ok {
		if err := in.validate(); err != nil {
			t.Errorf("%s: %v", in.Name, err)
		}
	}
	bad := []DestinationInput{
		{Name: "", Type: TypeLocal, Path: "/mnt"},
		{Name: "x", Type: TypeLocal, Path: "relative"},
		{Name: "x", Type: TypeLocal, Path: "/"},
		{Name: "x", Type: TypeS3, Bucket: "x"},
		{Name: "x", Type: TypeS3, Bucket: "a/b", AccessKey: "a", SecretKey: "s"},
		{Name: "x", Type: TypeS3, Bucket: "a", AccessKey: "a", SecretKey: "s", Endpoint: "ftp://x"},
		{Name: "x", Type: TypeSFTP, Host: "h -oProxyCommand=x", User: "u"},
		{Name: "x", Type: TypeSFTP, Host: "h", User: "u;rm"},
		{Name: "x", Type: "gdrive"},
	}
	for _, in := range bad {
		if in.validate() == nil {
			t.Errorf("accepted %+v", in)
		}
	}
}

func TestResticError(t *testing.T) {
	if !errors.Is(resticError(errors.New("exit 12"), "Fatal: wrong password or no key found\n"), ErrWrongPassword) {
		t.Error("wrong password not recognised")
	}
	if !errors.Is(resticError(errors.New("exit 10"), "Fatal: repository does not exist: unable to open config file\n"), ErrNoRepo) {
		t.Error("missing repo not recognised")
	}
	if e := resticError(errors.New("exit 1"), "some noise\nFatal: unable to save snapshot: disk full\n"); e.Error() != "restic: unable to save snapshot: disk full" {
		t.Errorf("got %v", e)
	}
}

// TestResticRoundTrip runs the real restic binary against a local repository.
// Opt in with CLOUDIFY_TEST_RESTIC=1 (downloads the pinned restic) or point
// RESTIC_BINARY at an installed one.
func TestResticRoundTrip(t *testing.T) {
	if os.Getenv("CLOUDIFY_TEST_RESTIC") == "" && os.Getenv("RESTIC_BINARY") == "" {
		t.Skip("set CLOUDIFY_TEST_RESTIC=1 to run")
	}
	ctx := context.Background()
	dir := t.TempDir()
	bin, err := resticPath(ctx, filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	r := &repo{bin: bin, location: filepath.Join(dir, "repo"), cacheDir: filepath.Join(dir, "cache"), env: []string{"RESTIC_PASSWORD=pw1"}}
	if _, err := r.open(ctx, false); !errors.Is(err, ErrNoRepo) {
		t.Fatalf("open empty: %v", err)
	}
	if created, err := r.open(ctx, true); err != nil || !created {
		t.Fatalf("init: %v %v", created, err)
	}
	src := filepath.Join(dir, "src")
	_ = os.MkdirAll(filepath.Join(src, "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "sub", "b.bin"), make([]byte, 1<<20), 0o600)
	s1, err := r.backup(ctx, host, []string{"cloudify", podTag("web")}, []string{src})
	if err != nil {
		t.Fatal(err)
	}
	if s1.TotalFilesProcessed != 2 {
		t.Fatalf("files = %d", s1.TotalFilesProcessed)
	}
	_ = os.WriteFile(filepath.Join(src, "a.txt"), []byte("changed"), 0o644)
	if _, err := r.backup(ctx, host, []string{"cloudify", podTag("web")}, []string{src}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.backup(ctx, host, []string{"cloudify", podTag("db")}, []string{src}); err != nil {
		t.Fatal(err)
	}
	snaps, err := r.snapshots(ctx, host, []string{podTag("web")})
	if err != nil || len(snaps) != 2 {
		t.Fatalf("snapshots: %d %v", len(snaps), err)
	}
	if snaps[0].Files != 2 || snaps[0].Size == 0 {
		t.Fatalf("summary missing: %+v", snaps[0])
	}
	if err := r.forget(ctx, host, []string{podTag("web")}, Retention{Last: 1}, false); err != nil {
		t.Fatal(err)
	}
	if snaps, _ = r.snapshots(ctx, host, nil); len(snaps) != 2 {
		t.Fatalf("after forget: %d snapshots, want 2 (1 web + 1 db)", len(snaps))
	}
	out := filepath.Join(dir, "out")
	var web Snapshot
	for _, s := range snaps {
		if s.Tags[1] == podTag("web") {
			web = s
		}
	}
	if err := r.restore(ctx, web.ID, out, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(out, src, "a.txt")); string(b) != "changed" {
		t.Fatalf("restored a.txt = %q", b)
	}
	if err := r.check(ctx, "100%"); err != nil {
		t.Fatal(err)
	}
	if size, err := r.stats(ctx); err != nil || size == 0 {
		t.Fatalf("stats %d %v", size, err)
	}
	bad := *r
	bad.env = []string{"RESTIC_PASSWORD=nope"}
	if _, err := bad.open(ctx, true); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("wrong password: %v", err)
	}
}

func TestPermanentErrors(t *testing.T) {
	if !errors.Is(permanent("Stat(<config/>) returned error, retrying after 1.184312584s: Stat: The specified bucket does not exist."), ErrNoRepo) {
		t.Error("missing bucket not recognised")
	}
	if e := permanent("Save(<data/ab>) returned error, retrying after 2s: InvalidAccessKeyId: The key does not exist"); e == nil || e.Error() != "restic: access denied: InvalidAccessKeyId: The key does not exist" {
		t.Errorf("got %v", e)
	}
	if permanent("Save(<data/ab>) returned error, retrying after 2s: connection reset by peer") != nil {
		t.Error("transient error treated as permanent")
	}
	if permanent("Fatal: something") != nil {
		t.Error("non-retry line")
	}
}
