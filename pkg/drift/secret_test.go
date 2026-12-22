package drift

import (
	"reflect"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"

	"github.com/alexremn/kubectl-fieldlord/pkg/ownership"
)

func secret(fields map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Secret"}}
	for k, v := range fields {
		u.Object[k] = v
	}
	return u
}

func TestFoldStringData_StoresItTheWayTheServerDoes(t *testing.T) {
	for name, c := range map[string]struct{ in, want map[string]any }{
		"no data": {
			map[string]any{"stringData": map[string]any{"a": "x"}},
			map[string]any{"data": map[string]any{"a": "eA=="}},
		},
		"stringData wins over data": {
			map[string]any{"data": map[string]any{"a": "b2xk", "b": "eQ=="}, "stringData": map[string]any{"a": "x"}},
			map[string]any{"data": map[string]any{"a": "eA==", "b": "eQ=="}},
		},
		"empty stringData": {
			map[string]any{"stringData": map[string]any{}},
			map[string]any{},
		},
		// Left alone, so that the schema check still reports it by name.
		"not a string": {
			map[string]any{"stringData": map[string]any{"a": "x", "pin": int64(1)}},
			map[string]any{"data": map[string]any{"a": "eA=="}, "stringData": map[string]any{"pin": int64(1)}},
		},
		"data of the wrong type": {
			map[string]any{"data": "x", "stringData": map[string]any{"a": "x"}},
			map[string]any{"data": "x", "stringData": map[string]any{"a": "x"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			u := secret(c.in)
			FoldStringData(u)
			if want := secret(c.want); !reflect.DeepEqual(u.Object, want.Object) {
				t.Errorf("got %v, want %v", u.Object, want.Object)
			}
		})
	}
	other := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "example.com/v1", "kind": "Secret", "stringData": map[string]any{"a": "x"}}}
	FoldStringData(other)
	if other.Object["stringData"] == nil {
		t.Error("a custom resource named Secret must stay as it is")
	}
}

func TestOwnership_SecretKeysWrittenAsDataAndStringData(t *testing.T) {
	const a, asString = `{"f:data":{"f:a":{}}}`, `{"f:stringData":{"f:a":{}}}`
	for name, c := range map[string]struct {
		fields    map[string]string // by manager; the expected one is helm
		owners    []string          // of .data.a
		helmOwned bool              // a removal of .data.a from the manifest is reported
	}{
		"only as stringData":              {map[string]string{"helm": asString}, []string{"helm"}, true},
		"changed as data afterwards":      {map[string]string{"helm": asString, "editor": a}, []string{"editor"}, false},
		"changed as stringData":           {map[string]string{"helm": a, "editor": asString}, []string{"editor"}, true},
		"shared as data":                  {map[string]string{"helm": a, "editor": a}, []string{"editor", "helm"}, true},
		"written both ways by helm":       {map[string]string{"helm": `{"f:data":{"f:a":{}},"f:stringData":{"f:a":{}}}`}, []string{"helm"}, true},
		"next to an entry with no fields": {map[string]string{"helm": asString, "broken": `{"f:data":5}`}, []string{"helm"}, true},
	} {
		t.Run(name, func(t *testing.T) {
			in := make([]metav1.ManagedFieldsEntry, 0, len(c.fields))
			for manager, fields := range c.fields {
				in = append(in, metav1.ManagedFieldsEntry{Manager: manager, Operation: metav1.ManagedFieldsOperationApply, APIVersion: "v1", FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(fields)})
			}
			live := secret(nil)
			live.SetManagedFields(in)
			entries, owned := Ownership(live, "helm")
			model := ownership.Build(entries)
			owners := comparedOwnersOfPath(model, ".data.a")
			got := make([]string, 0, len(owners))
			for _, o := range owners {
				got = append(got, o.Manager)
			}
			if !slices.Equal(got, c.owners) {
				t.Errorf("owners %v, want %v", got, c.owners)
			}
			if has := owned.Has(fieldpath.MakePathOrDie("data", "a")); has != c.helmOwned {
				t.Errorf("owned by helm = %v, want %v", has, c.helmOwned)
			}
			if _, broken := c.fields["broken"]; (len(model.Warnings) != 0) != broken {
				t.Errorf("warnings %v, want one only for the unreadable entry", model.Warnings)
			}
		})
	}
}
