package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	"k8s.io/cli-runtime/pkg/resource"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"
	"sigs.k8s.io/structured-merge-diff/v7/typed"

	"github.com/alexremn/kubectl-fieldlord/pkg/kube"
	"github.com/alexremn/kubectl-fieldlord/pkg/predict"
)

// fakeManifest pairs each live object with a desired copy asking for 9 replicas,
// as kube.ResolveManifest does for the objects it finds, and returns err.
func fakeManifest(err error, lives ...*unstructured.Unstructured) resolveManifestFunc {
	return func(resource.RESTClientGetter, string, []byte) ([]kube.ManifestObject, []error, error) {
		out := make([]kube.ManifestObject, 0, len(lives))
		for i, info := range fakeInfos(lives...) {
			desired := lives[i].DeepCopy()
			desired.SetManagedFields(nil)
			_ = unstructured.SetNestedField(desired.Object, int64(9), "spec", "replicas")
			out = append(out, kube.ManifestObject{Desired: desired, Live: info})
		}
		return out, nil, err
	}
}

// withMissing makes o's manifest name one more object, which is not in the cluster.
func withMissing(o *cmdOptions, allow bool) *cmdOptions {
	found := o.resolveManifest
	o.allowMissing = allow
	o.resolveManifest = func(g resource.RESTClientGetter, ns string, data []byte) ([]kube.ManifestObject, []error, error) {
		objs, _, err := found(g, ns, data)
		return objs, []error{errors.New(`Deployment/new in default: deployments.apps "new" not found`)}, err
	}
	return o
}

func wholeManifest(t *testing.T, output string, err error, lives ...*unstructured.Unstructured) *cmdOptions {
	t.Helper()
	return &cmdOptions{
		g:            &globalOptions{output: output, noColor: true, skipVersionCheck: true},
		fromManifest: true, resolveManifest: fakeManifest(err, lives...),
		diff: cannedDiff(t, replicasLive(3), replicasNine, true),
	}
}

func inNamespace(ns string, u *unstructured.Unstructured) *unstructured.Unstructured {
	u.SetNamespace(ns)
	return u
}

func envelopeNames(t *testing.T, out string) []string {
	t.Helper()
	var envs []struct {
		Resource struct{ Name string } `json:"resource"`
	}
	if err := json.Unmarshal([]byte(out), &envs); err != nil {
		t.Fatalf("want a JSON array of envelopes: %v\n%s", err, out)
	}
	names := make([]string, 0, len(envs))
	for _, e := range envs {
		names = append(names, e.Resource.Name)
	}
	return names
}

func TestRunDriftManifest_WholeManifestChecksEveryObject(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	o := wholeManifest(t, "json", nil, deployWithReplicas("a", "helm", 3), deployWithReplicas("b", "hpa", 3))
	if err := runDriftManifest(o, nil, "helm", false, streams); !isFindingsExit(err) {
		t.Fatalf("a conflict on one object must exit 2, got %v", err)
	}
	if got := envelopeNames(t, out.String()); strings.Join(got, ",") != "a,b" {
		t.Errorf("checked %v, want [a b]", got)
	}
}

func TestRunDriftManifest_WholeManifestWithOneObjectIsStillAnArray(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	o := wholeManifest(t, "json", nil, deployWithReplicas("a", "helm", 3))
	if err := runDriftManifest(o, nil, "helm", false, streams); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := envelopeNames(t, out.String()); len(got) != 1 {
		t.Errorf("checked %v, want one", got)
	}
}

// An object that is not in the cluster was not compared: exit 1, never 0 or 2.
func TestRunDriftManifest_WholeManifestShowsFoundObjectsAndFailsForMissing(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	o := wholeManifest(t, "table", errors.New(`deployments.apps "gone" not found`), deployWithReplicas("b", "hpa", 3))
	err := runDriftManifest(o, nil, "helm", false, streams)
	if err == nil || isFindingsExit(err) || !strings.Contains(err.Error(), "gone") {
		t.Fatalf("want an exit-1 error naming the missing object, got %v", err)
	}
	if !strings.Contains(out.String(), "Deployment/b") || !strings.Contains(out.String(), ".spec.replicas") {
		t.Errorf("found object must still be shown:\n%s", out.String())
	}
}

