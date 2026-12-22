package render

import (
	"bytes"
	"encoding/json"
	"testing"

	"sigs.k8s.io/yaml"
)

// encoding/json escapes only control characters below 0x20.
func TestJSONAndYAML_HaveNoRawControlCharacters(t *testing.T) {
	const name = "a\x1b\x7f\u0085\u009b2Kb\u00e9"
	for format, write := range map[string]func(*bytes.Buffer) error{
		"json": func(b *bytes.Buffer) error { return JSON(b, ResourceRef{Name: name}) },
		"yaml": func(b *bytes.Buffer) error { return YAML(b, ResourceRef{Name: name}) },
	} {
		var out bytes.Buffer
		if err := write(&out); err != nil {
			t.Fatal(err)
		}
		for _, r := range out.String() {
			if r < 0x20 && r != '\n' || r >= 0x7f && r <= 0x9f {
				t.Errorf("%s: raw %U in %q", format, r, out.String())
			}
		}
		var got ResourceRef
		decode := json.Unmarshal
		if format == "yaml" {
			decode = func(b []byte, v any) error { return yaml.Unmarshal(b, v) }
		}
		if err := decode(out.Bytes(), &got); err != nil || got.Name != name {
			t.Errorf("%s: read back %q (%v), want %q", format, got.Name, err, name)
		}
	}
}
