package backup

import (
	"strings"

	"github.com/mathiassol/cloudify/internal/pods"
)

// appKind describes how to back up a well-known application consistently.
//
// Databases get a logical dump (taken while they run, so no downtime) and
// their data folder is left out of the file backup: copying a running
// database's files does not give a usable copy. On restore the pod starts
// with an empty data folder, the image initialises a fresh database from its
// environment (user, password), and the dump is imported into it.
//
// Other apps get "flush to disk" commands before the file backup (Redis SAVE,
// Minecraft save-all), which make the files on disk consistent.
type appKind struct {
	Name      string   // shown in runs: "PostgreSQL dump"
	DataPaths []string // mount paths of the data folder (excluded when dumped)
	Dump      string   // writes the dump to stdout
	DumpFile  string   // file name inside the backup
	Import    string   // reads the dump from stdin
	Ready     string   // succeeds once the database accepts connections over TCP
	Pre, Post string   // flush commands (best effort)
}

// Shell snippets. They run inside the pod with /bin/sh, using the same
// environment variables the official images read.
const (
	pgUser = `U="${POSTGRES_USER:-postgres}"; `
	myCred = `P="${MYSQL_ROOT_PASSWORD:-$MARIADB_ROOT_PASSWORD}"; export MYSQL_PWD="$P"; `
	myTool = `pick() { for t in "$@"; do command -v "$t" >/dev/null 2>&1 && { echo "$t"; return; }; done; echo "$1"; }; `
	mongoA = `set --; if [ -n "$MONGO_INITDB_ROOT_USERNAME" ]; then set -- -u "$MONGO_INITDB_ROOT_USERNAME" -p "$MONGO_INITDB_ROOT_PASSWORD" --authenticationDatabase admin; fi; `
	redisA = `C=$(command -v redis-cli || command -v valkey-cli || command -v keydb-cli); [ -n "$REDIS_PASSWORD" ] && export REDISCLI_AUTH="$REDIS_PASSWORD"; `
)

var (
	kindPostgres = appKind{
		Name:      "PostgreSQL dump",
		DataPaths: []string{"/var/lib/postgresql"},
		Dump:      pgUser + `pg_dumpall -U "$U" --clean --if-exists`,
		DumpFile:  "postgres.sql",
		Import:    pgUser + `psql -X -q -v ON_ERROR_STOP=0 -U "$U" -d postgres >/dev/null`,
		Ready:     pgUser + `pg_isready -q -h 127.0.0.1 -U "$U"`,
	}
	kindMySQL = appKind{
		Name:      "MySQL/MariaDB dump",
		DataPaths: []string{"/var/lib/mysql"},
		Dump:      myCred + myTool + `$(pick mariadb-dump mysqldump) -uroot --all-databases --single-transaction --routines --events --triggers`,
		DumpFile:  "mysql.sql",
		Import:    myCred + myTool + `$(pick mariadb mysql) -uroot`,
		Ready:     myCred + myTool + `$(pick mariadb-admin mysqladmin) -h 127.0.0.1 -uroot ping >/dev/null`,
	}
	kindMongo = appKind{
		Name:      "MongoDB dump",
		DataPaths: []string{"/data/db"},
		Dump:      mongoA + `mongodump --archive --quiet "$@"`,
		DumpFile:  "mongo.archive",
		Import:    mongoA + `mongorestore --archive --drop --quiet "$@"`,
		Ready:     mongoA + `if command -v mongosh >/dev/null; then mongosh --quiet "$@" --eval 'db.runCommand({ping:1})' >/dev/null; else mongo --quiet "$@" --eval 'db.runCommand({ping:1})' >/dev/null; fi`,
	}
	kindRedis = appKind{
		Name: "Redis save",
		Pre:  redisA + `"$C" SAVE >/dev/null`,
	}
	kindMinecraft = appKind{
		Name: "Minecraft world save",
		Pre:  `rcon-cli save-off >/dev/null && rcon-cli save-all flush >/dev/null && sleep 2`,
		Post: `rcon-cli save-on >/dev/null`,
	}
)

