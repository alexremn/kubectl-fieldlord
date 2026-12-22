package cmd

import (
	"fmt"
	"io"
	"strings"

	"github.com/alexremn/kubectl-fieldlord/pkg/render"
)

// ExitError carries a process exit code out of a command's RunE.
// Code 2 with a nil Err means "findings present" (CI gate) and is printed quietly.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string {
	if e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

func (e *ExitError) Unwrap() error { return e.Err }

// PrintError writes err for a terminal, joined errors one by one. Errors quote names
// and messages from the cluster: control characters are escaped, and a line break in a
// message is followed by an indent, so that it cannot pass for an error of its own.
func PrintError(w io.Writer, err error) {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range joined.Unwrap() {
			PrintError(w, e)
		}
		return
	}
	lines := strings.Split(err.Error(), "\n")
	for i := range lines {
		lines[i] = render.Printable(lines[i])
	}
	fmt.Fprintln(w, "Error:", strings.Join(lines, "\n  "))
}
