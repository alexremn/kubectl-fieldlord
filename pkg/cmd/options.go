package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/spf13/pflag"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/managedfields"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/cli-runtime/pkg/resource"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"
	"sigs.k8s.io/structured-merge-diff/v7/typed"

	"github.com/alexremn/kubectl-fieldlord/pkg/drift"
	"github.com/alexremn/kubectl-fieldlord/pkg/kube"
	"github.com/alexremn/kubectl-fieldlord/pkg/ownership"
	"github.com/alexremn/kubectl-fieldlord/pkg/predict"
	"github.com/alexremn/kubectl-fieldlord/pkg/render"
)

// resolveFunc resolves kubectl-style resource refs to objects. It is a field on
// cmdOptions (defaulting to kube.Resolve) so commands can be unit-tested with a
// fake that returns canned objects instead of hitting a live cluster.
type resolveFunc func(getter resource.RESTClientGetter, namespace string, args []string) ([]*resource.Info, error)

// resolveManifestFunc pairs every object in a manifest with its live counterpart;
// injectable for tests.
type resolveManifestFunc func(getter resource.RESTClientGetter, namespace string, data []byte) (found []kube.ManifestObject, missing []error, err error)

// predictFunc runs the SSA dry-run probe for one object; injectable for tests.
type predictFunc func(ctx context.Context, info *resource.Info, data []byte, manager string) ([]predict.ConflictPath, error)

// diffFunc computes the typed desired-vs-live comparison; injectable for tests.
// The default wrapper (realDriftDiff) builds the TypeConverter internally, so this
// signature is converter-free.
type diffFunc func(desired, live *unstructured.Unstructured, managerOwned *fieldpath.Set) (*typed.Comparison, bool, error)

// typeConverterFunc builds a schema-backed converter for some group-versions;
// injectable for tests.
type typeConverterFunc func(gvs []schema.GroupVersion) (managedfields.TypeConverter, error)

// cmdOptions holds per-command state shared by explain, drift, and predict.
type cmdOptions struct {
	configFlags *genericclioptions.ConfigFlags
	g           *globalOptions
	namespace   string
	args        []string
	resolve     resolveFunc
	predict     predictFunc
	diff        diffFunc
	ignore      drift.Ignore // drift only
	filter      kube.Filter  // explain and drift

	// fromManifest: no resource was named, so every object in the -f manifest is
	// checked (drift -f and predict).
	fromManifest    bool
	resolveManifest resolveManifestFunc
	allowMissing    bool // objects that do not exist yet are a warning, not an error

	skippedMissing bool // set when allowMissing let one through

	showValues bool // drift -f only
	fix        *fix // predict --show-fix only

	typeConverter typeConverterFunc // explain only
}

func newCmdOptions(cf *genericclioptions.ConfigFlags, g *globalOptions) *cmdOptions {
	o := &cmdOptions{configFlags: cf, g: g, resolveManifest: kube.ResolveManifest}
	o.resolve = func(getter resource.RESTClientGetter, namespace string, args []string) ([]*resource.Info, error) {
		return kube.Resolve(getter, namespace, o.filter, args)
	}
	return o
}

func (o *cmdOptions) addFilterFlags(fs *pflag.FlagSet) {
	fs.StringVarP(&o.filter.LabelSelector, "selector", "l", "", "Label selector, e.g. app=api,tier!=cache")
	fs.BoolVarP(&o.filter.AllNamespaces, "all-namespaces", "A", false, "Check the given resource types in every namespace")
}

func (o *cmdOptions) addAllowMissingFlag(fs *pflag.FlagSet) {
	fs.BoolVar(&o.allowMissing, "allow-missing", false, "With -f and no resource: warn about objects that are not in the cluster instead of failing, as long as at least one is")
}

// ref names an object in headings and messages, with its namespace when one
// command can cover several.
func (o *cmdOptions) ref(u *unstructured.Unstructured) string {
	s := render.Printable(u.GetKind() + "/" + u.GetName()) // RBAC names accept control characters
	if ns := u.GetNamespace(); ns != "" && (o.filter.AllNamespaces || o.fromManifest) {
		s += " in " + ns
	}
	return s
}

