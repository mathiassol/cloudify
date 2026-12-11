package migrate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/mathiassol/cloudify/internal/pods"
)

// Egg is a Pterodactyl (PTDL_v1/v2) or Pelican (PLCN_v*) server template.
type Egg struct {
	Meta struct {
		Version string `json:"version"`
	} `json:"meta"`
	Name         string            `json:"name"`
	Author       string            `json:"author"`
	Description  string            `json:"description"`
	Features     []string          `json:"features"`
	DockerImages map[string]string `json:"docker_images"`
	// imageOrder keeps docker_images in the egg's order (the first is the default).
	imageOrder      []string
	Startup         string            `json:"startup"`
	StartupCommands map[string]string `json:"startup_commands"` // Pelican
	Config          struct {
		Files   json.RawMessage `json:"files"` // a JSON string (Pterodactyl) or an object (Pelican)
		Startup json.RawMessage `json:"startup"`
		Stop    string          `json:"stop"`
	} `json:"config"`
	Scripts struct {
		Installation struct {
			Script     string `json:"script"`
			Container  string `json:"container"`
			Entrypoint string `json:"entrypoint"`
		} `json:"installation"`
	} `json:"scripts"`
	Variables []EggVariable `json:"variables"`
}

// EggVariable is a startup variable (an environment variable of the server).
type EggVariable struct {
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	EnvVariable  string          `json:"env_variable"`
	DefaultValue any             `json:"default_value"`
	UserViewable bool            `json:"user_viewable"`
	UserEditable bool            `json:"user_editable"`
	Rules        json.RawMessage `json:"rules"` // "required|string|max:20" or ["required", "string"]
}

func (v EggVariable) rules() []string {
	var s string
	if json.Unmarshal(v.Rules, &s) == nil {
		return strings.Split(s, "|")
	}
	var l []string
	_ = json.Unmarshal(v.Rules, &l)
	return l
}

func (v EggVariable) defaultString() string {
	switch d := v.DefaultValue.(type) {
	case nil:
		return ""
	case string:
		return d
	case float64:
		return strconv.FormatFloat(d, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(d)
	}
	return fmt.Sprint(v.DefaultValue)
}

// ParseEgg decodes an egg export.
func ParseEgg(b []byte) (*Egg, error) {
	var e Egg
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, fmt.Errorf("not an egg (JSON): %w", err)
	}
	e.imageOrder = keyOrder(b, "docker_images")
	v := e.Meta.Version
	if !strings.HasPrefix(v, "PTDL_") && !strings.HasPrefix(v, "PLCN_") {
		return nil, fmt.Errorf("not a Pterodactyl or Pelican egg (meta.version %q)", v)
	}
	if e.Startup == "" {
		keys := make([]string, 0, len(e.StartupCommands))
		for k := range e.StartupCommands {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) > 0 {
			e.Startup = e.StartupCommands[keys[0]]
		}
	}
	if e.Name == "" || e.Startup == "" || len(e.DockerImages) == 0 {
		return nil, fmt.Errorf("the egg needs a name, a startup command and a docker image")
	}
	return &e, nil
}

// images lists the egg's runtime images, its default (first by label) first.
func (e *Egg) images() []string {
	labels := e.imageOrder
	if len(labels) != len(e.DockerImages) {
		labels = make([]string, 0, len(e.DockerImages))
		for l := range e.DockerImages {
			labels = append(labels, l)
		}
		sort.Strings(labels)
	}
	out := make([]string, 0, len(labels))
	for _, l := range labels {
		out = append(out, e.DockerImages[l])
	}
	return out
}

