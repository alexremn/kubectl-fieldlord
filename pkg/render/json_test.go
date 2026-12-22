package render

import (
	"bytes"
	"encoding/json"
	"testing"
	"unicode"

	"sigs.k8s.io/yaml"
)

// encoding/json escapes only control characters below 0x20. Format characters can
// reorder or hide text; U+E0001 needs two \u escapes in JSON and one \U in YAML.
func TestJSONAndYAML_HaveNoRawControlOrFormatCharacters(t *testing.T) {
	for _, name := range []string{"a\x1b\x7f\u0085\u009b2Kb\u00e9", "a\u202eb\u2028\U000e0001\\u202e\u00e9\U0001f600", "a\ufffe\uffff"} {
		testNoRawControlOrFormatCharacters(t, name)
	}
}

func testNoRawControlOrFormatCharacters(t *testing.T, name string) {
	t.Helper()
	for format, write := range map[string]func(*bytes.Buffer) error{
		"json": func(b *bytes.Buffer) error { return JSON(b, ResourceRef{Name: name}) },
		"yaml": func(b *bytes.Buffer) error { return YAML(b, ResourceRef{Name: name}) },
	} {
		var out bytes.Buffer
		if err := write(&out); err != nil {
			t.Fatal(err)
		}
		for _, r := range out.String() {
			if r != '\n' && (unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)) {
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
