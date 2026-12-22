package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	"k8s.io/cli-runtime/pkg/resource"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"

	"github.com/alexremn/kubectl-fieldlord/pkg/drift"
	"github.com/alexremn/kubectl-fieldlord/pkg/predict"
)

func TestDriftManifest_FailsWhenTheOwnerOfAChangeCannotBeKnown(t *testing.T) {
	entry := func(apiVersion, fields string) []metav1.ManagedFieldsEntry {
		return []metav1.ManagedFieldsEntry{{Manager: "other", Operation: metav1.ManagedFieldsOperationUpdate, APIVersion: apiVersion, FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(fields)}}
	}
	const paused = `{"f:spec":{"f:paused":{}}}`
	for name, c := range map[string]struct {
		entries []metav1.ManagedFieldsEntry
		expect  string
		ignore  drift.Ignore
		live    int64  // the manifest has 9
		wantErr string // "" = exit 0
	}{
		"no managedFields":         {expect: "helm", live: 3, wantErr: "no managedFields"},
		"written in other version": {entries: entry("apps/v1beta1", paused), expect: "helm", live: 3, wantErr: "apps/v1beta1"},
		"unreadable entry":         {entries: entry("apps/v1", `{"f:spec":5}`), expect: "helm", live: 3, wantErr: "decoding FieldsV1"},
		"ignored path":             {expect: "helm", ignore: drift.Ignore{Paths: []string{".spec.replicas"}}, live: 3},
		"no change":                {expect: "helm", live: 9},
		"no expected manager":      {live: 3},
		// Nobody wrote the field: it is a server default, so there is no conflict.
		"server default": {entries: entry("apps/v1", paused), expect: "helm", live: 3},
		"owned through status only": {entries: []metav1.ManagedFieldsEntry{
			{Manager: "controller", APIVersion: "apps/v1", Subresource: "status", FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(`{"f:spec":{"f:replicas":{}}}`)},
			{Manager: "other", APIVersion: "apps/v1beta1", FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(paused)},
		}, expect: "helm", live: 3},
		// Status is not compared, so its version does not matter.
		"status in other version": {entries: append(entry("apps/v1", paused), metav1.ManagedFieldsEntry{Manager: "controller", APIVersion: "apps/v1beta1", Subresource: "status"}), expect: "helm", live: 3},
	} {
		t.Run(name, func(t *testing.T) {
			live := deploy("api", c.entries)
			live.SetAPIVersion("apps/v1")
			o := &cmdOptions{g: &globalOptions{output: "json", skipVersionCheck: true}, resolve: fakeResolve(live), ignore: c.ignore}
			o.diff = cannedDiff(t, replicasLive(c.live), replicasNine, true)
			streams, _, out, _ := genericiooptions.NewTestIOStreams()
			err := runDriftManifest(o, []byte("spec: {replicas: 9}"), c.expect, false, streams)
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("got %v, want exit 0", err)
				}
				return
			}
			if err == nil || isFindingsExit(err) || !strings.Contains(err.Error(), c.wantErr) || !strings.Contains(err.Error(), ".spec.replicas") {
				t.Errorf("got %v, want an error naming the field and %q", err, c.wantErr)
			}
			var env struct {
				Findings []drift.Finding `json:"findings"`
				Warnings []string        `json:"warnings"`
			}
			if err := json.Unmarshal(out.Bytes(), &env); err != nil {
				t.Fatal(err)
			}
			if len(env.Findings) != 1 || !strings.Contains(strings.Join(env.Warnings, "\n"), "cannot tell who owns .spec.replicas") {
				t.Errorf("JSON must have the finding and say that its owner is unknown, got %s", out)
			}
		})
	}
}

func TestNamedResource_RejectsAManifestInAnotherVersion(t *testing.T) {
	live := deploy("api", nil)
	live.SetAPIVersion("apps/v1")
	o := &cmdOptions{g: &globalOptions{output: "table", skipVersionCheck: true}, resolve: fakeResolve(live), diff: noDiff}
	streams, _, _, _ := genericiooptions.NewTestIOStreams()
	err := runDriftManifest(o, []byte("apiVersion: apps/v1beta1\nkind: Deployment\n"), "helm", false, streams)
	if err == nil || !strings.Contains(err.Error(), "apps/v1beta1") || !strings.Contains(err.Error(), "leave out the resource") {
		t.Errorf("got %v, want both versions and what to do", err)
	}
}

func TestSingleDocument_KeepsLargeIntegers(t *testing.T) {
	_, obj, err := singleDocument([]byte("spec: {id: 9007199254740993}"))
	if err != nil {
		t.Fatal(err)
	}
	if id, _, err := unstructured.NestedInt64(obj, "spec", "id"); err != nil || id != 9007199254740993 {
		t.Errorf("id = %d (%v), want 9007199254740993", id, err)
	}
}

func TestDrift_EmptyFilenameIsAnError(t *testing.T) {
	streams, _, _, _ := genericiooptions.NewTestIOStreams()
	root := NewRootCmd(streams)
	root.SetArgs([]string{"drift", "deploy/api", "-f", ""})
	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "-f is empty") {
		t.Errorf("got %v, want an error: plain drift answers another question", err)
	}
}

