// Package catalog is the app catalog: ready-made apps described by a compose
// file plus what Cloudify needs to know about them (what they are, what they
// need, which variables to ask for). Apps deploy through compose import.
//
// Apps come from the catalog built into Cloudify and from community catalogs
// added by Git URL. A catalog is a repository with one folder per app:
//
//	apps/<id>/app.yaml       metadata (see App)
//	apps/<id>/compose.yaml   the compose file (or inline as compose: in app.yaml)
//
// Apps declare how they are backed up with labels in the compose file
// (cloudify.backup.kind, .skip, .pre, .post) and their health with the
// compose healthcheck, instead of Cloudify guessing from image names.
package catalog

import (
	"embed"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

//go:embed apps
var builtinFS embed.FS

// Builtin is the source name of the catalog that ships with Cloudify.
const Builtin = "builtin"

// Variable is a value the app asks for at deploy time. Name is the compose
// variable (${NAME}).
type Variable struct {
	Name     string `yaml:"name" json:"name"`
	Label    string `yaml:"label" json:"label"`
	Help     string `yaml:"help,omitempty" json:"help,omitempty"`
	Default  string `yaml:"default,omitempty" json:"default,omitempty"`
	Required bool   `yaml:"required,omitempty" json:"required,omitempty"`
	Secret   bool   `yaml:"secret,omitempty" json:"secret,omitempty"`
	// Generate fills an empty value with a random string of this length.
	Generate int `yaml:"generate,omitempty" json:"generate,omitempty"`
}

// Resources is what the app needs to run comfortably (all services).
type Resources struct {
	CPU      float64 `yaml:"cpu,omitempty" json:"cpu,omitempty"`
	MemoryMB int     `yaml:"memoryMB,omitempty" json:"memoryMB,omitempty"`
	DiskGB   int     `yaml:"diskGB,omitempty" json:"diskGB,omitempty"`
}

// App is a catalog entry.
type App struct {
	ID          string     `yaml:"id" json:"id"`
	Name        string     `yaml:"name" json:"name"`
	Description string     `yaml:"description" json:"description"`
	Category    string     `yaml:"category" json:"category"`
	Tags        []string   `yaml:"tags,omitempty" json:"tags,omitempty"`
	Website     string     `yaml:"website,omitempty" json:"website,omitempty"`
	Icon        string     `yaml:"icon,omitempty" json:"icon,omitempty"` // an emoji or a short text
	Resources   Resources  `yaml:"resources,omitempty" json:"resources"`
	Variables   []Variable `yaml:"variables,omitempty" json:"variables,omitempty"`
	// Notes are shown after deploying: first login, where to look.
	Notes   string `yaml:"notes,omitempty" json:"notes,omitempty"`
	Compose string `yaml:"compose,omitempty" json:"compose,omitempty"`

	Source string `yaml:"-" json:"source"` // builtin or a source id
	Error  string `yaml:"-" json:"error,omitempty"`
}

// Key identifies an app across sources.
func (a App) Key() string { return a.Source + "/" + a.ID }

// Categories in the order the console shows them.
var Categories = []string{"Productivity", "Media", "Photos", "Development", "Monitoring", "Security", "Home", "Communication",
	"Finance", "Websites", "Databases", "Games", "Other"}

var (
	idRe  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	varRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// parse reads app.yaml (and compose.yaml next to it, if compose is not inline).
func parse(meta []byte, compose []byte, source string) (App, error) {
	var a App
	if err := yaml.Unmarshal(meta, &a); err != nil {
		return a, fmt.Errorf("app.yaml: %w", err)
	}
	a.Source = source
	if !idRe.MatchString(a.ID) {
		return a, fmt.Errorf("id %q must be lowercase letters, digits and '-'", a.ID)
	}
	if strings.TrimSpace(a.Name) == "" || strings.TrimSpace(a.Description) == "" {
		return a, fmt.Errorf("%s: name and description are required", a.ID)
	}
	if a.Compose == "" {
		a.Compose = string(compose)
	}
	if strings.TrimSpace(a.Compose) == "" {
		return a, fmt.Errorf("%s: no compose file", a.ID)
	}
	if len(a.Compose) > 256<<10 {
		return a, fmt.Errorf("%s: compose file larger than 256 KB", a.ID)
	}
	known := false
	for _, c := range Categories {
		if c == a.Category {
			known = true
		}
	}
	if !known {
		a.Category = "Other"
	}
	seen := map[string]bool{}
	for _, v := range a.Variables {
		if !varRe.MatchString(v.Name) || seen[v.Name] {
			return a, fmt.Errorf("%s: variable %q is invalid or repeated", a.ID, v.Name)
		}
		seen[v.Name] = true
		if v.Generate < 0 || v.Generate > 128 {
			return a, fmt.Errorf("%s: variable %s: generate must be 0 to 128", a.ID, v.Name)
		}
	}
	if len(a.Description) > 300 {
		a.Description = a.Description[:300]
	}
	return a, nil
}

// load reads every app under apps/ in a catalog file system. Apps that fail
// to parse are returned with Error set, so people see why they are missing.
func load(fsys fs.FS, source string) []App {
	var out []App
	entries, err := fs.ReadDir(fsys, "apps")
	if err != nil {
		return nil
	}
	for _, e := range entries {
		dir := path.Join("apps", e.Name())
		if !e.IsDir() {
			continue
		}
		meta, err := fs.ReadFile(fsys, path.Join(dir, "app.yaml"))
		if err != nil {
			continue
		}
		compose, _ := fs.ReadFile(fsys, path.Join(dir, "compose.yaml"))
		a, err := parse(meta, compose, source)
		if err != nil {
			if a.ID == "" {
				a.ID = e.Name()
			}
			a.Source, a.Error = source, err.Error()
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// BuiltinApps returns the apps that ship with Cloudify.
func BuiltinApps() []App { return load(builtinFS, Builtin) }