// configFiles decodes config.files into pod config files.
func (e *Egg) configFiles() []pods.ConfigFile {
	raw := e.Config.Files
	var s string
	if json.Unmarshal(raw, &s) == nil {
		raw = json.RawMessage(s)
	}
	var files map[string]struct {
		Parser string         `json:"parser"`
		Find   map[string]any `json:"find"`
	}
	if json.Unmarshal(raw, &files) != nil {
		return nil
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []pods.ConfigFile
	for _, n := range names {
		f := files[n]
		find := map[string]string{}
		for k, v := range f.Find {
			if s, ok := v.(string); ok { // nested match/replace rules are not supported
				find[k] = s
			} else if v != nil {
				find[k] = fmt.Sprint(v)
			}
		}
		if len(find) > 0 {
			out = append(out, pods.ConfigFile{File: n, Parser: f.Parser, Find: find})
		}
	}
	return out
}

// kind guesses what game the egg is for: player counts and default ports.
func (e *Egg) kind() string {
	s := strings.ToLower(e.Name + " " + e.Startup + " " + strings.Join(e.Features, " "))
	switch {
	case strings.Contains(s, "eula") || strings.Contains(s, "minecraft") || strings.Contains(s, "paper") || strings.Contains(s, "spigot") ||
		strings.Contains(s, "forge") || strings.Contains(s, "fabric") || strings.Contains(s, "purpur") || strings.Contains(s, "velocity") || strings.Contains(s, "bungee"):
		if strings.Contains(s, "bedrock") {
			return "bedrock"
		}
		return "minecraft"
	case strings.Contains(s, "srcds") || strings.Contains(s, "steam") || strings.Contains(strings.ToLower(e.Scripts.Installation.Container), "steamcmd"):
		return "steam"
	}
	return ""
}

// eggParamKey turns an environment variable into a template parameter key.
var keyRe = regexp.MustCompile(`[^A-Za-z0-9_]`)

func eggParamKey(env string) string { return "v_" + keyRe.ReplaceAllString(env, "_") }

// tmplLiteral escapes text for the Go template a Cloudify template is:
// eggs use {{VARIABLE}} in their startup commands, which must stay as is.
func tmplLiteral(s string) string {
	b, _ := json.Marshal(s)
	return strings.ReplaceAll(string(b), "{{", "{{`{{`}}")
}

var idRe = regexp.MustCompile(`[^a-z0-9-]+`)

// EggTemplateID is the template id an egg becomes.
func EggTemplateID(name string) string {
	id := strings.Trim(idRe.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(id) > 50 {
		id = strings.Trim(id[:50], "-")
	}
	return "egg-" + id
}

// EggTemplate turns an egg into Cloudify template YAML: its variables become
// parameters, its install script the pod's install step, config.files the
// pod's config files and config.stop its stop command.
func EggTemplate(e *Egg) (string, error) {
	kind := e.kind()
	port, proto := 25565, "tcp"
	switch kind {
	case "bedrock":
		port, proto = 19132, "udp"
	case "steam":
		port, proto = 27015, "udp"
	case "":
		proto = "both"
	}
	images := e.images()
	type param struct {
		Key      string   `yaml:"key"`
		Label    string   `yaml:"label"`
		Type     string   `yaml:"type"`
		Options  []string `yaml:"options,omitempty"`
		Default  any      `yaml:"default,omitempty"`
		Required bool     `yaml:"required,omitempty"`
		Help     string   `yaml:"help,omitempty"`
	}
	params := []param{
		{Key: "image", Label: "Runtime image", Type: "enum", Options: images, Default: images[0], Help: "From the egg's docker images."},
		{Key: "port", Label: "Game port", Type: "int", Default: port, Required: true},
		{Key: "memory", Label: "Memory (MB)", Type: "int", Default: 2048, Required: true, Help: "Also given to the server as SERVER_MEMORY."},
	}
	if hasFeature(e, "eula") {
		params = append(params, param{Key: "eula", Label: "I accept the Minecraft EULA (aka.ms/MinecraftEULA)", Type: "bool", Default: false, Help: "The server does not start without it."})
	}
	var env []string
	for _, v := range e.Variables {
		if v.EnvVariable == "" {
			continue
		}
		val := tmplLiteral(v.defaultString())
		if v.UserEditable || v.UserViewable {
			p := param{Key: eggParamKey(v.EnvVariable), Label: v.Name, Type: "string", Default: v.defaultString(), Help: v.Description}
			rules := v.rules()
			for _, r := range rules {
				switch {
				case r == "required":
					p.Required = true
				case r == "boolean":
					p.Options = []string{"0", "1"}
					p.Type = "enum"
				case strings.HasPrefix(r, "in:"):
					p.Type, p.Options = "enum", strings.Split(strings.TrimPrefix(r, "in:"), ",")
				}
			}
			if p.Type == "enum" && !contains(p.Options, v.defaultString()) {
				p.Options = append([]string{v.defaultString()}, p.Options...)
			}
			params = append(params, p)
			val = "{{ y ." + p.Key + " }}"
		}
		env = append(env, fmt.Sprintf("    %s: %s", tmplLiteral(v.EnvVariable), val)) // quoted: the name comes from the egg
	}
	var b strings.Builder
	b.WriteString("image: {{ y .image }}\nconsole: true\n")
	if e.Config.Stop != "" {
		fmt.Fprintf(&b, "stopCommand: %s\n", tmplLiteral(e.Config.Stop))
	}
	b.WriteString("memoryMB: {{ .memory }}\nrestart: on-failure\nenv:\n")
	fmt.Fprintf(&b, "    STARTUP: %s\n", tmplLiteral(e.Startup))
	b.WriteString("    SERVER_MEMORY: \"{{ .memory }}\"\n    SERVER_IP: \"0.0.0.0\"\n    SERVER_PORT: \"{{ .port }}\"\n    TZ: UTC\n")
	for _, l := range env {
		b.WriteString(l + "\n")
	}
	b.WriteString("volumes:\n    - name: data\n      path: /home/container\nports:\n")
	if proto == "tcp" || proto == "both" {
		b.WriteString("    - name: game\n      port: {{ .port }}\n      protocol: tcp\n")
	}
	if proto == "udp" || proto == "both" {
		b.WriteString("    - name: game-udp\n      port: {{ .port }}\n      protocol: udp\n")
	}
	switch kind {
	case "minecraft":
		b.WriteString("query:\n    protocol: minecraft\n    port: {{ .port }}\n")
	case "steam":
		b.WriteString("query:\n    protocol: source\n    port: {{ .port }}\n")
	}
	if inst := e.Scripts.Installation; strings.TrimSpace(inst.Script) != "" && inst.Container != "" {
		entry := inst.Entrypoint
		if entry == "" {
			entry = "bash"
		}
		fmt.Fprintf(&b, "install:\n    image: %s\n    entrypoint: [%s]\n    volume: data\n    script: %s\n", tmplLiteral(inst.Container), tmplLiteral(entry), tmplLiteral(inst.Script))
	}
	cfs := e.configFiles()
	if len(cfs) > 0 || hasFeature(e, "eula") {
		b.WriteString("configFiles:\n")
		for _, cf := range cfs {
			fmt.Fprintf(&b, "    - file: %s\n      parser: %s\n      find:\n", tmplLiteral(cf.File), tmplLiteral(cf.Parser))
			keys := make([]string, 0, len(cf.Find))
			for k := range cf.Find {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				fmt.Fprintf(&b, "          %s: %s\n", tmplLiteral(k), tmplLiteral(cf.Find[k]))
			}
		}
		if hasFeature(e, "eula") {
			b.WriteString("{{ if .eula }}\n    - file: eula.txt\n      parser: properties\n      create: true\n      find:\n          eula: \"true\"\n{{ end }}\n")
		}
	}
	endpoint := "tcp"
	if proto == "udp" {
		endpoint = "udp"
	}
	srv := ""
	if kind == "minecraft" {
		srv = "\n    srv: minecraft"
	}
	t := map[string]any{"id": EggTemplateID(e.Name), "name": e.Name, "description": firstLine(e.Description), "category": "games", "icon": "game",
		"params": params, "notes": eggNotes(e), "pod": b.String()}
	out, err := yaml.Marshal(t)
	if err != nil {
		return "", err
	}
	return string(out) + fmt.Sprintf("endpoints:\n  - port: \"{{ .port }}\"\n    protocol: %s\n    label: Game%s\n", endpoint, srv), nil
}

func eggNotes(e *Egg) string {
	n := "Imported from the " + e.Meta.Version + " egg"
	if e.Author != "" {
		n += " by " + e.Author
	}
	n += ". The install script runs once before the first start (see the Logs tab); Reinstall runs it again."
	if e.Config.Stop != "" {
		n += " Stopping types \"" + e.Config.Stop + "\" into the console first."
	}
	return n
}

func hasFeature(e *Egg, f string) bool {
	for _, x := range e.Features {
		if strings.EqualFold(x, f) {
			return true
		}
	}
	return false
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// keyOrder lists the keys of the top-level object field in the order the
// JSON has them.
func keyOrder(b []byte, field string) []string {
	var top map[string]json.RawMessage
	if json.Unmarshal(b, &top) != nil {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(top[field]))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil
	}
	var out []string
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil
		}
		k, _ := t.(string)
		out = append(out, k)
		var skip json.RawMessage
		if dec.Decode(&skip) != nil {
			return nil
		}
	}
	return out
}