func TestRunDriftManifest_WholeManifestPrintsNothingWhenNothingWasChecked(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	if err := runDriftManifest(wholeManifest(t, "json", errors.New("not found")), nil, "helm", false, streams); err == nil {
		t.Fatal("want an error")
	}
	if out.Len() != 0 {
		t.Errorf("stdout must stay empty, not read as an all-clear: %q", out.String())
	}
}

func TestRunDriftManifest_WholeManifestContinuesAfterADiffError(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	o := wholeManifest(t, "json", nil, deployWithReplicas("a", "hpa", 3), deployWithReplicas("b", "hpa", 3))
	ok := o.diff
	o.diff = func(d, l *unstructured.Unstructured, s *fieldpath.Set) (*typed.Comparison, bool, error) {
		if l.GetName() == "a" {
			return nil, false, errors.New("boom")
		}
		return ok(d, l, s)
	}
	err := runDriftManifest(o, nil, "helm", false, streams)
	if err == nil || isFindingsExit(err) || !strings.Contains(err.Error(), "Deployment/a in default") {
		t.Fatalf("want an exit-1 error naming the failed object, got %v", err)
	}
	if got := envelopeNames(t, out.String()); strings.Join(got, ",") != "b" {
		t.Errorf("checked %v, want [b]", got)
	}
}

func TestRunDriftManifest_WholeManifestNamesTheObjectInWarnings(t *testing.T) {
	streams, _, _, errOut := genericiooptions.NewTestIOStreams()
	o := wholeManifest(t, "json", nil, deployWithReplicas("a", "hpa", 3), deployWithReplicas("b", "hpa", 3))
	_ = runDriftManifest(o, nil, "hlem", false, streams)
	for _, want := range []string{"Deployment/a in default", "Deployment/b in default"} {
		if !strings.Contains(errOut.String(), "warning: "+want) {
			t.Errorf("want a warning about %s:\n%s", want, errOut.String())
		}
	}
}

func TestRunDriftManifest_WholeManifestWarnsOnceAboutTheMissingBaseline(t *testing.T) {
	streams, _, _, errOut := genericiooptions.NewTestIOStreams()
	o := wholeManifest(t, "table", nil, deployWithReplicas("a", "hpa", 3), deployWithReplicas("b", "hpa", 3), deployWithReplicas("c", "hpa", 3))
	ok := o.diff
	o.diff = func(d, l *unstructured.Unstructured, s *fieldpath.Set) (*typed.Comparison, bool, error) {
		if l.GetName() == "a" { // the warning must not depend on the first object
			return nil, false, errors.New("boom")
		}
		return ok(d, l, s)
	}
	_ = runDriftManifest(o, nil, "", false, streams)
	if n := strings.Count(errOut.String(), "without --expect-manager"); n != 1 {
		t.Errorf("printed the same warning %d times, want 1:\n%s", n, errOut.String())
	}
}

func TestRunPredict_WholeManifestProbesEveryObject(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	o := wholeManifest(t, "json", nil, deploy("a", helmAppliesReplicas()), deploy("b", helmAppliesReplicas()), deploy("c", helmAppliesReplicas()))
	var sent []string
	o.predict = func(_ context.Context, info *resource.Info, data []byte, _ string) ([]predict.ConflictPath, error) {
		var d unstructured.Unstructured
		if err := json.Unmarshal(data, &d.Object); err != nil {
			t.Fatalf("sent invalid JSON: %v", err)
		}
		sent = append(sent, d.GetName())
		switch info.Name {
		case "a":
			return nil, errors.New("webhook refused")
		case "b":
			return []predict.ConflictPath{{Field: ".spec.replicas", Manager: "hpa"}}, nil
		}
		return nil, nil
	}
	err := runPredict(o, nil, "helm", streams)
	if err == nil || isFindingsExit(err) || !strings.Contains(err.Error(), "Deployment/a in default") {
		t.Fatalf("an object that could not be predicted must exit 1 and be named, got %v", err)
	}
	if strings.Join(sent, ",") != "a,b,c" {
		t.Errorf("sent %v, want each object's own document", sent)
	}
	if got := envelopeNames(t, out.String()); strings.Join(got, ",") != "b,c" {
		t.Errorf("reported %v, want [b c]", got)
	}
}

