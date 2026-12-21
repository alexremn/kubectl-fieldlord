package render

import (
	"bytes"
	"strings"
	"testing"

	"github.com/alexremn/kubectl-fieldlord/pkg/ownership"
)

// A custom resource can have any field name. "Erase line, carriage return" in one
// would hide its own row.
func TestTables_EscapeFieldNames(t *testing.T) {
	const hostile, escaped = ".spec.é\x1b[2K\rfake\nline\u009b\u202e", `.spec.é\u001b[2K\u000dfake\u000aline\u009b\u202e`
	owner := ownership.Owner{Manager: "evil"}
	for name, write := range map[string]func(*bytes.Buffer) error{
		"explain": func(b *bytes.Buffer) error {
			return ExplainTable(b, ownership.Model{Paths: []ownership.OwnedPath{{Path: hostile, Owners: []ownership.Owner{owner}}}}, true)
		},
		"drift": func(b *bytes.Buffer) error {
			return DriftTable(b, []DriftRow{{Path: hostile, ActualOwner: &owner}}, true, false)
		},
		"predict": func(b *bytes.Buffer) error {
			return PredictTable(b, []PredictRow{{Field: hostile, Manager: "evil"}}, true)
		},
	} {
		var out bytes.Buffer
		if err := write(&out); err != nil {
			t.Fatal(err)
		}
		if lines := strings.Split(strings.TrimSpace(out.String()), "\n"); len(lines) != 2 || !strings.HasPrefix(lines[1], escaped+"  ") {
			t.Errorf("%s: %q, want one row starting with %q", name, out.String(), escaped)
		}
	}
}
