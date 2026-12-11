package compose

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	"gopkg.in/yaml.v3"
)

// A compose file is read in a scratch folder holding only what was
// uploaded, but compose-go opens whatever paths the file names: env_file,
// label_file, include and extends could read any file on the server. These
// checks keep every file it reads inside the folder.

// localRef checks a file reference written in a compose file: a literal
// path inside the project (variables could point anywhere once filled in).
func localRef(what, p string) error {
	switch {
	case p == "":
		return nil
	case strings.ContainsAny(p, "$~"):
		return fmt.Errorf("%s %q: use a plain path inside the project (no variables or ~)", what, p)
	case path.IsAbs(filepath.ToSlash(p)) || filepath.IsAbs(p) || filepath.VolumeName(p) != "" || strings.HasPrefix(p, `\`):
		return fmt.Errorf("%s %q must be a path inside the project, not an absolute path", what, p)
	}
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if seg == ".." {
			return fmt.Errorf("%s %q must be a path inside the project", what, p)
		}
	}
	return nil
}

// strs reads a string or a list of strings.
func strs(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		var out []string
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// checkIncludes checks the include and extends references of one YAML
// file (every document in it). Files that are not compose YAML are skipped:
// compose-go would refuse to load them anyway.
func checkIncludes(name, content string) error {
	dec := yaml.NewDecoder(bytes.NewReader([]byte(content)))
	for {
		var doc map[string]any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return nil
		}
		for _, inc := range asList(doc["include"]) {
			if s, ok := inc.(string); ok {
				inc = map[string]any{"path": s}
			}
			m, ok := inc.(map[string]any)
			if !ok {
				continue
			}
			for _, p := range strs(m["path"]) {
				if err := localRef(name+": include", p); err != nil {
					return err
				}
			}
			for _, p := range strs(m["env_file"]) {
				if err := localRef(name+": include env_file", p); err != nil {
					return err
				}
			}
			if p, ok := m["project_directory"].(string); ok {
				if err := localRef(name+": include project_directory", p); err != nil {
					return err
				}
			}
		}
		services, _ := doc["services"].(map[string]any)
		for svc, raw := range services {
			s, _ := raw.(map[string]any)
			ext, _ := s["extends"].(map[string]any)
			if f, ok := ext["file"].(string); ok {
				if err := localRef(name+": service "+svc+" extends file", f); err != nil {
					return err
				}
			}
		}
	}
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

// checkSources checks the compose file and every uploaded file (any of
// them may be included).
func checkSources(src Source) error {
	if err := checkIncludes("compose file", src.Compose); err != nil {
		return err
	}
	for name, content := range src.Files {
		if err := checkIncludes(name, content); err != nil {
			return err
		}
	}
	return nil
}

// resolveFiles reads the env_file and label_file entries of a loaded
// project, after checking they are inside dir. Read errors never quote the
// file (dotenv parse errors include the offending line).
func resolveFiles(proj *types.Project, dir string) (*types.Project, error) {
	check := func(svc string, spec types.ContainerSpec) error {
		for _, f := range spec.EnvFiles {
			if !inside(dir, f.Path) {
				return fmt.Errorf("service %s: env_file %s must be a file inside the project", svc, f.Path)
			}
		}
		for _, f := range spec.LabelFiles {
			if !inside(dir, f) {
				return fmt.Errorf("service %s: label_file %s must be a file inside the project", svc, f)
			}
		}
		return nil
	}
	for name, s := range proj.Services {
		if err := check(name, s.ContainerSpec); err != nil {
			return nil, err
		}
		for _, h := range s.PreStart {
			if err := check(name, h.ContainerSpec); err != nil {
				return nil, err
			}
		}
	}
	p, err := proj.WithServicesEnvironmentResolved(false)
	if err != nil {
		return nil, errors.New("an env_file could not be read: check that it is KEY=value lines")
	}
	if p, err = p.WithServicesLabelsResolved(false); err != nil {
		return nil, errors.New("a label_file could not be read: check that it is KEY=value lines")
	}
	return p, nil
}

// inside reports whether p (absolute, or relative to dir) is in dir.
func inside(dir, p string) bool {
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	_, ok := relTo(dir, filepath.Clean(p))
	return ok
}
