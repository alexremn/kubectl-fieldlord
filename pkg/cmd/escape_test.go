package cmd

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	"k8s.io/cli-runtime/pkg/resource"

	"github.com/alexremn/kubectl-fieldlord/pkg/kube"
)

func TestPrintError_NoTextCanPassForAnotherError(t *testing.T) {
	streams, _, _, errOut := genericiooptions.NewTestIOStreams()
	PrintError(streams.ErrOut, errors.Join(errors.New("a\x1b[2K\nError: forged"), errors.Join(errors.New("b"))))
	if got, want := errOut.String(), "Error: a\\u001b[2K\n  Error: forged\nError: b\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestAllowMissing_EscapesTheNameInTheWarning(t *testing.T) {
	obj := deployWithReplicas("api", "helm", 9)
	o := &cmdOptions{g: &globalOptions{output: "table", noColor: true, skipVersionCheck: true}, fromManifest: true, allowMissing: true}
	o.resolveManifest = func(resource.RESTClientGetter, string, []byte) ([]kube.ManifestObject, []error, error) {
		return []kube.ManifestObject{{Desired: obj, Live: &resource.Info{Object: obj, Name: "api"}}}, []error{errors.New("Role/a\x1b[2K: not found")}, nil
	}
	o.diff = cannedDiff(t, replicasLive(9), replicasNine, true)
	streams, _, _, errOut := genericiooptions.NewTestIOStreams()
	if err := runDriftManifest(o, nil, "helm", false, streams); err != nil {
		t.Fatal(err)
	}
	if got := errOut.String(); strings.Contains(got, "\x1b") || !strings.Contains(got, `Role/a\u001b[2K: not found`) {
		t.Errorf("got %q, want the name escaped", got)
	}
}

func TestNamedResource_MismatchErrorCannotForgeALine(t *testing.T) {
	live := deploy("api\nwarning: forged", nil)
	o := &cmdOptions{g: &globalOptions{output: "table", skipVersionCheck: true}, resolve: fakeResolve(live), diff: noDiff}
	streams, _, _, _ := genericiooptions.NewTestIOStreams()
	err := runDriftManifest(o, []byte("metadata: {name: other}"), "helm", false, streams)
	if err == nil || strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), `api\u000awarning`) {
		t.Errorf("got %v, want one line with the name escaped", err)
	}
}

func TestProbe_EscapesTheServerVersion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"major":"1","minor":"17","gitVersion":"v1.17.0\u001b[2K"}`))
	}))
	defer srv.Close()
	cacheDir := t.TempDir()
	flags := genericclioptions.NewConfigFlags(false)
	flags.APIServer, flags.CacheDir = &srv.URL, &cacheDir
	streams, _, _, errOut := genericiooptions.NewTestIOStreams()
	server, _ := probe(&cmdOptions{g: &globalOptions{}, configFlags: flags}, streams)
	if got := server + errOut.String(); strings.Contains(got, "\x1b") || strings.Count(got, `v1.17.0\u001b[2K`) != 2 {
		t.Errorf("got %q, want the version escaped in the result and the warning", got)
	}
}
