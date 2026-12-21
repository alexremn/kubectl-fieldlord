package drift

import (
	"slices"

	"github.com/alexremn/kubectl-fieldlord/pkg/ownership"
)

// Ignore holds the caller's opt-outs. Both kinds match exactly; paths use the
// format findings are printed in.
type Ignore struct {
	Managers []string
	Paths    []string
}

func (ig Ignore) hasPath(path string) bool { return slices.Contains(ig.Paths, path) }

// dropManagers returns owners without the ignored managers. A finding goes away
// only when this leaves nothing: another unexpected owner still counts.
func (ig Ignore) dropManagers(owners []ownership.Owner) []ownership.Owner {
	var out []ownership.Owner
	for _, o := range owners {
		if !slices.Contains(ig.Managers, o.Manager) {
			out = append(out, o)
		}
	}
	return out
}
