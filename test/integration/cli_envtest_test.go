//go:build integration

package integration

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	"k8s.io/client-go/dynamic"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/alexremn/kubectl-fieldlord/pkg/cmd"
	"github.com/alexremn/kubectl-fieldlord/pkg/drift"
	"github.com/alexremn/kubectl-fieldlord/pkg/ownership"
)

// TestCLI drives the real command tree end to end — kubeconfig loading,
// cli-runtime resolution, discovery, the OpenAPI v3 type converter, and the
// dynamic dry-run — i.e. the cluster glue unit tests replace with fakes.
func TestCLI(t *testing.T) {
	env := &envtest.Environment{}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("start envtest (set KUBEBUILDER_ASSETS): %v", err)
	}
	t.Cleanup(func() { _ = env.Stop() })

	user, err := env.AddUser(envtest.User{Name: "fieldlord", Groups: []string{"system:masters"}}, nil)
	if err != nil {
		t.Fatalf("add envtest user: %v", err)
	}
	kc, err := user.KubeConfig()
	if err != nil {
		t.Fatalf("user kubeconfig: %v", err)
	}
	dir := t.TempDir()
	kubeconfig := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(kubeconfig, kc, 0o600); err != nil {
		t.Fatal(err)
	}

	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatalf("dynamic client: %v", err)
	}
	depRI := dyn.Resource(deployGVR).Namespace("default")

	// helm applies replicas=2, then "scaler" force-applies replicas=5 and takes
	// .spec.replicas away from helm: the drift/clobber every command reports.
	applyDeploymentSSA(t.Context(), t, depRI, deploymentManifest("cli-api", "default", "nginx:1", 2), "helm")
	scale, err := json.Marshal(map[string]interface{}{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]interface{}{"name": "cli-api", "namespace": "default"},
		"spec":     map[string]interface{}{"replicas": 5},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := depRI.Patch(t.Context(), "cli-api", types.ApplyPatchType, scale, metav1.PatchOptions{
		FieldManager: "scaler", Force: ptr.To(true),
	}); err != nil {
		t.Fatalf("force-apply as scaler: %v", err)
	}

	// helm's own manifest: replicas=2 now conflicts with scaler.
	desired := writeManifest(t, dir, "desired.json", deploymentManifest("cli-api", "default", "nginx:1", 2))

	run := func(args ...string) (stdout, stderr string, code int) {
		streams, _, out, errOut := genericiooptions.NewTestIOStreams()
		root := cmd.NewRootCmd(streams)
		root.SetArgs(append(args, "--kubeconfig", kubeconfig, "--cache-dir", filepath.Join(dir, "cache"), "-n", "default"))
		err := root.Execute()
		if err != nil {
			cmd.PrintError(errOut, err)
		}
		return out.String(), errOut.String(), exitCode(err)
	}

	t.Run("explain_json", func(t *testing.T) {
		out, _, code := run("explain", "deploy/cli-api", "-o", "json")
		if code != 0 {
			t.Fatalf("exit %d, want 0\n%s", code, out)
		}
		var env struct {
			Command       string `json:"command"`
			ServerVersion string `json:"serverVersion"`
			SupportTier   string `json:"supportTier"`
			Resource      struct{ Kind, Name string }
			Findings      []ownership.OwnedPath `json:"findings"`
		}
		decode(t, out, &env)
		if env.Command != "explain" || env.Resource.Kind != "Deployment" || env.Resource.Name != "cli-api" {
			t.Errorf("envelope header = %q %s/%s", env.Command, env.Resource.Kind, env.Resource.Name)
		}
		if env.SupportTier != "full" || !strings.HasPrefix(env.ServerVersion, "v1.") {
			t.Errorf("probe = server %q tier %q, want v1.x/full", env.ServerVersion, env.SupportTier)
		}
		if got := ownerManagers(env.Findings, ".spec.replicas"); !slices.Equal(got, []string{"scaler"}) {
			t.Errorf(".spec.replicas owners = %v, want [scaler]", got)
		}
		if got := ownerManagers(env.Findings, `.spec.template.spec.containers[name="app"].image`); !slices.Equal(got, []string{"helm"}) {
			t.Errorf("image owners = %v, want [helm]", got)
		}
	})

	t.Run("explain_marks_atomic_from_schema", func(t *testing.T) {
		m := deploymentManifest("cli-atomic", "default", "nginx:1", 1)
		c := m["spec"].(map[string]interface{})["template"].(map[string]interface{})["spec"].(map[string]interface{})["containers"].([]interface{})[0].(map[string]interface{})
		c["args"] = []interface{}{"-v"}
		applyDeploymentSSA(t.Context(), t, depRI, m, "helm")
		// Two API groups, one of them core ("api/v1").
		out, stderr, code := run("explain", "deploy/cli-atomic", "namespace/default", "-o", "json")
		if code != 0 {
			t.Fatalf("exit %d, want 0\nstdout: %s\nstderr: %s", code, out, stderr)
		}
		var envs []struct {
			Findings []ownership.OwnedPath `json:"findings"`
			Warnings []string              `json:"warnings"`
		}
		decode(t, out, &envs)
		if len(envs) != 2 {
			t.Fatalf("got %d envelopes, want 2", len(envs))
		}
		for _, env := range envs {
			if len(env.Warnings) != 0 {
				t.Errorf("schema was not used: %v", env.Warnings)
			}
		}
		want := map[string]bool{
			`.spec.template.spec.containers[name="app"].args`:  true,
			`.spec.template.spec.containers[name="app"].image`: false,
			".spec.selector": true, // x-kubernetes-map-type: atomic
			".spec.replicas": false,
		}
		for _, p := range envs[0].Findings {
			if w, ok := want[p.Path]; ok {
				if p.Atomic != w {
					t.Errorf("%s: atomic = %v, want %v", p.Path, p.Atomic, w)
				}
				delete(want, p.Path)
			}
		}
		if len(want) != 0 {
			t.Errorf("paths not reported: %v", want)
		}
	})

	t.Run("drift_native_exit_two", func(t *testing.T) {
		out, _, code := run("drift", "deploy/cli-api", "--expect-manager", "helm", "-o", "json")
		if code != 2 {
			t.Fatalf("exit %d, want 2\n%s", code, out)
		}
		var env struct {
			Findings []drift.Finding `json:"findings"`
		}
		decode(t, out, &env)
		f := findDrift(env.Findings, ".spec.replicas")
		if f == nil || !f.Attributed || f.ActualOwner == nil || f.ActualOwner.Manager != "scaler" {
			t.Errorf(".spec.replicas finding = %+v, want attributed to scaler", f)
		}
	})

	t.Run("drift_manifest_conflict_exit_two", func(t *testing.T) {
		out, stderr, code := run("drift", "deploy/cli-api", "-f", desired, "--expect-manager", "helm", "-o", "json")
		if code != 2 {
			t.Fatalf("exit %d, want 2\nstdout: %s\nstderr: %s", code, out, stderr)
		}
		if strings.Contains(stderr, "no usable OpenAPI schema") {
			t.Errorf("built-in kind fell back to the deduced schema: %s", stderr)
		}
		var env struct {
			Findings []drift.Finding `json:"findings"`
		}
		decode(t, out, &env)
		f := findDrift(env.Findings, ".spec.replicas")
		if f == nil || f.Change != drift.ChangeModified || !f.Conflict || f.ActualOwner == nil || f.ActualOwner.Manager != "scaler" {
			t.Errorf(".spec.replicas finding = %+v, want modified conflict owned by scaler", f)
		}
	})

	t.Run("predict_conflict_exit_two", func(t *testing.T) {
		out, stderr, code := run("predict", "deploy/cli-api", "-f", desired, "--as-manager", "helm", "-o", "json")
		if code != 2 {
			t.Fatalf("exit %d, want 2\nstdout: %s\nstderr: %s", code, out, stderr)
		}
		var env struct {
			Findings []struct {
				Path         string           `json:"path"`
				CurrentOwner *ownership.Owner `json:"currentOwner"`
			} `json:"findings"`
		}
		decode(t, out, &env)
		if len(env.Findings) != 1 || env.Findings[0].Path != ".spec.replicas" ||
			env.Findings[0].CurrentOwner == nil || env.Findings[0].CurrentOwner.Manager != "scaler" {
			t.Errorf("findings = %+v, want only .spec.replicas owned by scaler", env.Findings)
		}
	})

	// The dry-run guarantee: a conflict-free predict must leave the object as is.
	t.Run("predict_clean_does_not_persist", func(t *testing.T) {
		before, err := depRI.Get(t.Context(), "cli-api", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		bump := writeManifest(t, dir, "bump.json", deploymentManifest("cli-api", "default", "nginx:2", 0))

		out, stderr, code := run("predict", "deploy/cli-api", "-f", bump, "--as-manager", "helm")
		if code != 0 {
			t.Fatalf("exit %d, want 0\nstdout: %s\nstderr: %s", code, out, stderr)
		}
		after, err := depRI.Get(t.Context(), "cli-api", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if after.GetResourceVersion() != before.GetResourceVersion() {
			t.Errorf("predict persisted a change: resourceVersion %s -> %s", before.GetResourceVersion(), after.GetResourceVersion())
		}
		if img := containerImage(t, after); img != "nginx:1" {
			t.Errorf("image = %q after predict, want unchanged nginx:1", img)
		}
	})

	// An autoscaler or `kubectl scale` writes replicas through the scale
	// subresource. "kubectl" covers an applier and a scaler of the same name.
	for _, c := range []struct{ applier, scaler string }{
		{"helm", "kube-controller-manager"},
		{"kubectl", "kubectl"},
	} {
		t.Run("scale_write_by_"+c.scaler, func(t *testing.T) {
			name := "cli-scaled-" + c.applier
			applyDeploymentSSA(t.Context(), t, depRI, deploymentManifest(name, "default", "nginx:1", 2), c.applier)
			if _, err := depRI.Patch(t.Context(), name, types.MergePatchType, []byte(`{"spec":{"replicas":5}}`),
				metav1.PatchOptions{FieldManager: c.scaler}, "scale"); err != nil {
				t.Fatalf("scale as %s: %v", c.scaler, err)
			}
			full := writeManifest(t, dir, name+".json", deploymentManifest(name, "default", "nginx:1", 2))
			noReplicas := writeManifest(t, dir, name+"-none.json", deploymentManifest(name, "default", "nginx:1", 0))
			target, fromFile := "deploy/"+name, []string{"-f", full, "--expect-manager", c.applier}

			for _, args := range [][]string{nil, fromFile} {
				out, stderr, code := run(append([]string{"drift", target, "-o", "json"}, args...)...)
				if code != 2 {
					t.Fatalf("drift %v: exit %d, want 2\nstdout: %s\nstderr: %s", args, code, out, stderr)
				}
				var env struct {
					Findings []drift.Finding `json:"findings"`
				}
				decode(t, out, &env)
				if len(env.Findings) != 1 || env.Findings[0].Path != ".spec.replicas" || env.Findings[0].ActualOwner == nil ||
					env.Findings[0].ActualOwner.Manager != c.scaler || env.Findings[0].ActualOwner.Subresource != "scale" {
					t.Errorf("drift %v: findings = %+v, want only .spec.replicas written by %s through scale", args, env.Findings, c.scaler)
				}
				if strings.Contains(stderr, "did not join") {
					t.Errorf("drift %v: scale owner was not attributed: %s", args, stderr)
				}
				for _, rule := range [][]string{{"--ignore-manager", c.scaler}, {"--ignore-path", ".spec.replicas"}} {
					out, stderr, code := run(slices.Concat([]string{"drift", target}, args, rule)...)
					if code != 0 {
						t.Errorf("drift %v %v: exit %d, want 0\nstdout: %s\nstderr: %s", args, rule, code, out, stderr)
					}
				}
			}
			// A manifest that leaves replicas to the autoscaler has nothing to report.
			if out, stderr, code := run("drift", target, "-f", noReplicas, "--expect-manager", c.applier); code != 0 {
				t.Errorf("manifest without replicas: exit %d, want 0\nstdout: %s\nstderr: %s", code, out, stderr)
			}
		})
	}

	t.Run("filters", func(t *testing.T) {
		coreRI := func(r string) dynamic.NamespaceableResourceInterface {
			return dyn.Resource(schema.GroupVersionResource{Version: "v1", Resource: r})
		}
		ns := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]interface{}{"name": "cli-other"}}}
		if _, err := coreRI("namespaces").Create(t.Context(), ns, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		for _, in := range []string{"default", "cli-other"} {
			m := deploymentManifest("cli-filtered", in, "nginx:1", 2)
			m["metadata"].(map[string]interface{})["labels"] = map[string]interface{}{"pick": "me"}
			applyDeploymentSSA(t.Context(), t, dyn.Resource(deployGVR).Namespace(in), m, "helm")
		}
		for _, c := range []struct {
			args  []string
			where []string
		}{
			{[]string{"-l", "pick=me"}, []string{"default"}},
			{[]string{"-l", "pick=me", "-A"}, []string{"cli-other", "default"}},
		} {
			for _, command := range []string{"explain", "drift"} {
				out, stderr, code := run(append([]string{command, "deploy", "-o", "json"}, c.args...)...)
				if code != 0 {
					t.Fatalf("%s %v: exit %d, want 0\nstdout: %s\nstderr: %s", command, c.args, code, out, stderr)
				}
				var envs []cliEnvelope
				decode(t, out, &envs)
				got := make([]string, 0, len(envs))
				for _, e := range envs {
					got = append(got, e.Resource.Namespace)
				}
				slices.Sort(got)
				if !slices.Equal(got, c.where) {
					t.Errorf("%s %v: namespaces %v, want %v", command, c.args, got, c.where)
				}
			}
		}
		if _, stderr, code := run("explain", "deploy", "-l", "pick=nobody"); code != 0 || !strings.Contains(stderr, "no resources matched") {
			t.Errorf("explain, no match: exit %d, stderr %q; want 0 and a warning", code, stderr)
		}
		if out, _, code := run("drift", "deploy", "-l", "pick=nobody", "-o", "json"); code != 1 || out != "" {
			t.Errorf("drift, no match: exit %d, stdout %q; want 1 and no output", code, out)
		}
		for _, args := range [][]string{{"deploy/cli-api", "-A"}, {"deploy/cli-api", "-l", "pick=me"}} {
			if out, _, code := run(append([]string{"drift"}, args...)...); code != 1 || out != "" {
				t.Errorf("drift %v: exit %d, stdout %q; a name with a filter must be an error", args, code, out)
			}
		}
	})

	// What `helm template` prints: several documents, no namespaces, comments, a
	// cluster-scoped object that names a namespace anyway, and a List.
	t.Run("whole_manifest", func(t *testing.T) {
		const chart = `---
# Source: chart/templates/empty.yaml
---
# Source: chart/templates/role.yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: cli-chart
  namespace: default
rules:
- apiGroups: [""]
  resources: ["pods"]
  verbs: ["get"]
---
apiVersion: v1
kind: List
items:
- apiVersion: v1
  kind: ConfigMap
  metadata:
    name: cli-chart
  data:
    key: helm
    other: helm
`
		role := `{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole","metadata":{"name":"cli-chart"},"rules":[{"apiGroups":[""],"resources":["pods"],"verbs":["get"]}]}`
		cm := func(data string) string {
			return `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"cli-chart"},"data":` + data + `}`
		}
		apply := func(ri dynamic.ResourceInterface, manager, body string) {
			t.Helper()
			if _, err := ri.Patch(t.Context(), "cli-chart", types.ApplyPatchType, []byte(body), metav1.PatchOptions{FieldManager: manager, Force: ptr.To(true)}); err != nil {
				t.Fatalf("apply as %s: %v", manager, err)
			}
		}
		cms := dyn.Resource(schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}).Namespace("default")
		apply(dyn.Resource(schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"}), "helm", role)
		apply(cms, "helm", cm(`{"key":"helm","other":"helm"}`))

		file := filepath.Join(dir, "chart.yaml")
		check := func(content string, wantCode int, wantKinds []string, conflictOn string, extra ...string) {
			t.Helper()
			if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"drift", "-f", file, "--expect-manager", "helm"}, {"predict", "-f", file, "--as-manager", "helm"}} {
				out, stderr, code := run(slices.Concat(args, []string{"-o", "json"}, extra)...)
				if code != wantCode {
					t.Fatalf("%s: exit %d, want %d\nstdout: %s\nstderr: %s", args[0], code, wantCode, out, stderr)
				}
				var envs []cliEnvelope
				decode(t, out, &envs)
				kinds := make([]string, 0, len(envs))
				for _, e := range envs {
					kinds = append(kinds, e.Resource.Kind)
					want := 0
					if e.Resource.Kind == conflictOn {
						want = 1
					}
					if len(e.Findings) != want || len(e.Warnings) != 0 {
						t.Errorf("%s %s: findings %v, want %d; warnings %v, want none", args[0], e.Resource.Kind, e.Findings, want, e.Warnings)
					}
				}
				if !slices.Equal(kinds, wantKinds) {
					t.Errorf("%s checked %v, want %v", args[0], kinds, wantKinds)
				}
			}
		}
		both := []string{"ClusterRole", "ConfigMap"}
		check(chart, 0, both, "")

		apply(cms, "editor", cm(`{"key":"changed"}`))
		check(chart, 2, both, "ConfigMap")

		// Not in the cluster, or of an unknown kind: exit 1, the rest still shown.
		check(chart+"---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cli-gone\n", 1, both, "ConfigMap")
		check(chart+"---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cli-gone\n", 2, both, "ConfigMap", "--allow-missing")
		check(chart+"---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n  namespace: cli-no-such-ns\n", 2, both, "ConfigMap", "--allow-missing")
		check("apiVersion: example.com/v1\nkind: Nope\nmetadata:\n  name: x\n"+chart, 1, both, "ConfigMap", "--allow-missing")
		check("apiVersion: example.com/v1\nkind: Nope\nmetadata:\n  name: x\n"+chart, 1, both, "ConfigMap")

		// The right manifest in the wrong namespace: nothing exists, so still exit 1.
		if err := os.WriteFile(file, []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: cli-chart\n  namespace: kube-system\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, stderr, code := run("drift", "-f", file, "--allow-missing", "-o", "json"); code != 1 || out != "" {
			t.Errorf("no object exists: exit %d, stdout %q, stderr %q; want 1 and no output", code, out, stderr)
		}
		if err := os.WriteFile(file, []byte("---\n# nothing\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, _, code := run("drift", "-f", file, "-o", "json"); code != 1 || out != "" {
			t.Errorf("empty manifest: exit %d, stdout %q; want 1 and no output", code, out)
		}
	})

	t.Run("show_values", func(t *testing.T) {
		create := func(resource, name, body string) {
			t.Helper()
			ri := dyn.Resource(schema.GroupVersionResource{Version: "v1", Resource: resource}).Namespace("default")
			if _, err := ri.Patch(t.Context(), name, types.ApplyPatchType, []byte(body), metav1.PatchOptions{FieldManager: "helm"}); err != nil {
				t.Fatal(err)
			}
		}
		// The first port leaves its protocol, part of the list key, to the default.
		service := func(tcp, udp string) string {
			return `{"apiVersion":"v1","kind":"Service","metadata":{"name":"cli-values"},"spec":{"ports":[{"name":"a","port":53,"targetPort":` + tcp + `},{"name":"b","port":53,"protocol":"UDP","targetPort":` + udp + `}]}}`
		}
		secret := func(v string) string {
			return `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"cli-values","annotations":{"copy":"` + v + `"}},"data":{"k":"` + v + `"}}`
		}
		create("services", "cli-values", service("1001", "1002"))
		create("secrets", "cli-values", secret("bGl2ZQ=="))

		file := filepath.Join(dir, "values.yaml")
		if err := os.WriteFile(file, []byte(service("2001", "2002")+"\n---\n"+secret("ZGVzaXJlZA==")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		driftArgs := []string{"drift", "-f", file, "--expect-manager", "helm"}
		out, stderr, code := run(append(slices.Clone(driftArgs), "--show-values", "-o", "json")...)
		var envs []cliEnvelope
		decode(t, out, &envs)
		if code != 0 || len(envs) != 2 {
			t.Fatalf("exit %d, %d envelopes; want 0 and 2\n%s", code, len(envs), stderr)
		}
		got := map[string][2]any{}
		for _, f := range envs[0].Findings {
			got[f["path"].(string)] = [2]any{f["desired"], f["live"]}
		}
		want := map[string][2]any{
			`.spec.ports[port=53,protocol="TCP"].targetPort`: {2001.0, 1001.0},
			`.spec.ports[port=53,protocol="UDP"].targetPort`: {2002.0, 1002.0},
		}
		if !maps.Equal(got, want) || len(envs[0].Warnings) != 0 {
			t.Errorf("service values %v, want %v; warnings %v", got, want, envs[0].Warnings)
		}
		if len(envs[1].Findings) != 2 {
			t.Errorf("secret findings %v, want .data.k and the annotation", envs[1].Findings)
		}
		for _, f := range envs[1].Findings {
			if f["valuesHidden"] != true || f["desired"] != nil || f["live"] != nil {
				t.Errorf("secret finding %v, want only valuesHidden", f)
			}
		}
		for _, args := range [][]string{{"--show-values"}, {"--show-values", "-o", "json"}, {"--show-values", "-o", "yaml"}, {}, {"-o", "json"}} {
			out, stderr, _ := run(append(slices.Clone(driftArgs), args...)...)
			if strings.Contains(out+stderr, "bGl2ZQ") || strings.Contains(out+stderr, "ZGVzaXJlZA") {
				t.Errorf("%v printed a Secret value:\n%s%s", args, out, stderr)
			}
			if shown := strings.Contains(out, "2001"); shown != slices.Contains(args, "--show-values") {
				t.Errorf("%v: service values shown=%v:\n%s", args, shown, out)
			}
		}
	})

	// The printed commands have to work as they are, on the cluster predict looked at.
	t.Run("predict_show_fix", func(t *testing.T) {
		kubectlDir := os.Getenv("KUBEBUILDER_ASSETS")
		if _, err := os.Stat(filepath.Join(kubectlDir, "kubectl")); err != nil {
			t.Fatalf("envtest assets have no kubectl: %v", err)
		}
		applyDeploymentSSA(t.Context(), t, depRI, deploymentManifest("cli-fix", "default", "nginx:1", 2), "helm")
		if _, err := depRI.Patch(t.Context(), "cli-fix", types.MergePatchType, []byte(`{"spec":{"replicas":7}}`), metav1.PatchOptions{FieldManager: "autoscaler"}, "scale"); err != nil {
			t.Fatal(err)
		}
		file := writeManifest(t, dir, "it's a $(chart).json", deploymentManifest("cli-fix", "default", "nginx:1", 2))
		out, stderr, code := run("predict", "-f", file, "--as-manager", "helm", "--show-fix", "-o", "json")
		var envs []cliEnvelope
		decode(t, out, &envs)
		if code != 2 || !strings.Contains(stderr, "Deployment/cli-fix in default .spec.replicas was set through the scale subresource") {
			t.Fatalf("exit %d, want 2 and a note about the scale write\n%s", code, stderr)
		}
		var commands []string
		for line := range strings.Lines(stderr) {
			if c, ok := strings.CutPrefix(line, "  kubectl "); ok {
				commands = append(commands, "kubectl "+strings.TrimSpace(c))
			}
		}
		if len(commands) != 2 {
			t.Fatalf("commands %q, want a preview and an apply", commands)
		}
		replicas := func() (int64, []string) {
			u, err := depRI.Get(t.Context(), "cli-fix", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			n, _, _ := unstructured.NestedInt64(u.Object, "spec", "replicas")
			return n, ownerManagers(ownership.Build(u.GetManagedFields()).Paths, ".spec.replicas")
		}
		shell := func(command string) (string, error) {
			c := exec.CommandContext(t.Context(), "sh", "-c", command)
			c.Env = append(os.Environ(), "PATH="+kubectlDir+":"+os.Getenv("PATH"), "HOME="+dir)
			b, err := c.CombinedOutput()
			return string(b), err
		}
		// A new object was never checked, so there must be no command that creates it.
		withNew := writeManifest(t, dir, "with-new.json", map[string]any{"apiVersion": "v1", "kind": "List", "items": []any{
			deploymentManifest("cli-fix", "default", "nginx:1", 2),
			map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "cli-new"}},
		}})
		if _, stderr, code := run("predict", "-f", withNew, "--as-manager", "helm", "--show-fix", "--allow-missing"); code != 2 || strings.Contains(stderr, "kubectl apply") || !strings.Contains(stderr, "No fix command: some objects were not checked") {
			t.Errorf("new object: exit %d, want 2 and no command\n%s", code, stderr)
		}
		// kubectl diff exits 1 when there are differences.
		if b, err := shell(commands[0]); err == nil || !strings.Contains(b, "-  replicas: 7") || !strings.Contains(b, "+  replicas: 2") {
			t.Errorf("preview %s: %v\n%s", commands[0], err, b)
		}
		if n, owners := replicas(); n != 7 || !slices.Equal(owners, []string{"autoscaler"}) {
			t.Errorf("after the preview: replicas %d owned by %v, want no change", n, owners)
		}
		if b, err := shell(commands[1]); err != nil {
			t.Fatalf("apply %s: %v\n%s", commands[1], err, b)
		}
		if n, owners := replicas(); n != 2 || !slices.Equal(owners, []string{"helm"}) {
			t.Errorf("after the apply: replicas %d owned by %v, want 2 owned by helm", n, owners)
		}
		if _, stderr, code := run("predict", "-f", file, "--as-manager", "helm", "--show-fix"); code != 0 || strings.Contains(stderr, "kubectl") {
			t.Errorf("nothing left to fix: exit %d\n%s", code, stderr)
		}
	})

	// The apiserver accepts a repeated variable; its values have to be shown together.
	t.Run("show_values_duplicate_key", func(t *testing.T) {
		obj := deploymentManifest("cli-dup", "default", "nginx:1", 1)
		app := obj["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
		app["env"] = []any{map[string]any{"name": "X", "value": "1"}}
		applyDeploymentSSA(t.Context(), t, depRI, obj, "helm")
		app["env"] = []any{map[string]any{"name": "X", "value": "1"}, map[string]any{"name": "X", "value": "2"}}
		out, stderr, code := run("drift", "-f", writeManifest(t, dir, "dup.json", obj), "--expect-manager", "helm", "--show-values")
		if code != 0 || !strings.Contains(out, `[{"name":"X","value":"1"},{"name":"X","value":"2"}]  <none>`) || stderr != "" {
			t.Errorf("exit %d\n%s%s", code, out, stderr)
		}
	})

	// An unquoted number is a type error, and the error text quotes the value.
	t.Run("secret_type_error_hides_value", func(t *testing.T) {
		secrets := dyn.Resource(schema.GroupVersionResource{Version: "v1", Resource: "secrets"}).Namespace("default")
		if _, err := secrets.Patch(t.Context(), "cli-bad", types.ApplyPatchType, []byte(`{"apiVersion":"v1","kind":"Secret","metadata":{"name":"cli-bad"},"stringData":{"pin":"1"}}`), metav1.PatchOptions{FieldManager: "helm"}); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "bad-secret.yaml")
		for _, body := range []string{"stringData: {pin: 987654321}", "data: {pin: {x: 987654321}}", "data: [987654321]"} {
			if err := os.WriteFile(file, []byte("apiVersion: v1\nkind: Secret\nmetadata: {name: cli-bad}\n"+body+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{{"drift", "-f", file, "--expect-manager", "helm"}, {"drift", "secret/cli-bad", "-f", file}, {"predict", "-f", file, "--as-manager", "helm"}} {
				out, stderr, code := run(args...)
				if code != 1 || !strings.Contains(stderr, "expected ") || strings.Contains(out+stderr, "87654321") {
					t.Errorf("%v with %s: exit %d, want 1 and the field named without its value\n%s%s", args, body, code, out, stderr)
				}
			}
		}
	})

	patch := func(gvr schema.GroupVersionResource, name string, pt types.PatchType, manager, body string) {
		t.Helper()
		opts := metav1.PatchOptions{FieldManager: manager}
		if pt == types.ApplyPatchType {
			opts.Force = ptr.To(true)
		}
		if _, err := dyn.Resource(gvr).Namespace("default").Patch(t.Context(), name, pt, []byte(body), opts); err != nil {
			t.Fatalf("patch %s as %s: %v", name, manager, err)
		}
	}
	manifest := func(name, body string) string {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}

	// The apiserver stores stringData as data, and reports no conflict for it.
	t.Run("secret_string_data", func(t *testing.T) {
		secrets := schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
		chart := func(password string) string {
			return `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"cli-sd"},"stringData":{"password":"` + password + `"}}`
		}
		check := func(password string, wantCode int, wantOwner string) {
			t.Helper()
			out, stderr, code := run("drift", "-f", manifest("sd.json", chart(password)), "--expect-manager", "helm", "-o", "json")
			var envs []cliEnvelope
			decode(t, out, &envs)
			owner := ""
			if len(envs) == 1 && len(envs[0].Findings) == 1 && envs[0].Findings[0]["path"] == ".data.password" {
				owner, _ = envs[0].Findings[0]["actualOwner"].(map[string]any)["manager"].(string)
			}
			if code != wantCode || owner != wantOwner || (wantOwner == "" && len(envs[0].Findings) != 0) || stderr != "" && code != 2 {
				t.Errorf("exit %d, want %d; .data.password owner %q, want %q\n%s%s", code, wantCode, owner, wantOwner, out, stderr)
			}
		}
		patch(secrets, "cli-sd", types.ApplyPatchType, "helm", chart("one"))
		check("one", 0, "")
		check("two", 0, "helm")
		patch(secrets, "cli-sd", types.MergePatchType, "editor", `{"data":{"password":"aGFuZA=="}}`)
		check("one", 2, "editor")
		if out, stderr, _ := run("predict", "-f", manifest("sd.json", chart("one")), "--as-manager", "helm", "-o", "json"); !strings.Contains(out, "stringData") {
			t.Errorf("predict must say what it cannot see\n%s%s", out, stderr)
		}

		// The other way round: helm writes data, and someone else applies stringData.
		asData := `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"cli-sd2"},"data":{"password":"b25l"}}`
		patch(secrets, "cli-sd2", types.ApplyPatchType, "helm", asData)
		patch(secrets, "cli-sd2", types.ApplyPatchType, "intruder", `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"cli-sd2"},"stringData":{"password":"two"}}`)
		file := manifest("sd2.json", asData)
		if out, stderr, code := run("drift", "-f", file, "--expect-manager", "helm"); code != 2 || !strings.Contains(out, "intruder") {
			t.Errorf("drift -f: exit %d, want 2 and the other manager\n%s%s", code, out, stderr)
		}
		if _, stderr, _ := run("predict", "-f", file, "--as-manager", "helm"); !strings.Contains(stderr, "stringData") {
			t.Errorf("predict must warn, got %q", stderr)
		}
	})

	// Ownership written through another version uses that version's field names.
	t.Run("other_api_version", func(t *testing.T) {
		const v1 = `{"apiVersion":"autoscaling/v1","kind":"HorizontalPodAutoscaler","metadata":{"name":"cli-hpa"},"spec":{"maxReplicas":5,"targetCPUUtilizationPercentage":50,"scaleTargetRef":{"apiVersion":"apps/v1","kind":"Deployment","name":"cli-api"}}}`
		hpas := schema.GroupVersionResource{Group: "autoscaling", Version: "v1", Resource: "horizontalpodautoscalers"}
		patch(hpas, "cli-hpa", types.ApplyPatchType, "helm", v1)
		file := manifest("hpa.json", v1)
		if out, stderr, code := run("drift", "-f", file, "--expect-manager", "helm"); code != 0 || stderr != "" {
			t.Fatalf("unchanged: exit %d, want 0\n%s%s", code, out, stderr)
		}
		hpas.Version = "v2"
		patch(hpas, "cli-hpa", types.ApplyPatchType, "intruder", `{"apiVersion":"autoscaling/v2","kind":"HorizontalPodAutoscaler","metadata":{"name":"cli-hpa"},"spec":{"metrics":[{"type":"Resource","resource":{"name":"cpu","target":{"type":"Utilization","averageUtilization":90}}}]}}`)
		out, stderr, code := run("drift", "-f", file, "--expect-manager", "helm")
		if code != 1 || !strings.Contains(out, ".spec.targetCPUUtilizationPercentage") || !strings.Contains(stderr, "autoscaling/v2") {
			t.Errorf("exit %d, want 1, the field and the other version\n%s%s", code, out, stderr)
		}
		for _, args := range [][]string{{"drift", "hpa/cli-hpa", "-f", file}, {"predict", "hpa/cli-hpa", "-f", file, "--as-manager", "helm"}} {
			if _, stderr, code := run(args...); code != 1 || !strings.Contains(stderr, "leave out the resource") {
				t.Errorf("%v: exit %d, want 1 and what to do\n%s", args, code, stderr)
			}
		}
	})

	// RBAC names accept control characters.
	t.Run("object_names_are_escaped", func(t *testing.T) {
		roles := dyn.Resource(schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "roles"}).Namespace("default")
		if _, err := roles.Create(t.Context(), &unstructured.Unstructured{Object: map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role", "metadata": map[string]any{"name": "x\x1b[2K\nforged", "labels": map[string]any{"cli": "names"}}}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		file := manifest("role.yaml", "apiVersion: rbac.authorization.k8s.io/v1\nkind: Role\nmetadata: {name: \"x\\e[2K\\nforged\", labels: {cli: other}}\n")
		for _, args := range [][]string{
			{"explain", "roles", "-l", "cli=names"}, {"drift", "roles", "-l", "cli=names"}, {"drift", "roles", "-l", "cli=names", "--expect-manager", "helm"},
			{"drift", "-f", file, "--expect-manager", "helm"}, {"predict", "-f", file, "--as-manager", "helm"},
		} {
			out, stderr, _ := run(args...)
			if got := out + stderr; strings.Contains(got, "\x1b") || strings.Contains(got, "\nforged") || !strings.Contains(got, `\u001b[2K\u000aforged`) {
				t.Errorf("%v: want the name escaped, got %q", args, got)
			}
		}
	})

	t.Run("missing_resource_exit_one", func(t *testing.T) {
		_, _, code := run("explain", "deploy/does-not-exist")
		if code != 1 {
			t.Errorf("exit %d, want 1", code)
		}
	})
}

type cliEnvelope struct {
	Resource struct{ Kind, Name, Namespace string }
	Findings []map[string]any `json:"findings"`
	Warnings []string         `json:"warnings"`
}

// exitCode mirrors cmd/kubectl-fieldlord's mapping of RunE errors to exit codes.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *cmd.ExitError
	if errors.As(err, &ee) {
		return ee.Code
	}
	return 1
}

func writeManifest(t *testing.T, dir, name string, obj map[string]interface{}) string {
	t.Helper()
	data, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func decode(t *testing.T, out string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(out), v); err != nil {
		t.Fatalf("invalid json output: %v\n%s", err, out)
	}
}

func ownerManagers(paths []ownership.OwnedPath, path string) []string {
	for _, p := range paths {
		if p.Path == path {
			out := make([]string, 0, len(p.Owners))
			for _, o := range p.Owners {
				out = append(out, o.Manager)
			}
			return out
		}
	}
	return nil
}

func findDrift(findings []drift.Finding, path string) *drift.Finding {
	for i := range findings {
		if findings[i].Path == path {
			return &findings[i]
		}
	}
	return nil
}

func containerImage(t *testing.T, u *unstructured.Unstructured) string {
	t.Helper()
	cs, _, err := unstructured.NestedSlice(u.Object, "spec", "template", "spec", "containers")
	if err != nil || len(cs) == 0 {
		t.Fatalf("containers: %v", err)
	}
	img, _, _ := unstructured.NestedString(cs[0].(map[string]interface{}), "image")
	return img
}