// asArray reports whether JSON/YAML output is an array: always for a filter,
// where the number of matches depends on the cluster, and whenever the caller
// did not ask for and get exactly one object.
func (o *cmdOptions) asArray(infos []*resource.Info, resolveErr error) bool {
	return o.filter != kube.Filter{} || len(infos) != 1 || resolveErr != nil
}

func warnNothingMatched(w io.Writer, infos []*resource.Info) {
	if len(infos) == 0 {
		fmt.Fprintln(w, "warning: no resources matched; nothing was checked")
	}
}

// finish prints the JSON/YAML envelopes, if any, and turns the outcome of a
// drift or predict run into its exit code. An object that could not be checked
// outranks findings.
func (o *cmdOptions) finish(w io.Writer, envs []render.Envelope, asArray bool, errs []error, found bool) error {
	failed := errors.Join(errs...)
	// With nothing checked, print nothing: a bare [] would read as an all-clear.
	if o.g.output != "table" && (len(envs) > 0 || failed == nil) {
		if err := renderEnvelopes(w, o.g.output, envs, asArray); err != nil {
			return err
		}
	}
	if failed != nil {
		return failed
	}
	if found {
		return &ExitError{Code: 2}
	}
	return nil
}

// predictFinding is the spec §9 predict envelope finding.
type predictFinding struct {
	Path          string           `json:"path"`
	LowConfidence bool             `json:"lowConfidence"`
	CurrentOwner  *ownership.Owner `json:"currentOwner,omitempty"`
}

func resourceRefOf(u *unstructured.Unstructured) render.ResourceRef {
	gvk := u.GroupVersionKind()
	return render.ResourceRef{
		Group: gvk.Group, Version: gvk.Version, Kind: gvk.Kind,
		Namespace: u.GetNamespace(), Name: u.GetName(),
	}
}

// ssaSupported reports whether a probed tier supports Server-Side Apply (>=1.22).
// An empty/"unknown" tier (probe skipped or failed) is treated as supported
// (do not block when we cannot determine the version).
func ssaSupported(tier string) bool {
	return tier == "" || tier == "unknown" || tier == "full"
}

// hasApplyManager reports whether manager already owns fields via an Apply op.
func hasApplyManager(entries []metav1.ManagedFieldsEntry, manager string) bool {
	for _, e := range entries {
		if e.Manager == manager && e.Operation == metav1.ManagedFieldsOperationApply {
			return true
		}
	}
	return false
}

// ownerForPath finds the owner of path in the model, preferring the named manager,
// and of its entries the one for subresource.
func ownerForPath(model ownership.Model, path, manager, subresource string) *ownership.Owner {
	for _, p := range model.Paths {
		if p.Path != path {
			continue
		}
		var named *ownership.Owner
		for _, o := range p.Owners {
			if o.Manager == manager && o.Subresource == subresource {
				return &o
			}
			if o.Manager == manager && named == nil {
				named = &o
			}
		}
		if named != nil {
			return named
		}
		if len(p.Owners) > 0 {
			oo := p.Owners[0]
			return &oo
		}
	}
	return nil
}

func enrichConflicts(conflicts []predict.ConflictPath, model ownership.Model, lowConfidence bool) []predictFinding {
	findings := make([]predictFinding, 0, len(conflicts))
	for _, c := range conflicts {
		f := predictFinding{Path: c.Field, LowConfidence: lowConfidence}
		if o := ownerForPath(model, c.Field, c.Manager, c.Subresource); o != nil {
			f.CurrentOwner = o
		} else if c.Manager != "" {
			f.CurrentOwner = &ownership.Owner{Manager: c.Manager}
		}
		findings = append(findings, f)
	}
	return findings
}

func validateOutput(o string) error {
	switch o {
	case "table", "json", "yaml":
		return nil
	default:
		return fmt.Errorf("unsupported output format %q (want table|json|yaml)", o)
	}
}

// resolveNamespace sets the effective namespace honoring -n and the context default.
func (o *cmdOptions) resolveNamespace() error {
	ns, _, err := o.configFlags.ToRawKubeConfigLoader().Namespace()
	if err != nil {
		return err
	}
	o.namespace = ns
	return nil
}
