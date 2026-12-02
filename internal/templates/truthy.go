package templates

import (
	"bytes"
	"encoding/json"
	"fmt"

	"gopkg.in/yaml.v3"
)

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case []string:
		return len(x) > 0
	default:
		return toInt(x) != 0 || fmt.Sprint(x) != "0"
	}
}

// yamlToJSON decodes YAML into v honouring v's json tags.
func yamlToJSON(src []byte, v any) error {
	var tree any
	if err := yaml.Unmarshal(src, &tree); err != nil {
		return err
	}
	b, err := json.Marshal(tree)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
