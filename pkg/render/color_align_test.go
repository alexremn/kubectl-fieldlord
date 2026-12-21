package render

import (
	"bytes"
	"io"
	"regexp"
	"testing"

	"github.com/alexremn/kubectl-fieldlord/pkg/ownership"
)

var ansiCode = regexp.MustCompile("\x1b\\[[0-9;]*m")

// forceTerminal makes every writer count as a terminal, so the tables color
// their manager names the way they do in a real shell.
func forceTerminal(t *testing.T) {
	t.Helper()
	old := isTerminal
	isTerminal = func(io.Writer) bool { return true }
	t.Cleanup(func() { isTerminal = old })
}

// Colour must not move columns: a coloured table with its escape codes removed
// is byte-for-byte the plain table.
func TestTables_ColorDoesNotShiftColumns(t *testing.T) {
	osUnsetNoColor(t)
	forceTerminal(t)
	owner := &ownership.Owner{Manager: "kubectl-set", Operation: ownership.OperationUpdate}
	tables := map[string]func(w io.Writer, noColor bool) error{
		"explain": func(w io.Writer, noColor bool) error {
			return ExplainTable(w, ownership.Model{Paths: []ownership.OwnedPath{
				{Path: ".spec.replicas", Owners: []ownership.Owner{{Manager: "kubectl", Operation: ownership.OperationUpdate, APIVersion: "apps/v1", Subresource: "scale"}}},
				{Path: ".spec.selector", Owners: []ownership.Owner{{Manager: "helm", Operation: ownership.OperationApply, APIVersion: "apps/v1", Time: "2026-01-02T03:04:05Z"}}},
			}}, noColor)
		},
		"drift": func(w io.Writer, noColor bool) error {
			return DriftTable(w, []DriftRow{
				{Path: ".spec.template.spec.containers[name=\"api\"].resources.limits.memory", ExpectedManager: "helm", Attributed: true, ActualOwner: owner},
				{Path: ".spec.foo", ExpectedManager: "helm"},
			}, noColor, false)
		},
		"predict": func(w io.Writer, noColor bool) error {
			return PredictTable(w, []PredictRow{
				{Field: ".spec.replicas", Manager: "kubectl", Operation: "Update"},
				{Field: ".spec.template.spec.containers", Manager: "kubectl-set", Operation: "Update"},
			}, noColor)
		},
	}
	for name, render := range tables {
		t.Run(name, func(t *testing.T) {
			var colored, plain bytes.Buffer
			if err := render(&colored, false); err != nil {
				t.Fatal(err)
			}
			if err := render(&plain, true); err != nil {
				t.Fatal(err)
			}
			if !ansiCode.Match(colored.Bytes()) {
				t.Fatalf("expected colored output on a terminal, got %q", colored.String())
			}
			if got := ansiCode.ReplaceAllString(colored.String(), ""); got != plain.String() {
				t.Errorf("colour shifted the columns:\n got:\n%s\nwant:\n%s", got, plain.String())
			}
		})
	}
}