// imageName returns the repository part of an image reference without the
// registry, tag or digest: "docker.io/library/postgres:16" -> "library/postgres".
func imageName(image string) string {
	s := strings.ToLower(image)
	if i := strings.IndexByte(s, '@'); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndexByte(s, ':'); i > strings.LastIndexByte(s, '/') {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '/'); i > 0 && strings.ContainsAny(s[:i], ".:") {
		s = s[i+1:] // registry host
	}
	return strings.TrimPrefix(s, "library/")
}

// Labels with which an app (a catalog entry, a compose file) says how it is
// backed up, instead of Cloudify guessing from the image name.
const (
	// LabelKind is postgres, mysql, mongo, redis, minecraft or files.
	LabelKind = "cloudify.backup.kind"
	// LabelSkip lists volumes to leave out (caches, thumbnails), comma-separated.
	LabelSkip = "cloudify.backup.skip"
	// LabelPre and LabelPost are commands run in the pod around the file backup.
	LabelPre  = "cloudify.backup.pre"
	LabelPost = "cloudify.backup.post"
)

var kinds = map[string]appKind{"postgres": kindPostgres, "mysql": kindMySQL, "mariadb": kindMySQL, "mongo": kindMongo,
	"redis": kindRedis, "minecraft": kindMinecraft}

// detect returns the app kind of a pod, or nil for plain files. Labels the
// app declares win over the guess from the image name.
func detect(p pods.Pod) *appKind {
	k := detectImage(p)
	if v := strings.ToLower(strings.TrimSpace(p.Labels[LabelKind])); v != "" {
		if known, ok := kinds[v]; ok {
			k = &known
		} else if v == "files" {
			k = nil
		}
	}
	pre, post := strings.TrimSpace(p.Labels[LabelPre]), strings.TrimSpace(p.Labels[LabelPost])
	if pre != "" || post != "" {
		if k == nil {
			k = &appKind{Name: "app flush"}
		}
		if pre != "" {
			k.Pre = pre
		}
		if post != "" {
			k.Post = post
		}
	}
	return k
}

// skipped returns the volumes the app asks to leave out of backups.
func skipped(p pods.Pod) []string {
	var out []string
	for _, s := range strings.Split(p.Labels[LabelSkip], ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// detectImage guesses the app kind from the image name.
func detectImage(p pods.Pod) *appKind {
	name := imageName(p.Image)
	base := name[strings.LastIndexByte(name, '/')+1:]
	switch {
	case name == "itzg/minecraft-server" || name == "itzg/minecraft-bedrock-server":
		k := kindMinecraft
		if name == "itzg/minecraft-bedrock-server" {
			return nil // no RCON in Bedrock
		}
		return &k
	case strings.HasPrefix(name, "bitnami/"):
		return nil // different paths and variables; back up files
	case base == "postgres" || base == "postgis" || strings.HasPrefix(base, "timescaledb") || base == "pgvector":
		k := kindPostgres
		return &k
	case base == "mysql" || base == "mariadb" || base == "percona-server" || base == "percona":
		k := kindMySQL
		return &k
	case base == "mongo" || base == "mongodb-community-server":
		k := kindMongo
		return &k
	case base == "redis" || base == "valkey" || base == "keydb" || strings.HasPrefix(base, "redis-stack"):
		k := kindRedis
		return &k
	}
	return nil
}

// dataVolumes returns the names of the pod's volumes that hold the database
// files (left out of the file backup when a dump is taken).
func (k *appKind) dataVolumes(p pods.Pod) []string {
	var out []string
	for _, v := range p.Volumes {
		for _, dp := range k.DataPaths {
			if v.Path == dp || strings.HasPrefix(v.Path, dp+"/") {
				out = append(out, v.Name)
				break
			}
		}
	}
	return out
}
