package pods

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/mathiassol/cloudify/internal/pods/rt"
)

// ConfigFile sets values in a file of the server's data before every start,
// the way Pterodactyl/Pelican eggs do (config.files): server-port in
// server.properties, and so on. Files that do not exist yet are left alone.
type ConfigFile struct {
	File   string `json:"file"`             // relative to the volume
	Parser string `json:"parser"`           // properties | ini | file | json | yaml
	Volume string `json:"volume,omitempty"` // default: the install volume, or the first volume
	// Create makes the file when it does not exist (e.g. eula.txt).
	Create bool `json:"create,omitempty"`
	// Find maps a key (a line prefix for file, a dotted path for json and
	// yaml, section.key for ini) to its value. Values may use the egg
	// placeholders {{server.build.default.port}}, {{server.build.memory}},
	// {{server.build.env.NAME}} and {{env.NAME}}.
	Find map[string]string `json:"find"`
}

var placeholderRe = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_.]+)\s*\}\}`)

// configValue fills in egg placeholders from the pod's environment.
func configValue(v string, env map[string]string) string {
	return placeholderRe.ReplaceAllStringFunc(v, func(m string) string {
		key := placeholderRe.FindStringSubmatch(m)[1]
		switch {
		case key == "server.build.default.port":
			return env["SERVER_PORT"]
		case key == "server.build.default.ip":
			return "0.0.0.0"
		case key == "server.build.memory":
			return env["SERVER_MEMORY"]
		case strings.HasPrefix(key, "server.build.env."):
			return env[strings.TrimPrefix(key, "server.build.env.")]
		case strings.HasPrefix(key, "env."):
			return env[strings.TrimPrefix(key, "env.")]
		}
		return m
	})
}

// applyConfigFile edits one file in a volume folder. The pod owns what is
// in the folder and the server edits it as root, so every step goes through
// os.Root: a link (or "..") leading out of the folder is refused.
func applyConfigFile(dir string, cf ConfigFile, env map[string]string) error {
	root, err := os.OpenRoot(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	rel := strings.TrimPrefix(path.Clean("/"+filepath.ToSlash(cf.File)), "/")
	if rel == "" {
		return fmt.Errorf("%q is not a file", cf.File)
	}
	rel = filepath.FromSlash(rel)
	b, err := rt.ReadRegular(root, rel)
	created := false
	switch {
	case os.IsNotExist(err) && cf.Create:
		if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
			return err
		}
		b, created = nil, true
		if cf.Parser == "json" || cf.Parser == "yaml" || cf.Parser == "yml" {
			b = []byte("{}")
		}
	case os.IsNotExist(err):
		return nil
	case err != nil:
		return err
	}
	vals := map[string]string{}
	for k, v := range cf.Find {
		vals[k] = configValue(v, env)
	}
	var out []byte
	switch cf.Parser {
	case "properties", "ini":
		out = setKeyValues(b, vals, cf.Parser == "ini")
	case "file":
		if created {
			for _, v := range vals {
				b = append(b, []byte(v+"\n")...)
			}
		}
		out = setLines(b, vals)
	case "json":
		var doc any
		if err := json.Unmarshal(b, &doc); err != nil {
			return fmt.Errorf("%s: %w", cf.File, err)
		}
		for k, v := range vals {
			doc = setPath(doc, splitPath(k), typed(v))
		}
		if out, err = json.MarshalIndent(doc, "", "    "); err != nil {
			return err
		}
	case "yaml", "yml":
		var doc any
		if err := yaml.Unmarshal(b, &doc); err != nil {
			return fmt.Errorf("%s: %w", cf.File, err)
		}
		for k, v := range vals {
			doc = setPath(doc, splitPath(k), typed(v))
		}
		if out, err = yaml.Marshal(doc); err != nil {
			return err
		}
	default:
		return nil // xml and others: left to the server
	}
	if string(out) == string(b) {
		return nil
	}
	mode := os.FileMode(0o644)
	if st, err := root.Stat(rel); err == nil {
		mode = st.Mode().Perm()
	}
	if err := root.WriteFile(rel, out, mode); err != nil {
		return err
	}
	if created {
		// A new file belongs to whoever owns the folder (the server's user).
		chownLike(root, rel)
	}
	return nil
}

// setKeyValues sets key=value lines (properties), or [section] key=value
// (ini, with keys written section.key); missing keys are appended.
func setKeyValues(b []byte, vals map[string]string, ini bool) []byte {
	var lines []string
	seen := map[string]bool{}
	section := ""
	sc := bufio.NewScanner(strings.NewReader(string(b)))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		t := strings.TrimSpace(line)
		if ini && strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			section = strings.Trim(t, "[]")
		}
		if t != "" && !strings.HasPrefix(t, "#") && !strings.HasPrefix(t, ";") && !strings.HasPrefix(t, "!") {
			if i := strings.IndexAny(t, "=:"); i > 0 {
				key := strings.TrimSpace(t[:i])
				full := key
				if ini && section != "" {
					full = section + "." + key
				}
				if v, ok := vals[full]; ok {
					line = key + "=" + v
					seen[full] = true
				}
			}
		}
		lines = append(lines, line)
	}
	for k, v := range vals {
		if !seen[k] && !ini {
			lines = append(lines, k+"="+v)
		}
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

// setLines replaces every line starting with a key by its value.
func setLines(b []byte, vals map[string]string) []byte {
	lines := strings.Split(string(b), "\n")
	for i, l := range lines {
		for k, v := range vals {
			if strings.HasPrefix(strings.TrimSpace(l), k) {
				lines[i] = v
			}
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

var indexRe = regexp.MustCompile(`^(.*)\[(\d+)\]$`)

func splitPath(k string) []string {
	var out []string
	for _, p := range strings.Split(k, ".") {
		if m := indexRe.FindStringSubmatch(p); m != nil {
			if m[1] != "" {
				out = append(out, m[1])
			}
			out = append(out, "["+m[2]+"]")
			continue
		}
		out = append(out, p)
	}
	return out
}

// setPath sets a value in decoded JSON/YAML; missing objects are created.
func setPath(doc any, path []string, v any) any {
	if len(path) == 0 {
		return v
	}
	key := path[0]
	if strings.HasPrefix(key, "[") {
		i, _ := strconv.Atoi(strings.Trim(key, "[]"))
		arr, ok := doc.([]any)
		if !ok || i >= len(arr) {
			return doc // no such element: leave it
		}
		arr[i] = setPath(arr[i], path[1:], v)
		return arr
	}
	m, ok := doc.(map[string]any)
	if !ok {
		m = map[string]any{}
	}
	m[key] = setPath(m[key], path[1:], v)
	return m
}

// typed keeps numbers and booleans as such in JSON and YAML.
func typed(v string) any {
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		return n
	}
	if v == "true" || v == "false" {
		return v == "true"
	}
	return v
}
