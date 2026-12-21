package cmd

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	"k8s.io/cli-runtime/pkg/resource"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"
	"sigs.k8s.io/structured-merge-diff/v7/typed"
	"sigs.k8s.io/yaml"

	"github.com/alexremn/kubectl-fieldlord/pkg/predict"
)

var replicasNine = map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "spec": map[string]any{"replicas": int64(9)}}

func replicasLive(n int64) map[string]any {
	return map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "spec": map[string]any{"replicas": n}}
}

func noDiff(*unstructured.Unstructured, *unstructured.Unstructured, *fieldpath.Set) (*typed.Comparison, bool, error) {
	panic("diff must not run")
}

func TestRunDriftManifest_RejectsSeveralDocuments(t *testing.T) {
	streams, _, _, _ := genericiooptions.NewTestIOStreams()
	o := &cmdOptions{g: &globalOptions{output: "table", skipVersionCheck: true}, resolve: fakeResolve(deployWithReplicas("api", "hpa", 3)), diff: noDiff}
	data := []byte("kind: Deployment\nmetadata:\n  name: api\n---\nkind: Service\nmetadata:\n  name: api\n")
	if err := runDriftManifest(o, data, "helm", false, streams); err == nil || !strings.Contains(err.Error(), "more than one object") {
		t.Errorf("want a more-than-one-object error, got %v", err)
	}
}

func TestRunDriftManifest_SkipsEmptyDocuments(t *testing.T) {
	streams, _, _, _ := genericiooptions.NewTestIOStreams()
	o := &cmdOptions{g: &globalOptions{output: "table", noColor: true, skipVersionCheck: true}, resolve: fakeResolve(deployWithReplicas("api", "hpa", 3))}
	o.diff = cannedDiff(t, replicasLive(3), replicasNine, true)
	data := []byte("---\n# rendered by a tool\n---\nspec:\n  replicas: 9\n")
	if err := runDriftManifest(o, data, "helm", false, streams); !isFindingsExit(err) {
		t.Errorf("empty documents must be skipped and the conflict found; got %v", err)
	}
}

func TestRunDriftManifest_RejectsAManifestForAnotherObject(t *testing.T) {
	for name, data := range map[string]string{
		"kind":      "kind: ServiceAccount\nmetadata:\n  name: api\n",
		"name":      "kind: Deployment\nmetadata:\n  name: web\n",
		"namespace": "kind: Deployment\nmetadata:\n  name: api\n  namespace: prod\n",
	} {
		t.Run(name, func(t *testing.T) {
			streams, _, _, _ := genericiooptions.NewTestIOStreams()
			o := &cmdOptions{g: &globalOptions{output: "table", skipVersionCheck: true}, resolve: fakeResolve(deployWithReplicas("api", "hpa", 3)), diff: noDiff}
			err := runDriftManifest(o, []byte(data), "helm", false, streams)
			if err == nil || !strings.Contains(err.Error(), "Deployment/api") {
				t.Errorf("want an error naming the live object, got %v", err)
			}
		})
	}
}

func TestRunDriftManifest_CleanJSONHasEmptyFindingsArray(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	o := &cmdOptions{g: &globalOptions{output: "json", skipVersionCheck: true}, resolve: fakeResolve(deployWithReplicas("api", "helm", 3))}
	o.diff = cannedDiff(t, replicasLive(3), replicasLive(3), true)
	if err := runDriftManifest(o, []byte("spec:\n  replicas: 3\n"), "helm", false, streams); err != nil {
		t.Fatalf("clean: %v", err)
	}
	var env map[string]json.RawMessage
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, out.String())
	}
	if got := string(env["findings"]); got != "[]" {
		t.Errorf("findings = %s, want []", got)
	}
}

func TestRunDriftManifest_WarnsWhenRemovedFieldsAreNotChecked(t *testing.T) {
	for expect, want := range map[string]string{
		"":     "--expect-manager",
		"hlem": `"hlem" owns no fields`,
	} {
		t.Run(want, func(t *testing.T) {
			streams, _, out, errOut := genericiooptions.NewTestIOStreams()
			o := &cmdOptions{g: &globalOptions{output: "json", skipVersionCheck: true}, resolve: fakeResolve(deployWithReplicas("api", "helm", 3))}
			o.diff = cannedDiff(t, replicasLive(3), replicasLive(3), true)
			_ = runDriftManifest(o, []byte("spec:\n  replicas: 3\n"), expect, false, streams)
			var env struct {
				Warnings []string `json:"warnings"`
			}
			_ = json.Unmarshal(out.Bytes(), &env)
			if !strings.Contains(errOut.String(), want) || !strings.Contains(strings.Join(env.Warnings, "\n"), want) {
				t.Errorf("want a warning containing %q on stderr and in JSON\nstderr: %s\nout: %s", want, errOut.String(), out.String())
			}
		})
	}
}