func TestRunPredict_WholeManifestExitsTwoOnAnyConflict(t *testing.T) {
	streams, _, _, _ := genericiooptions.NewTestIOStreams()
	o := wholeManifest(t, "table", nil, deploy("a", helmAppliesReplicas()), deploy("b", helmAppliesReplicas()))
	o.predict = func(_ context.Context, info *resource.Info, _ []byte, _ string) ([]predict.ConflictPath, error) {
		if info.Name == "a" {
			return []predict.ConflictPath{{Field: ".spec.replicas", Manager: "hpa"}}, nil
		}
		return nil, nil
	}
	if err := runPredict(o, nil, "helm", streams); !isFindingsExit(err) {
		t.Errorf("want exit 2, got %v", err)
	}
}

// runWholeManifest runs drift -f and predict on the options build returns; both
// report a conflict on objects owned by hpa.
func runWholeManifest(t *testing.T, build func() *cmdOptions, check func(t *testing.T, err error, out, errOut string)) {
	t.Helper()
	for name, run := range map[string]func(*cmdOptions, genericiooptions.IOStreams) error{
		"drift": func(o *cmdOptions, s genericiooptions.IOStreams) error {
			return runDriftManifest(o, nil, "helm", false, s)
		},
		"predict": func(o *cmdOptions, s genericiooptions.IOStreams) error { return runPredict(o, nil, "helm", s) },
	} {
		t.Run(name, func(t *testing.T) {
			streams, _, out, errOut := genericiooptions.NewTestIOStreams()
			o := build()
			o.predict = func(_ context.Context, info *resource.Info, _ []byte, _ string) ([]predict.ConflictPath, error) {
				if info.Object.(*unstructured.Unstructured).GetManagedFields()[0].Manager == "hpa" {
					return []predict.ConflictPath{{Field: ".spec.replicas", Manager: "hpa"}}, nil
				}
				return nil, nil
			}
			err := run(o, streams)
			check(t, err, out.String(), errOut.String())
		})
	}
}

func TestMissingObjectFailsByDefault(t *testing.T) {
	runWholeManifest(t, func() *cmdOptions {
		return withMissing(wholeManifest(t, "json", nil, deployWithReplicas("a", "helm", 3)), false)
	}, func(t *testing.T, err error, _, _ string) {
		if err == nil || isFindingsExit(err) || !strings.Contains(err.Error(), "Deployment/new") {
			t.Errorf("want an exit-1 error naming the missing object, got %v", err)
		}
	})
}

func TestAllowMissing_WarnsAndTheOthersSetTheExitCode(t *testing.T) {
	for owner, conflict := range map[string]bool{"helm": false, "hpa": true} {
		t.Run(owner, func(t *testing.T) {
			runWholeManifest(t, func() *cmdOptions {
				return withMissing(wholeManifest(t, "json", nil, deployWithReplicas("a", owner, 3)), true)
			}, func(t *testing.T, err error, out, errOut string) {
				if isFindingsExit(err) != conflict || (!conflict && err != nil) {
					t.Errorf("conflict = %v, got error %v", conflict, err)
				}
				if !strings.Contains(errOut, "warning: Deployment/new in default") || !strings.Contains(errOut, "not checked") {
					t.Errorf("the missing object must be reported:\n%s", errOut)
				}
				if got := envelopeNames(t, out); strings.Join(got, ",") != "a" {
					t.Errorf("reported %v, want only the checked object", got)
				}
			})
		})
	}
}

// Nothing found at all is more likely a wrong namespace or cluster.
func TestAllowMissing_FailsWhenNoObjectExists(t *testing.T) {
	runWholeManifest(t, func() *cmdOptions { return withMissing(wholeManifest(t, "json", nil), true) },
		func(t *testing.T, err error, out, _ string) {
			if err == nil || isFindingsExit(err) || !strings.Contains(err.Error(), "Deployment/new") || out != "" {
				t.Errorf("want an exit-1 error and no output, got %v and %q", err, out)
			}
		})
}

func TestAllowMissing_OtherErrorsStillFail(t *testing.T) {
	runWholeManifest(t, func() *cmdOptions {
		return withMissing(wholeManifest(t, "json", errors.New("forbidden"), deployWithReplicas("a", "hpa", 3)), true)
	}, func(t *testing.T, err error, _, _ string) {
		if err == nil || isFindingsExit(err) || !strings.Contains(err.Error(), "forbidden") {
			t.Errorf("want an exit-1 error, got %v", err)
		}
	})
}

