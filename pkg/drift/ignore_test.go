package drift

import (
	"testing"

	"github.com/alexremn/kubectl-fieldlord/pkg/ownership"
)

const replicas = ".spec.replicas"

// scaled is a Deployment applied by mgr whose replicas were then written by
// scaler through the scale subresource.
func scaled(mgr, scaler string) ownership.Model {
	return mdl(
		mown(".spec.template", mgr, ownership.OperationApply),
		ownership.OwnedPath{Path: replicas, Owners: []ownership.Owner{own(scaler, ownership.OperationUpdate, "scale", "")}},
	)
}

func TestNative_ScaleSubresourceWriteIsDrift(t *testing.T) {
	f, err := Native(scaled("helm", "kube-controller-manager"), "", Ignore{})
	if err != nil {
		t.Fatal(err)
	}
	if len(f) != 1 || f[0].Path != replicas || f[0].ActualOwner.Manager != "kube-controller-manager" || f[0].ActualOwner.Subresource != "scale" {
		t.Fatalf("want one finding on %s owned through scale, got %+v", replicas, f)
	}
}

// `kubectl scale` and `kubectl apply --server-side` share the manager name
// "kubectl", but the apiserver treats them as two managers.
func TestNative_ScaleWriteBySameNamedManagerIsDrift(t *testing.T) {
	f, err := Native(scaled("kubectl", "kubectl"), "kubectl", Ignore{})
	if err != nil {
		t.Fatal(err)
	}
	if len(f) != 1 {
		t.Fatalf("a scale write under the expected manager's name must still be drift: %+v", f)
	}
}

func TestNative_ScaleCoOwnedWithExpectedIsClean(t *testing.T) {
	m := mdl(ownership.OwnedPath{Path: replicas, Owners: []ownership.Owner{
		own("helm", ownership.OperationApply, "", ""),
		own("kube-controller-manager", ownership.OperationUpdate, "scale", ""),
	}})
	f, err := Native(m, "helm", Ignore{})
	if err != nil || len(f) != 0 {
		t.Fatalf("the expected manager still owns the field: findings %+v, err %v", f, err)
	}
}

func TestNative_Ignore(t *testing.T) {
	const port = `.spec.ports[port=80,protocol="TCP"].nodePort`
	m := mdl(
		mown(port, "argocd", ownership.OperationUpdate),
		ownership.OwnedPath{Path: replicas, Owners: []ownership.Owner{
			own("kube-controller-manager", ownership.OperationUpdate, "scale", ""),
			own("kubectl-edit", ownership.OperationUpdate, "", ""),
		}},
	)
	cases := map[string]struct {
		ignore Ignore
		want   map[string]string // path -> actual manager
	}{
		"no rules": {Ignore{}, map[string]string{port: "argocd", replicas: "kube-controller-manager"}},
		"path":     {Ignore{Paths: []string{port}}, map[string]string{replicas: "kube-controller-manager"}},
		"path is matched exactly": {Ignore{Paths: []string{".spec", "spec.replicas"}},
			map[string]string{port: "argocd", replicas: "kube-controller-manager"}},
		"manager": {Ignore{Managers: []string{"argocd"}}, map[string]string{replicas: "kube-controller-manager"}},
		"another unexpected owner keeps the finding": {Ignore{Managers: []string{"kube-controller-manager"}},
			map[string]string{port: "argocd", replicas: "kubectl-edit"}},
		"all owners ignored": {Ignore{Managers: []string{"kube-controller-manager", "kubectl-edit"}},
			map[string]string{port: "argocd"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f, err := Native(m, "helm", c.ignore)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, x := range f {
				got[x.Path] = x.ActualOwner.Manager
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
			for p, mgr := range c.want {
				if got[p] != mgr {
					t.Errorf("%s: got owner %q, want %q", p, got[p], mgr)
				}
			}
		})
	}
}

func TestManifest_ScaleSubresourceWriteIsConflict(t *testing.T) {
	for _, mgr := range []string{"helm", "kubectl"} {
		f := Manifest(nil, []string{replicas}, nil, scaled(mgr, "kubectl"), mgr, Ignore{}, true)
		if len(f) != 1 || !f[0].Conflict || !f[0].Attributed || f[0].ActualOwner.Subresource != "scale" {
			t.Errorf("expect %s: want a conflict attributed to the scale write, got %+v", mgr, f)
		}
	}
}

func TestManifest_Ignore(t *testing.T) {
	m := scaled("helm", "kube-controller-manager")
	if f := Manifest(nil, []string{replicas}, nil, m, "helm", Ignore{Managers: []string{"kube-controller-manager"}}, true); len(f) != 0 {
		t.Errorf("ignored manager still reported: %+v", f)
	}
	if f := Manifest([]string{".spec.paused"}, []string{replicas}, nil, m, "helm", Ignore{Paths: []string{replicas}}, true); len(f) != 1 || f[0].Path != ".spec.paused" {
		t.Errorf("want only the path that is not ignored, got %+v", f)
	}
	// Another unexpected owner keeps the conflict, attributed to that owner.
	shared := mdl(ownership.OwnedPath{Path: replicas, Owners: []ownership.Owner{
		own("kube-controller-manager", ownership.OperationUpdate, "scale", ""),
		own("kubectl-edit", ownership.OperationUpdate, "", ""),
	}})
	if f := Manifest(nil, []string{replicas}, nil, shared, "helm", Ignore{Managers: []string{"kube-controller-manager"}}, true); len(f) != 1 || !f[0].Conflict || f[0].ActualOwner.Manager != "kubectl-edit" {
		t.Errorf("want a conflict with kubectl-edit, got %+v", f)
	}
	// A self-change is not the ignored manager's doing, so it stays visible.
	if f := Manifest(nil, []string{".spec.template"}, nil, m, "helm", Ignore{Managers: []string{"helm"}}, true); len(f) != 1 {
		t.Errorf("self-change by the expected manager must stay visible, got %+v", f)
	}
	// Nobody owns the field, so no manager rule can match it.
	if f := Manifest([]string{".spec.paused"}, nil, nil, m, "helm", Ignore{Managers: []string{""}}, true); len(f) != 1 {
		t.Errorf("unowned addition must stay visible, got %+v", f)
	}
}
