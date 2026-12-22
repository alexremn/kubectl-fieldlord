package render

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"unicode"
	"unicode/utf16"
)

// JSON writes v as indented JSON followed by a newline. All types are
// structs/slices (no maps), so output is deterministic.
func JSON(w io.Writer, v any) error {
	b, err := marshal(v, func(r rune) string {
		if r > 0xffff {
			r1, r2 := utf16.EncodeRune(r)
			return fmt.Sprintf("\\u%04x\\u%04x", r1, r2)
		}
		return fmt.Sprintf("\\u%04x", r)
	})
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

// marshal returns v as indented JSON, with escape applied to the characters that a
// terminal could act on; encoding/json leaves most of them as they are. They can only
// be inside strings.
func marshal(v any, escape func(rune) string) ([]byte, error) {
	var raw, out bytes.Buffer
	enc := json.NewEncoder(&raw)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	for _, r := range raw.String() {
		if isUnsafe(r) {
			out.WriteString(escape(r))
		} else {
			out.WriteRune(r)
		}
	}
	return out.Bytes(), nil
}

// isUnsafe reports control characters, and format characters and separators, which can
// reorder, hide or break text. YAML does not allow noncharacters such as U+FFFE.
func isUnsafe(r rune) bool {
	return r != '\n' && r != '\t' && unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Noncharacter_Code_Point)
}
