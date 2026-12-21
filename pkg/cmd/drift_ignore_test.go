package cmd

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/cli-runtime/pkg/genericiooptions"

	"github.com/alexremn/kubectl-fieldlord/pkg/drift"
)

// autoscaled is applied by helm; an HPA then wrote replicas through scale.
func autoscaled() *unstructured.Unstructured {
	d := deploy("api", []metav1.ManagedFieldsEntry{
		{Manager: "helm", Operation: metav1.ManagedFieldsOperationApply, APIVersion: "apps/v1",
			FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(`{"f:spec":{"f:template":{}}}`)},
		{Manager: "kube-controller-manager", Operation: metav1.ManagedFieldsOperationUpdate, APIVersion: "apps/v1", Subresource: "scale",
			FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(`{"f:spec":{"f:replicas":{}}}`)},
	})
	_ = unstructured.SetNestedField(d.Object, int64(5), "spec", "replicas")
	return d
}

func TestRunDrift_ScaleWriteExitsTwoUnlessIgnored(t *testing.T) {
	for name, c := range map[string]struct {
		ignore  drift.Ignore
		wantTwo bool
	}{
		"default":        {drift.Ignore{}, true},
		"ignore manager": {drift.Ignore{Managers: []string{"kube-controller-manager"}}, false},
		"ignore path":    {drift.Ignore{Paths: []string{".spec.replicas"}}, false},
		"other manager":  {drift.Ignore{Managers: []string{"keda-operator"}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			streams, _, out, _ := genericiooptions.NewTestIOStreams()
			g := &globalOptions{output: "table", noColor: true, skipVersionCheck: true}
			native := &cmdOptions{g: g, ignore: c.ignore, resolve: fakeResolve(autoscaled())}
			if err := runDrift(native, "helm", streams); isFindingsExit(err) != c.wantTwo {
				t.Errorf("drift: got %v, want exit 2: %v", err, c.wantTwo)
			}
			if c.wantTwo && !strings.Contains(out.String(), "Update (scale)") {
				t.Errorf("table must say the write went through scale:\n%s", out.String())
			}

			manifest := &cmdOptions{g: g, ignore: c.ignore, resolve: fakeResolve(autoscaled())}
			manifest.diff = cannedDiff(t,
				map[string]any{"spec": map[string]any{"replicas": int64(5)}},
				map[string]any{"spec": map[string]any{"replicas": int64(2)}}, true)
			if err := runDriftManifest(manifest, []byte(`{"spec":{"replicas":2}}`), "helm", false, streams); isFindingsExit(err) != c.wantTwo {
				t.Errorf("drift -f: got %v, want exit 2: %v", err, c.wantTwo)
			}
		})
	}
}

// Paths can hold commas, so the flag must not split its value.
func TestDriftCmd_IgnoreFlagsKeepCommasAndRepeat(t *testing.T) {
	streams, _, _, _ := genericiooptions.NewTestIOStreams()
	c := newDriftCmd(genericclioptions.NewConfigFlags(true), &globalOptions{output: "table"}, streams)
	const port = `.spec.ports[port=80,protocol="TCP"].nodePort`
	if err := c.ParseFlags([]string{"--ignore-path", port, "--ignore-path", ".spec.replicas", "--ignore-manager", "a", "--ignore-manager", "b"}); err != nil {
		t.Fatal(err)
	}
	paths, err := c.Flags().GetStringArray("ignore-path")
	if err != nil || len(paths) != 2 || paths[0] != port {
		t.Errorf("ignore-path = %q (err %v)", paths, err)
	}
	managers, err := c.Flags().GetStringArray("ignore-manager")
	if err != nil || len(managers) != 2 {
		t.Errorf("ignore-manager = %q (err %v)", managers, err)
	}
}
