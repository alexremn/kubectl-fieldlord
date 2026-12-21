package cmd

import (
	"context"
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	"k8s.io/cli-runtime/pkg/resource"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"
	"sigs.k8s.io/structured-merge-diff/v7/typed"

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
