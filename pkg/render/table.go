package render

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/alexremn/kubectl-fieldlord/pkg/ownership"
)

// table lays rows out the way text/tabwriter did here (two spaces between
// columns, the last column unpadded), but measures cells without their ANSI
// colour codes: tabwriter counts those as text, so coloured manager names
// pushed every later column out of line with the header.
type table struct{ rows [][]string }

func (t *table) row(cells ...string) { t.rows = append(t.rows, cells) }

var ansiEscape = regexp.MustCompile("\x1b\\[[0-9;]*m")

// Printable escapes characters a terminal could act on. Field names need it too: a
// custom resource can use any, and the apiserver stores them as they are.
func Printable(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsPrint(r) {
			b.WriteRune(r)
		} else {
			fmt.Fprintf(&b, "\\u%04x", r)
		}
	}
	return b.String()
}

func visibleWidth(s string) int { return utf8.RuneCountInString(ansiEscape.ReplaceAllString(s, "")) }

func (t *table) write(w io.Writer) error {
	var widths []int
	for _, r := range t.rows {
		for i, c := range r[:len(r)-1] {
			if i == len(widths) {
				widths = append(widths, 0)
			}
			widths[i] = max(widths[i], visibleWidth(c))
		}
	}
	var b strings.Builder
	for _, r := range t.rows {
		for i, c := range r {
			b.WriteString(c)
			if i < len(r)-1 {
				b.WriteString(strings.Repeat(" ", widths[i]-visibleWidth(c)+2))
			}
		}
		b.WriteByte('\n')
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// ExplainTable writes the per-field ownership table. Manager names are colorized
// when output is a terminal and color is not disabled.
func ExplainTable(w io.Writer, m ownership.Model, noColor bool) error {
	on := useColor(noColor, isTerminal(w))
	tb := &table{}
	tb.row("FIELD", "MANAGER", "OPERATION", "APIVERSION", "SUBRESOURCE", "TIME", "MULTI")
	for _, p := range m.Paths {
		multi := ""
		if p.MultiOwner {
			multi = "*"
		}
		for i, o := range p.Owners {
			field := Printable(p.Path)
			if i > 0 {
				field = "" // collapse repeated path for readability
			}
			tb.row(field, colorizeManager(o.Manager, on), string(o.Operation), o.APIVersion, Printable(o.Subresource), o.Time, multi)
		}
	}
	return tb.write(w)
}

// DriftRow is the rendering shape for a drift finding (mirrors drift.Finding,
// duplicated here so render does not import drift).
type DriftRow struct {
	Path            string
	ExpectedManager string
	Change          string // manifest diff summary; blank for native-mode rows
	Attributed      bool
	ActualOwner     *ownership.Owner
	Desired, Live   any
	ValuesHidden    bool
}

// DriftTable writes drift findings as an aligned table, with the desired and live
// values as last columns when showValues is set.
func DriftTable(w io.Writer, findings []DriftRow, noColor, showValues bool) error {
	on := useColor(noColor, isTerminal(w))
	tb := &table{}
	header := []string{"FIELD", "EXPECTED", "ACTUAL-MANAGER", "OPERATION", "CHANGE", "ATTRIBUTED"}
	if showValues {
		header = append(header, "DESIRED", "LIVE")
	}
	tb.row(header...)
	for _, f := range findings {
		mgr, op := "", ""
		if f.ActualOwner != nil {
			mgr, op = colorizeManager(f.ActualOwner.Manager, on), string(f.ActualOwner.Operation)
			if f.ActualOwner.Subresource != "" {
				op += " (" + Printable(f.ActualOwner.Subresource) + ")"
			}
		}
		row := []string{Printable(f.Path), colorizeManager(f.ExpectedManager, on), mgr, op, f.Change, fmt.Sprint(f.Attributed)}
		if showValues {
			row = append(row, valueCell(f.Desired, f.Change != "removed", f.ValuesHidden), valueCell(f.Live, f.Change != "added", f.ValuesHidden))
		}
		tb.row(row...)
	}
	return tb.write(w)
}

// maxValueWidth keeps table rows readable; JSON and YAML output has full values.
const maxValueWidth = 60

// valueCell renders a value as one line of JSON; exists is whether that side has the
// field at all.
func valueCell(v any, exists, hidden bool) string {
	switch {
	case !exists:
		return "<none>"
	case hidden:
		return "<hidden>"
	case v == nil:
		return "<unknown>" // a warning says that it could not be read
	}
	var js strings.Builder
	enc := json.NewEncoder(&js)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "<unknown>"
	}
	text := []rune(strings.TrimSuffix(js.String(), "\n"))
	if len(text) > maxValueWidth {
		text = append(text[:maxValueWidth-1], '…')
	}
	return Printable(string(text))
}

// PredictRow is one predicted clobber for table rendering.
type PredictRow struct {
	Field     string
	Manager   string
	Operation string
}

// PredictTable writes the predicted clobber set: which fields a forced apply would
// overwrite and which manager+operation currently owns each.
func PredictTable(w io.Writer, rows []PredictRow, noColor bool) error {
	on := useColor(noColor, isTerminal(w))
	tb := &table{}
	tb.row("FIELD", "CLOBBERS-MANAGER", "OPERATION")
	for _, r := range rows {
		tb.row(Printable(r.Field), colorizeManager(r.Manager, on), r.Operation)
	}
	return tb.write(w)
}
