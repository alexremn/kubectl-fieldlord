package cmd

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"testing"

	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	"k8s.io/cli-runtime/pkg/resource"

	"github.com/alexremn/kubectl-fieldlord/pkg/kube"
	"github.com/alexremn/kubectl-fieldlord/pkg/ownership"
	"github.com/alexremn/kubectl-fieldlord/pkg/predict"
)

func TestPredict_NoFixCommandUnlessTheWholeManifestWasChecked(t *testing.T) {
	conflict := []predict.ConflictPath{{Field: ".data.k", Manager: "editor"}}
	for name, c := range map[string]struct {
		namespace  string // -n on the command line
		conflicts  []predict.ConflictPath
		resolveErr error
		missing    bool   // --allow-missing, and one object is not in the cluster
		manager    string // default helm
		nameless   bool   // the manifest leaves out metadata.name
		want       string // in stderr
		command    bool
	}{
		"conflict":          {namespace: "prod", conflicts: conflict, want: "To take these fields", command: true},
		"no -n":             {conflicts: conflict, want: "To take these fields", command: true},
		"no conflict":       {namespace: "prod"},
		"unchecked object":  {namespace: "prod", conflicts: conflict, resolveErr: errors.New("boom"), want: "No fix command: some objects"},
		"another namespace": {namespace: "dev", conflicts: conflict, want: "No fix command: ConfigMap/a is in namespace prod"},
		"new object":        {namespace: "prod", conflicts: conflict, missing: true, want: "No fix command: some objects"},
		"control character": {namespace: "prod", conflicts: conflict, manager: "x\x1b[2K\nrm", want: "No fix command: the manager"},
		"no name":           {namespace: "prod", conflicts: conflict, nameless: true, want: "No fix command: the manifest does not name"},
	} {
		t.Run(name, func(t *testing.T) {
			obj := object("ConfigMap", "a", nil)
			obj.SetNamespace("prod")
			desired := obj.DeepCopy()
			if c.nameless {
				desired.SetName("")
			}
			flags := genericclioptions.NewConfigFlags(false)
			flags.Namespace = &c.namespace
			o := &cmdOptions{g: &globalOptions{output: "json", skipVersionCheck: true}, configFlags: flags, fromManifest: true, allowMissing: c.missing, fix: &fix{manifest: "x.yaml"}}
			o.resolveManifest = func(resource.RESTClientGetter, string, []byte) ([]kube.ManifestObject, []error, error) {
				var missing []error
				if c.missing {
					missing = []error{errors.New("ConfigMap/new: not found")}
				}
				return []kube.ManifestObject{{Desired: desired, Live: &resource.Info{Object: obj, Name: "a"}}}, missing, c.resolveErr
			}
			o.predict = func(context.Context, *resource.Info, []byte, string) ([]predict.ConflictPath, error) {
				return c.conflicts, nil
			}
			streams, _, out, errOut := genericiooptions.NewTestIOStreams()
			_ = runPredict(o, nil, cmp.Or(c.manager, "helm"), streams)
			got := errOut.String()
			if !strings.Contains(got, c.want) || strings.Contains(got, "kubectl apply --server-side") != c.command {
				t.Errorf("stderr %q, want %q and command=%v", got, c.want, c.command)
			}
			if strings.Contains(got, "\x1b") {
				t.Errorf("raw control character in %q", got)
			}
			if strings.Contains(out.String(), "kubectl") {
				t.Errorf("the commands must not be mixed into JSON: %s", out)
			}
		})
	}
}

func TestClusterFlags_RepeatOnlyConnectionFlagsAndNoToken(t *testing.T) {
	streams, _, _, _ := genericiooptions.NewTestIOStreams()
	cmd, _, err := NewRootCmd(streams).Find([]string{"predict"})
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.ParseFlags([]string{"-n", "prod", "--context", "it's $HOME", "--token", "s3cret", "--server", "https://u:s3cret@h:6443", "--certificate-authority", "=ca", "--as-group", "a", "--as-group", "b", "-o", "json", "--show-fix"}); err != nil {
		t.Fatal(err)
	}
	const want = `--as-group=a --as-group=b --certificate-authority='=ca' --context='it'\''s $HOME' --namespace=prod --server='<server>' --token='<token>'`
	flags, hidden := clusterFlags(cmd.Flags())
	if got := strings.Join(flags, " "); got != want || !hidden {
		t.Errorf("hidden=%v\ngot  %s\nwant %s", hidden, got, want)
	}
}

// One manager can own a field directly and through the scale subresource.
func TestEnrichConflicts_PicksTheOwnerTheServerNamed(t *testing.T) {
	model := ownership.Model{Paths: []ownership.OwnedPath{{Path: ".spec.replicas", Owners: []ownership.Owner{
		{Manager: "kubectl"}, {Manager: "kubectl", Subresource: "scale"},
	}}}}
	for _, sub := range []string{"", "scale"} {
		f := enrichConflicts([]predict.ConflictPath{{Field: ".spec.replicas", Manager: "kubectl", Subresource: sub}}, model, false)
		if got := f[0].CurrentOwner.Subresource; got != sub {
			t.Errorf("owner subresource %q, want %q", got, sub)
		}
	}
}
