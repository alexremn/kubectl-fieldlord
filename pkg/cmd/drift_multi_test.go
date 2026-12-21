package cmd

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	"k8s.io/cli-runtime/pkg/resource"
)

func helmAppliesReplicas() []metav1.ManagedFieldsEntry {
	return []metav1.ManagedFieldsEntry{{Manager: "helm", Operation: metav1.ManagedFieldsOperationApply, APIVersion: "apps/v1",
		FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(`{"f:spec":{"f:replicas":{}}}`)}}
}

// partialResolve mimics kube.Resolve with ContinueOnError: the objects it found
// plus the error for the ones it did not.
func partialResolve(err error, us ...*unstructured.Unstructured) resolveFunc {
	return func(resource.RESTClientGetter, string, []string) ([]*resource.Info, error) {
		return fakeInfos(us...), err
	}
}

func isFindingsExit(err error) bool {
	var ee *ExitError
	return errors.As(err, &ee) && ee.Code == 2
}

func TestRunDrift_CleanJSONHasEmptyFindingsArray(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	o := &cmdOptions{g: &globalOptions{output: "json", skipVersionCheck: true}, resolve: fakeResolve(deploy("api", helmAppliesReplicas()))}
	if err := runDrift(o, "helm", streams); err != nil {
		t.Fatalf("clean object: %v", err)
	}
	var env map[string]json.RawMessage
	if err := json.Unmarshal(out.Bytes(), &env); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, out.String())
	}
	if got := string(env["findings"]); got != "[]" {
		t.Errorf("findings = %s, want []", got)
	}
}

func TestRunDrift_SeveralObjectsGiveOneJSONArray(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	o := &cmdOptions{g: &globalOptions{output: "json", skipVersionCheck: true}, resolve: fakeResolve(deploy("a", driftMF()), deploy("b", driftMF()))}
	if err := runDrift(o, "helm", streams); !isFindingsExit(err) {
		t.Fatalf("want exit 2, got %v", err)
	}
	var envs []map[string]any
	if err := json.Unmarshal(out.Bytes(), &envs); err != nil || len(envs) != 2 {
		t.Fatalf("want a JSON array of 2 envelopes (err %v):\n%s", err, out.String())
	}
}

func TestRunDrift_EmptyListJSONIsEmptyArray(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	o := &cmdOptions{g: &globalOptions{output: "json", skipVersionCheck: true}, resolve: fakeResolve()}
	if err := runDrift(o, "helm", streams); err != nil {
		t.Fatalf("empty list: %v", err)
	}
	if got := strings.TrimSpace(out.String()); got != "[]" {
		t.Errorf("output = %q, want []", got)
	}
}

func TestRunDrift_ChecksEveryObjectWhenOneFails(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	noApply := deploy("a", replicasMF("hpa")) // no Apply manager: primary cannot be inferred
	o := &cmdOptions{g: &globalOptions{output: "table", noColor: true, skipVersionCheck: true}, resolve: fakeResolve(noApply, deploy("b", driftMF()))}
	err := runDrift(o, "", streams)
	if err == nil || isFindingsExit(err) {
		t.Fatalf("want an error (exit 1), got %v", err)
	}
	if !strings.Contains(err.Error(), "Deployment/a") {
		t.Errorf("error should name the failing object: %v", err)
	}
	if !strings.Contains(out.String(), "Deployment/b") || !strings.Contains(out.String(), ".spec.replicas") {
		t.Errorf("the second object must still be checked:\n%s", out.String())
	}
}

func TestRunDrift_RendersFoundObjectsWhenSomeAreMissing(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	notFound := errors.New(`deployments.apps "gone" not found`)
	o := &cmdOptions{g: &globalOptions{output: "table", noColor: true, skipVersionCheck: true}, resolve: partialResolve(notFound, deploy("b", driftMF()))}
	err := runDrift(o, "helm", streams)
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("want the not-found error, got %v", err)
	}
	if !strings.Contains(out.String(), "Deployment/b") {
		t.Errorf("found object must still be checked:\n%s", out.String())
	}
}

