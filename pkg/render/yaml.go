package render

import (
	"io"

	"sigs.k8s.io/yaml"
)

// YAML writes v as YAML, converted from the JSON output, so the keys match exactly.
func YAML(w io.Writer, v any) error {
	b, err := marshal(v)
	if err != nil {
		return err
	}
	if b, err = yaml.JSONToYAML(b); err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}
