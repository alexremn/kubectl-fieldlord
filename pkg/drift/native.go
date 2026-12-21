// Package drift derives ownership drift from a fieldlord ownership model.
package drift

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"sort"

	"github.com/alexremn/kubectl-fieldlord/pkg/ownership"
)

// Change is the kind of difference a manifest-mode finding represents.
type Change string

const (
	ChangeModified Change = "modified"
	ChangeAdded    Change = "added"
	ChangeRemoved  Change = "removed"
)

// Finding is one drifted field: owned by a manager other than the expected one.
type Finding struct {
	Path            string           `json:"path"`
	ExpectedManager string           `json:"expectedManager,omitempty"`
	Attributed      bool             `json:"attributed"`
	ActualOwner     *ownership.Owner `json:"actualOwner,omitempty"`
	Change          Change           `json:"change,omitempty"`
	Conflict        bool             `json:"conflict,omitempty"`
	Granularity     string           `json:"granularity,omitempty"`

	// Set by AddValues. A side without the field is left out.
	Desired      any  `json:"desired,omitempty"`
	Live         any  `json:"live,omitempty"`
	ValuesHidden bool `json:"valuesHidden,omitempty"`
}

// Native reports fields whose owner differs from the expected manager. Fields
// written through the scale subresource count; other subresources (status) are not
// compared with the main applier. If expectManager is empty, the primary applier is
// inferred: the Apply-operation manager owning the most leaf fields (tie-break:
// most leaves, then most-recent Time, then lexicographic name). Errors if no
// Apply manager exists and none was supplied.
func Native(m ownership.Model, expectManager string, ignore Ignore) ([]Finding, error) {
	if len(m.Paths) == 0 {
		return nil, fmt.Errorf("no field ownership recorded (managedFields empty or undecodable); nothing to compare")
	}
	expected := expectManager
	if expected == "" {
		inferred, ok := inferPrimary(m)
		if !ok {
			return nil, fmt.Errorf("cannot infer primary applier (no Apply-operation manager); pass --expect-manager")
		}
		expected = inferred
	}

	var findings []Finding
	for _, p := range m.Paths {
		owners := comparedOwners(p)
		if ignore.hasPath(p.Path) || expectedOwner(owners, expected) != nil {
			continue
		}
		owners = ignore.dropManagers(owners)
		if len(owners) == 0 {
			continue // status-only field, or every owner is ignored
		}
		actual := owners[0]
		findings = append(findings, Finding{
			Path:            p.Path,
			ExpectedManager: expected,
			Attributed:      true,
			ActualOwner:     &actual,
		})
	}
	sort.Slice(findings, func(i, j int) bool { return findings[i].Path < findings[j].Path })
	return findings, nil
}

// scaleSubresource is how autoscalers and `kubectl scale` write a workload's
// .spec.replicas, a field the main applier can own too.
const scaleSubresource = "scale"

// comparedOwners returns the owners that compete with the main applier: writers of
// the main resource and of the scale subresource.
func comparedOwners(p ownership.OwnedPath) []ownership.Owner {
	var out []ownership.Owner
	for _, o := range p.Owners {
		if o.Subresource == "" || o.Subresource == scaleSubresource {
			out = append(out, o)
		}
	}
	return out
}

// expectedOwner returns mgr's main-resource entry, or nil. A scale write under the
// same name is a separate manager to the apiserver (`kubectl scale` and
// `kubectl apply --server-side` are both "kubectl"), so it does not count.
func expectedOwner(owners []ownership.Owner, mgr string) *ownership.Owner {
	for _, o := range owners {
		if o.Manager == mgr && o.Subresource == "" {
			return &o
		}
	}
	return nil
}

func inferPrimary(m ownership.Model) (string, bool) {
	type stat struct {
		count  int
		latest string // max Owner.Time seen (RFC3339 lexicographic == chronological)
	}
	stats := map[string]*stat{}
	for _, p := range m.Paths {
		for _, o := range p.Owners {
			if o.Operation != ownership.OperationApply || o.Subresource != "" {
				continue
			}
			s := stats[o.Manager]
			if s == nil {
				s = &stat{}
				stats[o.Manager] = s
			}
			s.count++
			if o.Time > s.latest {
				s.latest = o.Time
			}
		}
	}
	if len(stats) == 0 {
		return "", false
	}
	// Names are unique map keys, so this order is total and the pick is
	// independent of map iteration order.
	return slices.MinFunc(slices.Collect(maps.Keys(stats)), func(a, b string) int {
		return cmp.Or(
			cmp.Compare(stats[b].count, stats[a].count),   // most leaves first
			cmp.Compare(stats[b].latest, stats[a].latest), // then most recent
			cmp.Compare(a, b), // then name
		)
	}), true
}
