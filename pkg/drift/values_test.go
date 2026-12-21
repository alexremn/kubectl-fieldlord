package drift

import (
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"
	"sigs.k8s.io/structured-merge-diff/v7/typed"
	"sigs.k8s.io/structured-merge-diff/v7/value"
)

func set(paths ...fieldpath.Path) *fieldpath.Set { return fieldpath.NewSet(paths...) }

func path(parts ...any) fieldpath.Path { return fieldpath.MakePathOrDie(parts...) }

func TestAddValues_ReadsBothSidesByPath(t *testing.T) {
	port := func(p int64, proto, name string) map[string]any {
		m := map[string]any{"port": p, "name": name}
		if proto != "" {
			m["protocol"] = proto
		}
		return m
	}
	portPath := func(proto string) fieldpath.Path {
		return path("ports", fieldpath.KeyByFields("port", 53, "protocol", proto), "name")
	}
	desired := &unstructured.Unstructured{Object: map[string]any{
		"kind":     "Thing",
		"replicas": float64(3), // sigs.k8s.io/yaml decodes numbers as float64
		"zero":     int64(0),
		"null":     nil,
		// Deep enough for sibling paths to share memory while the set is walked.
		"deep": map[string]any{"a": map[string]any{"b": map[string]any{"c": "c-new", "d": "d-new", "e": "e-new"}}},
		// The first port relies on the schema's default protocol, TCP.
		"ports": []any{port(53, "", "tcp-new"), port(53, "UDP", "udp-new")},
		"args":  []any{"a", "b"},
		"added": map[string]any{},
		"env":   []any{map[string]any{"name": "X", "value": "1"}, map[string]any{"name": "X", "value": "2"}},
	}}
	live := &unstructured.Unstructured{Object: map[string]any{
		"kind":     "Thing",
		"replicas": int64(5),
		"zero":     int64(1),
		"null":     "x",
		"deep":     map[string]any{"a": map[string]any{"b": map[string]any{"c": "c-old", "d": "d-old", "e": "e-old"}}},
		"ports":    []any{port(53, "UDP", "udp-old"), port(53, "TCP", "tcp-old")},
		"args":     []any{"a"},
		"gone":     []any{"keep", "x"},
		"env":      []any{map[string]any{"name": "X", "value": "1"}},
	}}
	envPath := path("env", fieldpath.KeyByFields("name", "X"))
	cmp := &typed.Comparison{
		Added:    set(path("added")),
		Modified: set(path("replicas"), path("zero"), path("null"), path("deep", "a", "b", "c"), path("deep", "a", "b", "d"), path("deep", "a", "b", "e"), portPath("TCP"), portPath("UDP"), path("args"), envPath),
		Removed:  set(path("gone", value.NewValueInterface("x"))),
	}
	want := map[string]Finding{
		".added":                 {Change: ChangeAdded, Desired: map[string]any{}},
		".replicas":              {Change: ChangeModified, Desired: float64(3), Live: int64(5)},
		".zero":                  {Change: ChangeModified, Desired: int64(0), Live: int64(1)},
		".null":                  {Change: ChangeModified, Desired: jsonNull, Live: "x"},
		".deep.a.b.c":            {Change: ChangeModified, Desired: "c-new", Live: "c-old"},
		".deep.a.b.d":            {Change: ChangeModified, Desired: "d-new", Live: "d-old"},
		".deep.a.b.e":            {Change: ChangeModified, Desired: "e-new", Live: "e-old"},
		portPath("TCP").String(): {Change: ChangeModified, Desired: "tcp-new", Live: "tcp-old"},
		portPath("UDP").String(): {Change: ChangeModified, Desired: "udp-new", Live: "udp-old"},
		".args":                  {Change: ChangeModified, Desired: []any{"a", "b"}, Live: []any{"a"}},
		envPath.String():         {Change: ChangeModified, Desired: desired.Object["env"], Live: map[string]any{"name": "X", "value": "1"}},
		`.gone[="x"]`:            {Change: ChangeRemoved, Live: "x"},
	}
	findings := make([]Finding, 0, len(want))
	for p, f := range want {
		findings = append(findings, Finding{Path: p, Change: f.Change})
	}

	if unread := AddValues(findings, cmp, desired, live); len(unread) != 0 {
		t.Errorf("unread %v, want none", unread)
	}
	for _, f := range findings {
		w := want[f.Path]
		if !reflect.DeepEqual(f.Desired, w.Desired) || !reflect.DeepEqual(f.Live, w.Live) || f.ValuesHidden {
			t.Errorf("%s: desired %#v live %#v, want %#v and %#v", f.Path, f.Desired, f.Live, w.Desired, w.Live)
		}
	}
}

func TestAddValues_ReportsPathsItCannotRead(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{"kind": "Thing", "a": "x", "m": map[string]any{"a.b": "one", "a": map[string]any{"b": "two"}}}}
	// .m.a.b is two different fields that print the same.
	cmp := &typed.Comparison{Added: set(), Removed: set(), Modified: set(path("a", "b"), path("m", "a.b"), path("m", "a", "b"))}
	findings := []Finding{{Path: ".a.b", Change: ChangeModified}, {Path: ".unknown", Change: ChangeAdded}, {Path: ".m.a.b", Change: ChangeModified}}
	unread := AddValues(findings, cmp, obj, obj)
	if !reflect.DeepEqual(unread, []string{".a.b", ".unknown", ".m.a.b"}) || findings[0].Desired != nil || findings[1].Desired != nil || findings[2].Desired != nil {
		t.Errorf("unread %v, findings %+v", unread, findings)
	}
}

func TestAddValues_HidesEverythingInASecret(t *testing.T) {
	secret := &unstructured.Unstructured{Object: map[string]any{"kind": "Secret", "data": map[string]any{"k": "cw=="},
		"metadata": map[string]any{"annotations": map[string]any{"copy-of-manifest": "cw=="}}}}
	cmp := &typed.Comparison{Added: set(), Removed: set(), Modified: set(path("data", "k"), path("metadata", "annotations", "copy-of-manifest"))}
	findings := []Finding{{Path: ".data.k", Change: ChangeModified}, {Path: ".metadata.annotations.copy-of-manifest", Change: ChangeModified}}
	// The manifest may leave out its kind; the live object always has one.
	desired := secret.DeepCopy()
	delete(desired.Object, "kind")
	AddValues(findings, cmp, desired, secret)
	for _, f := range findings {
		if !f.ValuesHidden || f.Desired != nil || f.Live != nil {
			t.Errorf("%s: %+v, want values hidden", f.Path, f)
		}
	}
}
