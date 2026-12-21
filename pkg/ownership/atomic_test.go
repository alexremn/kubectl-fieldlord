package ownership

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/structured-merge-diff/v7/typed"
)

const podSchema = `types:
- name: pod
  map:
    fields:
    - name: selector
      type:
        map:
          elementType: {scalar: string}
          elementRelationship: atomic
    - name: labels
      type:
        map:
          elementType: {scalar: string}
    - name: values
      type: {namedType: untyped}
    - name: containers
      type:
        list:
          elementType: {namedType: container}
          elementRelationship: associative
          keys: [name]
- name: container
  map:
    fields:
    - name: name
      type: {scalar: string}
    - name: args
      type:
        list:
          elementType: {scalar: string}
          elementRelationship: atomic
- name: untyped
  scalar: untyped
  list: {elementType: {namedType: untyped}, elementRelationship: atomic}
  map: {elementType: {namedType: untyped}, elementRelationship: separable}
`

func TestMarkAtomic_FollowsSchema(t *testing.T) {
	parser, err := typed.NewParser(podSchema)
	if err != nil {
		t.Fatal(err)
	}
	m := Build([]metav1.ManagedFieldsEntry{entry(`{"f:selector":{},"f:labels":{"f:app":{}},"f:unknown":{},"f:values":{"f:x":{}},` +
		`"f:containers":{"k:{\"name\":\"app\"}":{"f:args":{},"f:name":{}}}}`)})
	root := parser.Type("pod")
	m.MarkAtomic(root.Schema, root.TypeRef)

	want := map[string]bool{
		".selector":                    true,
		`.containers[name="app"].args`: true,
		`.containers[name="app"].name`: false,
		".labels.app":                  false,
		".unknown":                     false, // not in the schema
		".values.x":                    false, // untyped: the schema does not say
	}
	if len(m.Paths) != len(want) {
		t.Fatalf("paths = %+v, want %d", m.Paths, len(want))
	}
	for _, p := range m.Paths {
		if w, ok := want[p.Path]; !ok || p.Atomic != w {
			t.Errorf("%s: atomic = %v, want %v (known path: %v)", p.Path, p.Atomic, w, ok)
		}
	}
}