func recordingPredict(got *[]byte, called *bool) predictFunc {
	return func(_ context.Context, _ *resource.Info, data []byte, _ string) ([]predict.ConflictPath, error) {
		*got, *called = data, true
		return nil, nil
	}
}

func TestRunPredict_RejectsSeveralDocuments(t *testing.T) {
	streams, _, _, _ := genericiooptions.NewTestIOStreams()
	var sent []byte
	called := false
	o := &cmdOptions{g: &globalOptions{output: "table", skipVersionCheck: true}, resolve: fakeResolve(deploy("api", nil)), predict: recordingPredict(&sent, &called)}
	data := []byte("kind: Deployment\nmetadata:\n  name: api\n---\nkind: Deployment\nmetadata:\n  name: web\n")
	if err := runPredict(o, data, "helm", streams); err == nil || !strings.Contains(err.Error(), "more than one object") {
		t.Errorf("want a more-than-one-object error, got %v", err)
	}
	if called {
		t.Error("the dry-run must not be sent")
	}
}

func TestRunPredict_SendsOnlyTheObjectDocument(t *testing.T) {
	streams, _, _, _ := genericiooptions.NewTestIOStreams()
	var sent []byte
	called := false
	o := &cmdOptions{g: &globalOptions{output: "table", skipVersionCheck: true}, resolve: fakeResolve(deploy("api", nil)), predict: recordingPredict(&sent, &called)}
	if err := runPredict(o, []byte("---\n# header\n---\nkind: Deployment\nmetadata:\n  name: api\n"), "helm", streams); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var obj map[string]any
	if err := yaml.Unmarshal(sent, &obj); err != nil || obj["kind"] != "Deployment" {
		t.Errorf("sent %q, want the Deployment document (err %v)", sent, err)
	}
}

func TestRunPredict_RejectsAManifestForAnotherObject(t *testing.T) {
	streams, _, _, _ := genericiooptions.NewTestIOStreams()
	var sent []byte
	called := false
	o := &cmdOptions{g: &globalOptions{output: "table", skipVersionCheck: true}, resolve: fakeResolve(deploy("api", nil)), predict: recordingPredict(&sent, &called)}
	if err := runPredict(o, []byte("kind: ConfigMap\nmetadata:\n  name: api\n"), "helm", streams); err == nil || !strings.Contains(err.Error(), "Deployment/api") {
		t.Errorf("want an error naming the live object, got %v", err)
	}
	if called {
		t.Error("the dry-run must not be sent")
	}
}

func TestRunPredict_JSONIncludesWarnings(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	o := &cmdOptions{g: &globalOptions{output: "json", skipVersionCheck: true}, resolve: fakeResolve(deploy("api", replicasMF("hpa"))), predict: fakePredict(nil, nil)}
	if err := runPredict(o, []byte("{}"), "ghost", streams); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	var env struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if len(env.Warnings) == 0 || !strings.Contains(env.Warnings[0], "ghost") {
		t.Errorf("warnings = %v, want the as-manager warning", env.Warnings)
	}
}

func TestRunDriftManifest_ReportsOwnershipWarnings(t *testing.T) {
	streams, _, _, errOut := genericiooptions.NewTestIOStreams()
	o := &cmdOptions{g: &globalOptions{output: "table", noColor: true, skipVersionCheck: true}, resolve: fakeResolve(deploy("api", nil))}
	o.diff = cannedDiff(t, replicasLive(3), replicasNine, true)
	_ = runDriftManifest(o, []byte("spec:\n  replicas: 9\n"), "helm", false, streams)
	if !strings.Contains(errOut.String(), "no managedFields") {
		t.Errorf("want the missing-managedFields warning, got:\n%s", errOut.String())
	}
}

func TestRunDriftManifest_RejectsAnotherAPIGroup(t *testing.T) {
	streams, _, _, _ := genericiooptions.NewTestIOStreams()
	o := &cmdOptions{g: &globalOptions{output: "table", skipVersionCheck: true}, resolve: fakeResolve(deployWithReplicas("api", "hpa", 3)), diff: noDiff}
	data := []byte("apiVersion: example.com/v1\nkind: Deployment\nmetadata:\n  name: api\n")
	if err := runDriftManifest(o, data, "helm", false, streams); err == nil || !strings.Contains(err.Error(), "example.com") {
		t.Errorf("want an API group mismatch error, got %v", err)
	}
}
