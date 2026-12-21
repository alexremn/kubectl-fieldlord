package kube

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/cli-runtime/pkg/genericclioptions"
)

// Only the apiserver can say that an object does not exist. A bare 404, e.g.
// from a proxy, says nothing about the object.
func TestResolveManifest_OnlyTheAPIServersNotFoundIsMissing(t *testing.T) {
	const cms = "/api/v1/namespaces/default/configmaps/"
	bodies := map[string]string{
		"/api":        `{"kind":"APIVersions","versions":["v1"]}`,
		"/apis":       `{"kind":"APIGroupList","apiVersion":"v1","groups":[]}`,
		"/api/v1":     `{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"configmaps","namespaced":true,"kind":"ConfigMap","verbs":["get"]}]}`,
		cms + "found": `{"kind":"ConfigMap","apiVersion":"v1","metadata":{"name":"found","namespace":"default","uid":"live"}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if b, ok := bodies[r.URL.Path]; ok {
			fmt.Fprint(w, b)
			return
		}
		if r.URL.Path != cms+"gone" {
			http.NotFound(w, r) // plain text
			return
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404,"message":"configmaps \"gone\" not found","details":{"name":"gone","kind":"configmaps"}}`)
	}))
	defer srv.Close()
	flags := genericclioptions.NewConfigFlags(false)
	cache, noConfig := t.TempDir(), "/dev/null"
	flags.APIServer, flags.CacheDir, flags.KubeConfig = &srv.URL, &cache, &noConfig

	var manifest strings.Builder
	for _, name := range []string{"found", "gone", "proxied"} {
		fmt.Fprintf(&manifest, "---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: %s\n", name)
	}
	found, missing, err := ResolveManifest(flags, "default", []byte(manifest.String()))

	if len(found) != 1 || found[0].Desired.GetUID() != "" || found[0].Live.Name != "found" {
		t.Errorf("found = %+v, want the found ConfigMap with its desired state", found)
	}
	if len(missing) != 1 || !strings.Contains(missing[0].Error(), "ConfigMap/gone in default") {
		t.Errorf("missing = %v, want only gone", missing)
	}
	if err == nil || !strings.Contains(err.Error(), "ConfigMap/proxied in default") {
		t.Errorf("err = %v, want the bare 404 for proxied", err)
	}
}