func TestRunDrift_TableShowsDecodeWarnings(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	mf := append(helmAppliesReplicas(), metav1.ManagedFieldsEntry{Manager: "weird", Operation: metav1.ManagedFieldsOperationUpdate,
		APIVersion: "apps/v1", FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(`{"z:bogus":{}}`)})
	o := &cmdOptions{g: &globalOptions{output: "table", noColor: true, skipVersionCheck: true}, resolve: fakeResolve(deploy("api", mf))}
	if err := runDrift(o, "helm", streams); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(out.String(), `warning: manager "weird"`) {
		t.Errorf("table must show decode warnings:\n%s", out.String())
	}
}

func TestRunDrift_NoManagedFieldsIsAnErrorNotAllClear(t *testing.T) {
	streams, _, _, _ := genericiooptions.NewTestIOStreams()
	o := &cmdOptions{g: &globalOptions{output: "table", noColor: true, skipVersionCheck: true}, resolve: fakeResolve(deploy("api", nil))}
	err := runDrift(o, "helm", streams)
	if err == nil || isFindingsExit(err) || !strings.Contains(err.Error(), "managedFields") {
		t.Fatalf("want an exit-1 error about missing managedFields, got %v", err)
	}
}

func TestRunExplain_EmptyListJSONIsEmptyArray(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	o := &cmdOptions{g: &globalOptions{output: "json", skipVersionCheck: true}, resolve: fakeResolve()}
	if err := runExplain(o, streams); err != nil {
		t.Fatalf("empty list: %v", err)
	}
	if got := strings.TrimSpace(out.String()); got != "[]" {
		t.Errorf("output = %q, want []", got)
	}
}

func TestRunExplain_RendersFoundObjectsWhenSomeAreMissing(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	notFound := errors.New(`deployments.apps "gone" not found`)
	o := &cmdOptions{g: &globalOptions{output: "json", skipVersionCheck: true}, resolve: partialResolve(notFound, deploy("b", replicasMF("hpa"))), typeConverter: deducedConverter}
	err := runExplain(o, streams)
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("want the not-found error, got %v", err)
	}
	if !strings.Contains(out.String(), `"name": "b"`) {
		t.Errorf("found object must still be shown:\n%s", out.String())
	}
}

func TestRunDrift_SingleFailingObjectPrintsNoJSON(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	o := &cmdOptions{g: &globalOptions{output: "json", skipVersionCheck: true}, resolve: fakeResolve(deploy("api", nil))}
	if err := runDrift(o, "helm", streams); err == nil {
		t.Fatal("want an error")
	}
	if out.Len() != 0 {
		t.Errorf("stdout must stay empty, not read as an all-clear: %q", out.String())
	}
}

func TestRunDrift_SeveralObjectsStayAnArrayWhenOneFails(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	o := &cmdOptions{g: &globalOptions{output: "json", skipVersionCheck: true}, resolve: fakeResolve(deploy("a", nil), deploy("b", driftMF()))}
	_ = runDrift(o, "helm", streams)
	var envs []map[string]any
	if err := json.Unmarshal(out.Bytes(), &envs); err != nil || len(envs) != 1 {
		t.Errorf("want an array holding the one checked object (err %v):\n%s", err, out.String())
	}
}

func TestRunExplain_FoundObjectStaysInAnArrayWhenOthersAreMissing(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	o := &cmdOptions{g: &globalOptions{output: "json", skipVersionCheck: true}, resolve: partialResolve(errors.New("not found"), deploy("b", replicasMF("hpa"))), typeConverter: deducedConverter}
	_ = runExplain(o, streams)
	var envs []map[string]any
	if err := json.Unmarshal(out.Bytes(), &envs); err != nil || len(envs) != 1 {
		t.Errorf("want an array holding the found object (err %v):\n%s", err, out.String())
	}
}