func TestAllNamespaces_TablesAndErrorsNameTheNamespace(t *testing.T) {
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	o := &cmdOptions{g: &globalOptions{output: "table", noColor: true, skipVersionCheck: true}, filter: kube.Filter{AllNamespaces: true},
		resolve: fakeResolve(inNamespace("prod", deploy("api", driftMF())), inNamespace("dev", deploy("api", nil)))}
	err := runDrift(o, "helm", streams)
	if err == nil || !strings.Contains(err.Error(), "Deployment/api in dev") {
		t.Errorf("error must name the namespace: %v", err)
	}
	_ = runExplain(o, streams)
	if n := strings.Count(out.String(), "# Deployment/api in prod"); n != 2 {
		t.Errorf("drift and explain headings must name the namespace:\n%s", out.String())
	}
}

// How many objects match a filter depends on the cluster; the JSON shape must not.
func TestFilteredJSONIsAlwaysAnArray(t *testing.T) {
	for name, f := range map[string]kube.Filter{"-l": {LabelSelector: "app=api"}, "-A": {AllNamespaces: true}} {
		t.Run(name, func(t *testing.T) {
			o := &cmdOptions{g: &globalOptions{output: "json", skipVersionCheck: true}, filter: f,
				resolve: fakeResolve(deploy("api", helmAppliesReplicas())), typeConverter: deducedConverter}
			streams, _, out, _ := genericiooptions.NewTestIOStreams()
			if err := runDrift(o, "helm", streams); err != nil {
				t.Fatal(err)
			}
			envelopeNames(t, out.String())
			streams, _, out, _ = genericiooptions.NewTestIOStreams()
			if err := runExplain(o, streams); err != nil {
				t.Fatal(err)
			}
			envelopeNames(t, out.String())
		})
	}
}

// A mistyped selector must not look like a clean result.
func TestNothingMatchedIsReported(t *testing.T) {
	o := &cmdOptions{g: &globalOptions{output: "table", skipVersionCheck: true}, resolve: fakeResolve()}
	for name, run := range map[string]func(genericiooptions.IOStreams) error{
		"drift":   func(s genericiooptions.IOStreams) error { return runDrift(o, "helm", s) },
		"explain": func(s genericiooptions.IOStreams) error { return runExplain(o, s) },
	} {
		t.Run(name, func(t *testing.T) {
			streams, _, _, errOut := genericiooptions.NewTestIOStreams()
			if err := run(streams); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(errOut.String(), "no resources matched") {
				t.Errorf("stderr = %q, want a no-resources-matched warning", errOut.String())
			}
		})
	}
}

// drift is a CI gate: a filter that selects nothing must not pass it.
func TestRunDrift_FilterMatchingNothingIsAnError(t *testing.T) {
	for name, f := range map[string]kube.Filter{"-l": {LabelSelector: "app=typo"}, "-A": {AllNamespaces: true}} {
		t.Run(name, func(t *testing.T) {
			streams, _, out, _ := genericiooptions.NewTestIOStreams()
			o := &cmdOptions{g: &globalOptions{output: "json", skipVersionCheck: true}, filter: f, resolve: fakeResolve()}
			err := runDrift(o, "helm", streams)
			if err == nil || isFindingsExit(err) || !strings.Contains(err.Error(), "no resources matched") {
				t.Errorf("want an exit-1 error, got %v", err)
			}
			if out.Len() != 0 {
				t.Errorf("stdout must stay empty: %q", out.String())
			}
		})
	}
}

func TestFilenameCannotBeCombinedWithFilters(t *testing.T) {
	for _, f := range [][]string{{"-l", "app=x"}, {"-A"}} {
		err := executeArgs(t, append([]string{"drift", "-f", "x.yaml"}, f...)...)
		if err == nil || !strings.Contains(err.Error(), "filename") {
			t.Errorf("drift -f with %v: want a flag error, got %v", f, err)
		}
	}
}

func TestManifestCommandsTakeAtMostOneResource(t *testing.T) {
	for _, args := range [][]string{
		{"drift", "deploy/a", "deploy/b", "-f", "x.yaml"},
		{"predict", "deploy/a", "deploy/b", "-f", "x.yaml", "--as-manager", "helm"},
	} {
		if err := executeArgs(t, args...); err == nil || !strings.Contains(err.Error(), "at most one resource") {
			t.Errorf("%v: got %v", args, err)
		}
	}
}
