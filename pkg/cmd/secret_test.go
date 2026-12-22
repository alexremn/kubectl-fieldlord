package cmd

import (
	"context"
	"errors"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/managedfields"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	"k8s.io/cli-runtime/pkg/resource"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"
	"sigs.k8s.io/structured-merge-diff/v7/typed"

	"github.com/alexremn/kubectl-fieldlord/pkg/drift"
	"github.com/alexremn/kubectl-fieldlord/pkg/predict"
)

func object(kind, name string, fields map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": kind, "metadata": map[string]any{"name": name}}}
	for k, v := range fields {
		u.Object[k] = v
	}
	return u
}

// Schema errors quote the offending value, e.g. for an unquoted number in stringData.
func TestTypeErrorsHideSecretValues(t *testing.T) {
	typeErr := errors.New("errors:\n  .stringData.pin: expected string, got &value.valueUnstructured{Value:987654321}\n  .data.b: expected string, got &value.valueUnstructured{Value:987654321}")
	for _, kind := range []string{"Secret", "ConfigMap"} {
		o := &cmdOptions{g: &globalOptions{output: "table", skipVersionCheck: true}, resolve: fakeResolve(object(kind, "s", nil))}
		o.diff = func(_, _ *unstructured.Unstructured, _ *fieldpath.Set) (*typed.Comparison, bool, error) {
			return nil, false, typeErr
		}
		o.predict = func(context.Context, *resource.Info, []byte, string) ([]predict.ConflictPath, error) {
			return nil, typeErr
		}
		streams, _, _, _ := genericiooptions.NewTestIOStreams()
		for command, err := range map[string]error{
			"drift -f": runDriftManifest(o, []byte(`{"kind":"`+kind+`"}`), "helm", false, streams),
			"predict":  runPredict(o, []byte(`{"kind":"`+kind+`"}`), "helm", streams),
		} {
			if err == nil || !strings.Contains(err.Error(), ".stringData.pin: expected string") {
				t.Fatalf("%s %s: error must still name the field, got %v", command, kind, err)
			}
			if leaked := strings.Contains(err.Error(), "987654321"); leaked != (kind != "Secret") {
				t.Errorf("%s %s: value in error = %v: %v", command, kind, leaked, err)
			}
		}
	}
}

// runShowValues diffs desired against live and returns the output in one format.
func runShowValues(t *testing.T, output string, show bool, live, desired *unstructured.Unstructured) string {
	t.Helper()
	o := &cmdOptions{g: &globalOptions{output: output, noColor: true, skipVersionCheck: true}, resolve: fakeResolve(live), showValues: show}
	tc := managedfields.NewDeducedTypeConverter()
	o.diff = func(d, l *unstructured.Unstructured, owned *fieldpath.Set) (*typed.Comparison, bool, error) {
		return drift.Diff(d, l, tc, owned)
	}
	data, err := desired.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	streams, _, out, errOut := genericiooptions.NewTestIOStreams()
	if err := runDriftManifest(o, data, "", false, streams); err != nil {
		t.Fatal(err)
	}
	return out.String() + errOut.String()
}

func TestDriftManifest_ValuesAreOptInAndNeverFromASecret(t *testing.T) {
	const liveValue, desiredValue = "bGl2ZQ==", "ZGVzaXJlZA=="
	for _, kind := range []string{"Secret", "ConfigMap"} {
		live := object(kind, "s", map[string]any{"data": map[string]any{"k": liveValue}})
		desired := object(kind, "s", map[string]any{"data": map[string]any{"k": desiredValue}, "stringData": map[string]any{"n": desiredValue}})
		for _, output := range []string{"table", "json", "yaml"} {
			for _, show := range []bool{false, true} {
				got := runShowValues(t, output, show, live, desired)
				if !strings.Contains(got, ".data.k") {
					t.Fatalf("%s %s: finding missing:\n%s", kind, output, got)
				}
				want := show && kind != "Secret"
				for _, v := range []string{liveValue, desiredValue} {
					if strings.Contains(got, v) != want {
						t.Errorf("%s %s --show-values=%v: value %s shown=%v, want %v:\n%s", kind, output, show, v, !want, want, got)
					}
				}
				if hidden := strings.Contains(strings.ToLower(got), "hidden"); hidden != (show && kind == "Secret") {
					t.Errorf("%s %s --show-values=%v: hidden marker=%v:\n%s", kind, output, show, hidden, got)
				}
			}
		}
	}
}

func TestDrift_ShowValuesNeedsManifest(t *testing.T) {
	streams, _, _, _ := genericiooptions.NewTestIOStreams()
	root := NewRootCmd(streams)
	root.SetArgs([]string{"drift", "deploy/api", "--show-values"})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "--show-values needs -f") {
		t.Errorf("got %v, want an error: ownership alone has no desired value to show", err)
	}
}

func TestWarningsEscapeFieldNames(t *testing.T) {
	live := object("Thing", "s", map[string]any{"spec": map[string]any{"a\x1b[2K": "x"}})
	live.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "helm", Operation: metav1.ManagedFieldsOperationApply, APIVersion: "v1", FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(`{"f:spec":{"f:b":{}}}`)}})
	desired := object("Thing", "s", map[string]any{"spec": map[string]any{"a\x1b[2K": "y"}})
	o := &cmdOptions{g: &globalOptions{output: "table", noColor: true, skipVersionCheck: true}, resolve: fakeResolve(live)}
	o.diff = cannedDiff(t, live.Object, desired.Object, true)
	data, err := desired.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	streams, _, _, errOut := genericiooptions.NewTestIOStreams()
	if err := runDriftManifest(o, data, "helm", false, streams); err != nil {
		t.Fatal(err)
	}
	if got := errOut.String(); !strings.Contains(got, `.spec.a\u001b[2K has no owner`) || strings.Contains(got, "\x1b") {
		t.Errorf("stderr %q, want the field name escaped", got)
	}
}
