package drift

import (
	"bytes"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/managedfields"
	"k8s.io/client-go/discovery"
	openapiclient "k8s.io/client-go/openapi"
	"k8s.io/client-go/openapi/cached"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"
	"sigs.k8s.io/structured-merge-diff/v7/typed"
)

// BuildTypeConverter returns a schema-backed converter covering built-ins + any
// CRD publishing an OpenAPI v3 schema. It downloads them, so reuse the result. With
// gvs, only the schemas of those group-versions are downloaded.
func BuildTypeConverter(disco discovery.DiscoveryInterface, gvs ...schema.GroupVersion) (managedfields.TypeConverter, error) {
	client := cached.NewClient(disco.OpenAPIV3())
	if len(gvs) > 0 {
		client = onlyGroupVersions{client, gvs}
	}
	return openapiclient.NewTypeConverter(client, false)
}

// onlyGroupVersions narrows an OpenAPI client to some group-versions; each
// group-version's document is self-contained.
type onlyGroupVersions struct {
	openapiclient.Client
	gvs []schema.GroupVersion
}

func (c onlyGroupVersions) Paths() (map[string]openapiclient.GroupVersion, error) {
	all, err := c.Client.Paths()
	if err != nil {
		return nil, err
	}
	kept := map[string]openapiclient.GroupVersion{}
	for _, gv := range c.gvs {
		key := "apis/" + gv.String()
		if gv.Group == "" {
			key = "api/" + gv.Version
		}
		if p, ok := all[key]; ok {
			kept[key] = p
		}
	}
	return kept, nil
}

func getTypedValue(obj *unstructured.Unstructured, tc managedfields.TypeConverter) (*typed.TypedValue, bool, error) {
	if tc != nil {
		tv, err := tc.ObjectToTyped(obj, typed.AllowDuplicates)
		if err == nil {
			return tv, true, nil
		}
		if !isNoCorrespondingType(err) {
			return nil, false, err
		}
	}
	dv, err := typed.DeducedParseableType.FromUnstructured(obj.UnstructuredContent(), typed.AllowDuplicates)
	return dv, false, err
}

// isNoCorrespondingType detects apimachinery's "no schema for this GVK" error. The
// concrete type + predicate are unexported, so substring match is the only stable
// detection — isolated here so a message change is a one-line fix + one test.
func isNoCorrespondingType(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no corresponding type for")
}

// Diff frames Added/Modified/Removed as "what applying desired would do to live",
// then suppresses server-defaulting false-positives by intersecting ONLY Removed
// with managerOwned (Added/Modified are author-authored — intersecting Modified
// would hide real conflicts). schemaUsed is false if either side fell back to the
// deduced type; a nil tc means that there is no schema at all. live=lhs, desired=rhs.
func Diff(desired, live *unstructured.Unstructured, tc managedfields.TypeConverter, managerOwned *fieldpath.Set) (*typed.Comparison, bool, error) {
	lt, ls, err := getTypedValue(live, tc)
	if err != nil {
		return nil, false, fmt.Errorf("typing live object: %w", err)
	}
	dt, ds, err := getTypedValue(desired, tc)
	if err != nil {
		return nil, false, fmt.Errorf("typing desired manifest: %w", err)
	}
	cmp, err := lt.Compare(dt)
	if err != nil {
		return nil, false, fmt.Errorf("comparing live vs desired: %w", err)
	}
	if !cmp.IsSame() {
		cmp.Removed = cmp.Removed.Intersection(managerOwned) // suppress defaulting noise
	}
	return cmp, ls && ds, nil
}

// ManagerOwnedSet is the union of fields manager owns on the MAIN resource (no
// subresources), reusing the decoder's nil-safe FieldsV1 access; tolerant skip-on-error.
func ManagerOwnedSet(entries []metav1.ManagedFieldsEntry, manager string) *fieldpath.Set {
	owned := &fieldpath.Set{}
	for _, mf := range entries {
		if mf.Manager != manager || mf.Subresource != "" {
			continue
		}
		owned = owned.Union(fieldSet(mf))
	}
	return owned
}

// fieldSet decodes the fields of one entry; one it cannot read is empty.
func fieldSet(mf metav1.ManagedFieldsEntry) *fieldpath.Set {
	if mf.FieldsV1 == nil {
		return &fieldpath.Set{}
	}
	s := &fieldpath.Set{}
	if err := s.FromJSON(bytes.NewReader(mf.FieldsV1.GetRawBytes())); err != nil {
		return &fieldpath.Set{}
	}
	return s
}

// CollectChanged renders each changed leaf via fieldpath.Path.String() — identical
// to the ownership decoder, so the strings key into ownership.Model.
func CollectChanged(cmp *typed.Comparison) (added, modified, removed []string) {
	emit := func(s *fieldpath.Set) []string {
		var out []string
		s.Leaves().Iterate(func(p fieldpath.Path) { out = append(out, p.String()) })
		return out
	}
	return emit(cmp.Added), emit(cmp.Modified), emit(cmp.Removed)
}

const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// Scrub removes server-managed churn before diffing. The scrub list MUST contain
// ONLY server-managed fields (managerOwned is built from pre-scrub managedFields).
func Scrub(obj *unstructured.Unstructured, includeStatus bool) *unstructured.Unstructured {
	c := obj.DeepCopy()
	// An annotations map left empty would diff as a removed .metadata.annotations.
	if ann := c.GetAnnotations(); len(ann) == 1 {
		if _, ok := ann[lastAppliedAnnotation]; ok {
			unstructured.RemoveNestedField(c.Object, "metadata", "annotations")
		}
	}
	for _, p := range [][]string{
		{"metadata", "managedFields"}, {"metadata", "creationTimestamp"},
		{"metadata", "resourceVersion"}, {"metadata", "uid"},
		{"metadata", "generation"}, {"metadata", "selfLink"},
		{"metadata", "annotations", lastAppliedAnnotation},
	} {
		unstructured.RemoveNestedField(c.Object, p...)
	}
	if !includeStatus {
		unstructured.RemoveNestedField(c.Object, "status")
	}
	return c
}
