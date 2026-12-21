package render

import (
	"fmt"
	"io"
	"regexp"
	"strings"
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
			field := p.Path
			if i > 0 {
				field = "" // collapse repeated path for readability
			}
			tb.row(field, colorizeManager(o.Manager, on), string(o.Operation), o.APIVersion, o.Subresource, o.Time, multi)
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
}

// DriftTable writes drift findings as an aligned table.
func DriftTable(w io.Writer, findings []DriftRow, noColor bool) error {
	on := useColor(noColor, isTerminal(w))
	tb := &table{}
	tb.row("FIELD", "EXPECTED", "ACTUAL-MANAGER", "OPERATION", "CHANGE", "ATTRIBUTED")
	for _, f := range findings {
		mgr, op := "", ""
		if f.ActualOwner != nil {
			mgr, op = colorizeManager(f.ActualOwner.Manager, on), string(f.ActualOwner.Operation)
			if f.ActualOwner.Subresource != "" {
				op += " (" + f.ActualOwner.Subresource + ")"
			}
		}
		tb.row(f.Path, colorizeManager(f.ExpectedManager, on), mgr, op, f.Change, fmt.Sprint(f.Attributed))
	}
	return tb.write(w)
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
		tb.row(r.Field, colorizeManager(r.Manager, on), r.Operation)
	}
	return tb.write(w)
}