func TestDriftManifest_HeadingDoesNotClaimAnInferredManager(t *testing.T) {
	o := &cmdOptions{g: &globalOptions{output: "table", noColor: true, skipVersionCheck: true}, resolve: fakeResolve(deployWithReplicas("api", "helm", 3))}
	o.diff = cannedDiff(t, replicasLive(3), replicasNine, true)
	streams, _, out, _ := genericiooptions.NewTestIOStreams()
	if err := runDriftManifest(o, []byte("spec: {replicas: 9}"), "", false, streams); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "inferred") {
		t.Errorf("drift -f never infers a manager:\n%s", out)
	}
}

func TestPredict_WarnsWhenStringDataCanHideAConflict(t *testing.T) {
	const asString, asData = `"stringData":{"a":"x"}`, `"data":{"a":"eA=="}`
	for _, c := range []struct {
		body, owner string // owner of .stringData.a in the cluster
		want        bool
	}{{asString, "", true}, {asData, "", false}, {asData, "other", true}, {asData, "helm", false}} {
		body, want := c.body, c.want
		live := object("Secret", "s", nil)
		if c.owner != "" {
			live.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: c.owner, Operation: metav1.ManagedFieldsOperationApply, APIVersion: "v1", FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(`{"f:stringData":{"f:a":{}}}`)}})
		}
		o := &cmdOptions{g: &globalOptions{output: "json", skipVersionCheck: true}, resolve: fakeResolve(live)}
		o.predict = func(context.Context, *resource.Info, []byte, string) ([]predict.ConflictPath, error) { return nil, nil }
		streams, _, out, errOut := genericiooptions.NewTestIOStreams()
		if err := runPredict(o, []byte(`{"apiVersion":"v1","kind":"Secret",`+body+`}`), "helm", streams); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "stringData") != want || strings.Contains(errOut.String(), "stringData") != want {
			t.Errorf("%s owner %q: warned on stdout and stderr = %v, want %v\n%s%s", body, c.owner, !want, want, out, errOut)
		}
	}
}

// A comparison without the schema can miss conflicts, so only a server that has no
// schemas at all gets one.
func TestDriftManifest_SchemaDownload(t *testing.T) {
	for name, c := range map[string]struct {
		status  int // of the schema index
		wantErr bool
		fetched []string
	}{
		"only the compared group-version": {status: http.StatusOK, fetched: []string{"/openapi/v3", "/openapi/v3/apis/apps/v1"}},
		"server without OpenAPI v3":       {status: http.StatusNotFound, fetched: []string{"/openapi/v3"}},
		"failed download":                 {status: http.StatusForbidden, wantErr: true, fetched: []string{"/openapi/v3"}},
	} {
		t.Run(name, func(t *testing.T) {
			var fetched []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fetched = append(fetched, r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path != "/openapi/v3" {
					_, _ = w.Write([]byte(`{"openapi":"3.0.0","info":{"title":"t","version":"1"},"paths":{},"components":{"schemas":{}}}`))
					return
				}
				w.WriteHeader(c.status)
				_, _ = w.Write([]byte(`{"paths":{"apis/apps/v1":{"serverRelativeURL":"/openapi/v3/apis/apps/v1"},"api/v1":{"serverRelativeURL":"/openapi/v3/api/v1"}}}`))
			}))
			defer srv.Close()
			cacheDir := t.TempDir()
			flags := genericclioptions.NewConfigFlags(false)
			flags.APIServer, flags.CacheDir = &srv.URL, &cacheDir
			diff := realDriftDiff(&cmdOptions{configFlags: flags})
			live, desired := deployWithReplicas("api", "helm", 3), deployWithReplicas("api", "helm", 9)
			_, schemaUsed, err := diff(desired, live, &fieldpath.Set{})
			if (err != nil) != c.wantErr || schemaUsed {
				t.Errorf("schemaUsed %v, err %v; want no schema and error=%v", schemaUsed, err, c.wantErr)
			}
			if !slices.Equal(fetched, c.fetched) {
				t.Errorf("fetched %v, want %v", fetched, c.fetched)
			}
		})
	}
}

// An unset variable in a pipeline must not turn the check off.
func TestDrift_RefusesAnEmptyExpectManager(t *testing.T) {
	for _, args := range [][]string{{"deploy/api"}, {"deploy/api", "-f", "-"}, {"-f", "-"}} {
		streams, _, _, _ := genericiooptions.NewTestIOStreams()
		root := NewRootCmd(streams)
		root.SetArgs(append(append([]string{"drift"}, args...), "--expect-manager", "", "--server", "http://127.0.0.1:1"))
		if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "--expect-manager is empty") {
			t.Errorf("%v: got %v, want an error about the empty flag", args, err)
		}
	}
}

func TestDriftManifest_NamesAnOwnerThroughStatusOnly(t *testing.T) {
	live := deploy("api", []metav1.ManagedFieldsEntry{
		{Manager: "ctl", APIVersion: "apps/v1", Subresource: "status", FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(`{"f:spec":{"f:replicas":{}}}`)},
	})
	live.SetAPIVersion("apps/v1")
	o := &cmdOptions{g: &globalOptions{output: "table", skipVersionCheck: true}, resolve: fakeResolve(live)}
	o.diff = cannedDiff(t, replicasLive(3), replicasNine, true)
	streams, _, _, errOut := genericiooptions.NewTestIOStreams()
	if err := runDriftManifest(o, []byte("spec:\n  replicas: 9\n"), "helm", false, streams); err != nil {
		t.Fatalf("status owners are not compared, got %v", err)
	}
	if want := `.spec.replicas ("ctl" through status)`; !strings.Contains(errOut.String(), want) {
		t.Errorf("want a warning with %s, got %s", want, errOut)
	}
}
