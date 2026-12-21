package render

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestDriftTable_Values(t *testing.T) {
	var out bytes.Buffer
	rows := []DriftRow{
		{Path: ".a", Change: "modified", Desired: float64(3), Live: int64(5)},
		{Path: ".b", Change: "added", Desired: "<x>\n\x1b[31m\u009b\u202e"},
		{Path: ".c", Change: "removed", Live: strings.Repeat("é", 100)},
		{Path: ".d", Change: "modified", ValuesHidden: true},
		{Path: ".e", Change: "added", ValuesHidden: true},
		{Path: ".f", Change: "modified", Desired: json.RawMessage("null")}, // live could not be read
		{Path: ".g", Change: "added", Desired: strings.Repeat("x", maxValueWidth-2)},
	}
	if err := DriftTable(&out, rows, true, true); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	for i, want := range [][2]string{
		{"DESIRED", "LIVE"},
		{"3", "5"},
		// Values come from the cluster: nothing in them may reach the terminal raw.
		{`"<x>\n\u001b[31m\u009b\u202e"`, "<none>"},
		{"<none>", `"` + strings.Repeat("é", maxValueWidth-2) + "…"},
		{"<hidden>", "<hidden>"},
		{"<hidden>", "<none>"},
		{"null", "<unknown>"},
		{`"` + strings.Repeat("x", maxValueWidth-2) + `"`, "<none>"}, // just fits
	} {
		f := strings.Fields(lines[i])
		if got := [2]string{f[len(f)-2], f[len(f)-1]}; got != want {
			t.Errorf("line %d: %q, want %q", i, got, want)
		}
	}

	out.Reset()
	if err := DriftTable(&out, rows, true, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "DESIRED") || strings.Contains(out.String(), "<hidden>") {
		t.Errorf("values shown without being asked for:\n%s", out.String())
	}
}
