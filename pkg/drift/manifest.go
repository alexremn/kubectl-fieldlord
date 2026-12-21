package drift

import (
	"sort"

	"github.com/alexremn/kubectl-fieldlord/pkg/ownership"
)

// Manifest classifies changed leaf paths from a desired-vs-live diff. expectManager
// "" => nothing is a Conflict (manifest mode never infers a baseline). schemaUsed=false
// marks paths absent from the model as degraded list-granularity (unattributed).
// Findings matched by ignore are left out.
func Manifest(added, modified, removed []string, model ownership.Model, expectManager string, ignore Ignore, schemaUsed bool) []Finding {
	var findings []Finding
	add := func(paths []string, change Change) {
		for _, p := range paths {
			if ignore.hasPath(p) {
				continue
			}
			if f, ok := classify(p, change, model, expectManager, ignore, schemaUsed); ok {
				findings = append(findings, f)
			}
		}
	}
	add(added, ChangeAdded)
	add(modified, ChangeModified)
	add(removed, ChangeRemoved)
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Path != findings[j].Path {
			return findings[i].Path < findings[j].Path
		}
		return findings[i].Change < findings[j].Change
	})
	return findings
}

// classify returns ok=false when every manager the change is attributed to is ignored.
func classify(path string, change Change, model ownership.Model, expectManager string, ignore Ignore, schemaUsed bool) (f Finding, ok bool) {
	f = Finding{Path: path, Change: change, ExpectedManager: expectManager}
	owners := comparedOwnersOfPath(model, path)
	if len(owners) == 0 {
		if !schemaUsed {
			f.Granularity = "list" // coarse path that cannot join managedFields
		}
		return f, true
	}
	f.Attributed = true
	// Prefer the expected manager when it (co-)owns the path: a field the expected
	// manager owns, even jointly with others, is a self-change — not a conflict.
	if expectManager != "" {
		if o := expectedOwner(owners, expectManager); o != nil {
			f.ActualOwner = o
			return f, true
		}
	}
	owners = ignore.dropManagers(owners)
	if len(owners) == 0 {
		return f, false
	}
	o := owners[0]
	f.ActualOwner = &o
	// Changed and owned only by manager(s) other than the named baseline.
	if change != ChangeAdded && expectManager != "" {
		f.Conflict = true
	}
	return f, true
}

func comparedOwnersOfPath(model ownership.Model, path string) []ownership.Owner {
	for _, p := range model.Paths {
		if p.Path == path {
			return comparedOwners(p)
		}
	}
	return nil
}
