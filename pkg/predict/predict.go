// Package predict runs a Server-Side Apply dry-run to predict which fields a
// forced apply would clobber, and which managers currently own them.
package predict

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/utils/ptr"
)

// ConflictPath is one field a forced apply would clobber, with the owning manager
// scraped from the conflict message. Field is a structured-merge-diff path string
// identical to the ownership decoder's rendering (e.g. `.spec.replicas`).
type ConflictPath struct {
	Field       string
	Manager     string
	Subresource string // how Manager wrote the field; "" is the main resource
}

// Probe issues a non-force Server-Side Apply under DryRun:["All"] as fieldManager
// and returns the conflict set. No conflict -> (nil, nil). Any other error (RBAC,
// network, webhook dry-run failure, a 409 that is not a field-manager conflict)
// propagates so the caller can report "could not predict" rather than "no conflicts".
func Probe(ctx context.Context, ri dynamic.ResourceInterface, name string, data []byte, fieldManager string) ([]ConflictPath, error) {
	_, err := ri.Patch(ctx, name, types.ApplyPatchType, data, metav1.PatchOptions{
		FieldManager: fieldManager,
		Force:        ptr.To(false),
		DryRun:       []string{metav1.DryRunAll},
	})
	return extractConflicts(err)
}

func extractConflicts(err error) ([]ConflictPath, error) {
	if err == nil {
		return nil, nil
	}
	if !apierrors.IsConflict(err) {
		return nil, err
	}
	var se *apierrors.StatusError
	if !errors.As(err, &se) {
		return nil, err
	}
	var out []ConflictPath
	if d := se.Status().Details; d != nil {
		for _, c := range d.Causes {
			if c.Type != metav1.CauseTypeFieldManagerConflict {
				continue
			}
			manager, subresource := parseOwner(c.Message)
			out = append(out, ConflictPath{Field: c.Field, Manager: manager, Subresource: subresource})
		}
	}
	// A 409 with no field-manager causes is not an ownership conflict (e.g. a
	// stale metadata.resourceVersion): the apply would fail outright, so an empty
	// set here would be a false all-clear.
	if len(out) == 0 {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Field != out[j].Field {
			return out[i].Field < out[j].Field
		}
		return out[i].Manager < out[j].Manager
	})
	return out, nil
}

// parseOwner reads `conflict with "<manager>" with subresource "<subresource>"...`,
// where the second part is optional. What it cannot read is "".
func parseOwner(msg string) (manager, subresource string) {
	manager, rest := quotedAfter(msg, "conflict with ")
	subresource, _ = quotedAfter(rest, " with subresource ")
	return manager, subresource
}

// quotedAfter reads the Go-quoted string that follows prefix in s (it can hold
// escaped quotes) and returns what comes after it.
func quotedAfter(s, prefix string) (value, rest string) {
	s, ok := strings.CutPrefix(s, prefix)
	if !ok {
		return "", ""
	}
	q, err := strconv.QuotedPrefix(s)
	if err != nil {
		return "", ""
	}
	value, err = strconv.Unquote(q)
	if err != nil {
		return "", ""
	}
	return value, s[len(q):]
}
