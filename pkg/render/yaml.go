package render

import (
	"bytes"
	"fmt"
	"io"

	"sigs.k8s.io/yaml"
)

// YAML writes v as YAML, converted from the JSON output, so the keys match exactly.
func YAML(w io.Writer, v any) error {
	b, err := marshal(v, func(r rune) string { return fmt.Sprintf("\\U%08x", r) })
	if err != nil {
		return err
	}
	out, err := yaml.JSONToYAML(b)
	if err != nil {
		return err
	}
	// ponytail: the encoder does not escape format characters. JSON is valid YAML too,
	// so such rare output is written in that style.
	if bytes.ContainsFunc(out, isUnsafe) {
		out = b
	}
	_, err = w.Write(out)
	return err
}
