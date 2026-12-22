package drift

import (
	"encoding/base64"
	"errors"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"
)

func isSecret(u *unstructured.Unstructured) bool { return u.GetKind() == "Secret" }

// HideSecretValue removes the value that a schema error about a Secret quotes
// ("...: expected string, got <value>"), whether structured-merge-diff or the
// apiserver wrote it. Later errors in the same message go too: a value can hold
// any text, so its end cannot be found.
func HideSecretValue(obj *unstructured.Unstructured, err error) error {
	if err == nil || !isSecret(obj) {
		return err
	}
	if msg, _, found := strings.Cut(err.Error(), ", got "); found {
		return errors.New(msg + " (value hidden)")
	}
	return err
}

func isCoreSecret(u *unstructured.Unstructured) bool { return isSecret(u) && u.GetAPIVersion() == "v1" }

// FoldStringData moves a Secret's stringData into data in place, the way the
// apiserver stores it. What is not a string stays, for the schema check to report.
func FoldStringData(u *unstructured.Unstructured) {
	fields, ok := u.Object["stringData"].(map[string]any)
	if !ok || !isCoreSecret(u) {
		return
	}
	data, ok := u.Object["data"].(map[string]any)
	if !ok {
		if u.Object["data"] != nil {
			return
		}
		data = map[string]any{}
	}
	for k, v := range fields {
		if s, isString := v.(string); isString {
			data[k] = base64.StdEncoding.EncodeToString([]byte(s))
			delete(fields, k)
		}
	}
	if len(data) > 0 {
		u.Object["data"] = data
	}
	if len(fields) == 0 {
		delete(u.Object, "stringData")
	}
}

var dataField, stringDataField = fieldpath.MakePathOrDie("data"), fieldpath.MakePathOrDie("stringData")

// Ownership returns live's managedFields and the fields that manager owns in them.
//
// The apiserver tracks a Secret's stringData apart from data, although both are the
// same keys, so here the owner of a stringData key owns the data key. When managers
// wrote a key in different ways, the apiserver did not notice that one overwrote the
// other: manager is then left out of that key's owners, for the others to show up.
func Ownership(live *unstructured.Unstructured, manager string) ([]metav1.ManagedFieldsEntry, *fieldpath.Set) {
	entries := slices.Clone(live.GetManagedFields())
	if !isCoreSecret(live) {
		return entries, ManagerOwnedSet(entries, manager)
	}
	sets := make([]*fieldpath.Set, len(entries))
	asData, rivals := &fieldpath.Set{}, &fieldpath.Set{}
	for i, e := range entries {
		sets[i] = fieldSet(e)
		asData = asData.Union(sets[i].WithPrefix(dataField[0]))
	}
	for i, e := range entries {
		sets[i].WithPrefix(stringDataField[0]).Iterate(func(key fieldpath.Path) {
			path := append(dataField.Copy(), key...)
			switch {
			case !asData.Has(key):
				sets[i].Insert(path)
			case e.Manager != manager:
				sets[i].Insert(path)
				rivals.Insert(path)
			}
		})
		if !sets[i].Empty() { // empty when it could not be read: keep it, for the warning
			setFields(&entries[i], sets[i])
		}
	}
	owned := ManagerOwnedSet(entries, manager)
	for i, e := range entries {
		if e.Manager == manager && !sets[i].Empty() {
			setFields(&entries[i], sets[i].Difference(rivals))
		}
	}
	return entries, owned
}

// setFields replaces the fields of e.
func setFields(e *metav1.ManagedFieldsEntry, set *fieldpath.Set) {
	e.FieldsV1 = nil
	if raw, err := set.ToJSON(); err == nil && !set.Empty() {
		e.FieldsV1 = metav1.NewFieldsV1(string(raw))
	}
}

// UsesStringData reports whether desired, or another manager of live, writes a
// Secret's stringData. The apiserver sees no conflict between that and data.
func UsesStringData(desired, live *unstructured.Unstructured, manager string) bool {
	if !isCoreSecret(live) {
		return false
	}
	fields, _ := desired.Object["stringData"].(map[string]any)
	return len(fields) > 0 || slices.ContainsFunc(live.GetManagedFields(), func(e metav1.ManagedFieldsEntry) bool {
		return e.Manager != manager && !fieldSet(e).WithPrefix(stringDataField[0]).Empty()
	})
}
