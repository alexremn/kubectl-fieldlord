package drift

import (
	"encoding/json"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"
	"sigs.k8s.io/structured-merge-diff/v7/typed"
	"sigs.k8s.io/structured-merge-diff/v7/value"
)

// jsonNull stands for a field that is there and null; a nil value means no field.
var jsonNull = json.RawMessage("null")

// AddValues fills in the desired and live value of each finding; cmp, desired and
// live are what the findings came from. It returns the paths it could not read.
//
// Every value in a Secret is hidden, not only data and stringData: some tools keep
// a copy of the whole manifest in an annotation.
func AddValues(findings []Finding, cmp *typed.Comparison, desired, live *unstructured.Unstructured) (unread []string) {
	if isSecret(live) || isSecret(desired) {
		for i := range findings {
			findings[i].ValuesHidden = true
		}
		return nil
	}
	paths := map[string]fieldpath.Path{}
	for _, s := range []*fieldpath.Set{cmp.Added, cmp.Modified, cmp.Removed} {
		s.Leaves().Iterate(func(p fieldpath.Path) {
			key := p.String()
			if other, ok := paths[key]; ok && !other.Equals(p) {
				paths[key] = nil // a.b can be one key or two; do not guess
				return
			}
			paths[key] = p.Copy()
		})
	}
	for i := range findings {
		f := &findings[i]
		inDesired, inLive := true, true
		if f.Change != ChangeRemoved {
			f.Desired, inDesired = valueAt(desired.Object, paths[f.Path])
		}
		if f.Change != ChangeAdded {
			f.Live, inLive = valueAt(live.Object, paths[f.Path])
		}
		if !inDesired || !inLive {
			unread = append(unread, f.Path)
		}
	}
	return unread
}

func valueAt(v any, path fieldpath.Path) (any, bool) {
	if len(path) == 0 {
		return nil, false
	}
	for _, e := range path {
		var ok bool
		if e.FieldName != nil {
			m, _ := v.(map[string]any)
			v, ok = m[*e.FieldName]
		} else {
			list, _ := v.([]any)
			v, ok = listItem(list, e)
		}
		if !ok {
			return nil, false
		}
	}
	if v == nil {
		return jsonNull, true
	}
	return v, true
}

// listItem returns the item e selects. Items that repeat a key or value are
// compared together, so they are returned together, as a list.
func listItem(list []any, e fieldpath.PathElement) (any, bool) {
	var exact, defaulted []any
	for i, item := range list {
		switch {
		case e.Index != nil:
			if i == *e.Index {
				return item, true
			}
		case e.Value != nil:
			if value.Equals(value.NewValueInterface(item), *e.Value) {
				exact = append(exact, item)
			}
		case e.Key != nil:
			switch m, _ := item.(map[string]any); matchKey(m, *e.Key) {
			case keyExact:
				exact = append(exact, item)
			case keyDefaulted:
				defaulted = append(defaulted, item)
			}
		}
	}
	if len(exact) == 0 {
		exact = defaulted
	}
	switch len(exact) {
	case 0:
		return nil, false
	case 1:
		return exact[0], true
	}
	return exact, true
}

type keyMatch int

const (
	keyDiffers keyMatch = iota
	keyDefaulted
	keyExact
)

// matchKey compares an item with a list key. The path holds the schema's default
// for a key field the item leaves out (a port's protocol), hence keyDefaulted. The
// default itself is not checked: only a side that has the path is searched, so an
// item with the default is there unless another one matches exactly.
func matchKey(item map[string]any, key value.FieldList) keyMatch {
	match, present := keyExact, 0
	for _, k := range key {
		v, ok := item[k.Name]
		if !ok {
			match = keyDefaulted
			continue
		}
		if !value.Equals(value.NewValueInterface(v), k.Value) {
			return keyDiffers
		}
		present++
	}
	if present == 0 {
		return keyDiffers
	}
	return match
}
