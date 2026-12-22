package cmd

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/managedfields"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"
	"sigs.k8s.io/structured-merge-diff/v7/typed"

	"github.com/alexremn/kubectl-fieldlord/pkg/drift"
	"github.com/alexremn/kubectl-fieldlord/pkg/kube"
	"github.com/alexremn/kubectl-fieldlord/pkg/ownership"
	"github.com/alexremn/kubectl-fieldlord/pkg/render"
)

func newDriftCmd(cf *genericclioptions.ConfigFlags, g *globalOptions, streams genericiooptions.IOStreams) *cobra.Command {
	o := newCmdOptions(cf, g)
	o.diff = realDriftDiff(o)
	var expectManager string
	var desiredPath string
	var includeStatus bool
	cmd := &cobra.Command{
		Use:           "drift <resource>... | drift [<resource>] -f <manifest>",
		Short:         "Attribute ownership drift to a fieldManager",
		Example:       "  kubectl fieldlord drift deploy/api\n  kubectl fieldlord drift deploy/api --expect-manager helm\n  kubectl fieldlord drift deploy/api --ignore-manager kube-controller-manager\n  kubectl fieldlord drift deploy,sts -A -l team=payments --expect-manager helm\n  helm template api ./chart --no-hooks | kubectl fieldlord drift -f - --expect-manager helm",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			o.args = args
			if err := validateOutput(o.g.output); err != nil {
				return err
			}
			if expectManager == "" && cmd.Flags().Changed("expect-manager") {
				return errors.New("--expect-manager is empty; name a manager, or leave the flag out")
			}
			if cmd.Flags().Changed("filename") {
				if desiredPath == "" {
					return errors.New("-f is empty; pass the path of a manifest, or - for stdin")
				}
				if len(args) > 1 {
					return fmt.Errorf("drift -f takes at most one resource (e.g. deploy/api); without one it checks every object in the manifest")
				}
				o.fromManifest = len(args) == 0
				data, rerr := readManifest(desiredPath, streams.In)
				if rerr != nil {
					return rerr
				}
				if err := o.resolveNamespace(); err != nil {
					return err
				}
				return runDriftManifest(o, data, expectManager, includeStatus, streams)
			}
			if o.showValues {
				return errors.New("--show-values needs -f: without a manifest there is no desired value to compare with")
			}
			if len(args) == 0 {
				return fmt.Errorf("at least one resource (e.g. deploy/api) is required")
			}
			if err := o.resolveNamespace(); err != nil {
				return err
			}
			return runDrift(o, expectManager, streams)
		},
	}
	cmd.Flags().StringVar(&expectManager, "expect-manager", "", "Manager expected to own fields; others are drift (default: inferred primary applier)")
	cmd.Flags().StringVarP(&desiredPath, "filename", "f", "", "Desired manifest (YAML/JSON; - for stdin): manifest-attributed drift mode")
	// StringArray, not StringSlice: list-map paths contain commas.
	cmd.Flags().StringArrayVar(&o.ignore.Managers, "ignore-manager", nil, "Do not report fields owned by this manager (repeatable)")
	cmd.Flags().StringArrayVar(&o.ignore.Paths, "ignore-path", nil, "Do not report this field; exact path as printed, e.g. .spec.replicas (repeatable)")
	cmd.Flags().BoolVar(&includeStatus, "include-status", false, "Include the status subresource in the diff")
	cmd.Flags().BoolVar(&o.showValues, "show-values", false, "With -f: show the desired and live value of each field. Secrets stay hidden, but values such as inline environment variables are printed")
	o.addFilterFlags(cmd.Flags())
	o.addAllowMissingFlag(cmd.Flags())
	cmd.MarkFlagsMutuallyExclusive("filename", "selector")
	cmd.MarkFlagsMutuallyExclusive("filename", "all-namespaces")
	return cmd
}

func runDrift(o *cmdOptions, expectManager string, streams genericiooptions.IOStreams) error {
	server, tier := probe(o, streams)
	infos, resolveErr := o.resolve(o.configFlags, o.namespace, o.args)
	if resolveErr != nil && len(infos) == 0 {
		return resolveErr
	}
	if len(infos) == 0 && o.filter != (kube.Filter{}) {
		return errors.New("no resources matched; nothing was checked") // likely a mistyped selector
	}
	warnNothingMatched(streams.ErrOut, infos)
	// Check every object even when one fails; report all errors at the end.
	errs := []error{resolveErr}
	envs := []render.Envelope{}
	anyFindings := false
	for _, info := range infos {
		u, ok := info.Object.(*unstructured.Unstructured)
		if !ok {
			errs = append(errs, fmt.Errorf("unexpected object type %T for %s", info.Object, info.Name))
			continue
		}
		model := ownership.Build(u.GetManagedFields())
		findings, err := drift.Native(model, expectManager, o.ignore)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", o.ref(u), err))
			continue
		}
		// Unattributed findings are shown but do not by themselves gate.
		anyFindings = anyFindings || attributedCount(findings) > 0
		if o.g.output == "table" {
			if err := renderDriftTable(streams.Out, o.g.noColor, o.ref(u), findings, model.Warnings, expectManager); err != nil {
				return err
			}
			continue
		}
		envs = append(envs, driftEnvelope(u, findings, model.Warnings, server, tier))
	}
	return o.finish(streams.Out, envs, o.asArray(infos, resolveErr), errs, anyFindings)
}

func renderDriftTable(w io.Writer, noColor bool, ref string, findings []drift.Finding, warnings []string, expectManager string) error {
	fmt.Fprintf(w, "# %s drift vs %s\n", ref, driftBaseline(expectManager))
	if err := render.DriftTable(w, toRows(findings), noColor, false); err != nil {
		return err
	}
	for _, warn := range warnings {
		fmt.Fprintf(w, "warning: %s\n", render.Printable(warn))
	}
	return nil
}

func attributedCount(findings []drift.Finding) int {
	n := 0
	for i := range findings {
		if findings[i].Attributed {
			n++
		}
	}
	return n
}

func driftBaseline(expect string) string {
	if expect == "" {
		return "inferred primary applier"
	}
	return expect
}

func manifestBaseline(expect string) string {
	if expect == "" {
		return "no expected manager"
	}
	return "expect " + expect
}

func toRows(findings []drift.Finding) []render.DriftRow {
	rows := make([]render.DriftRow, 0, len(findings))
	for i := range findings {
		f := &findings[i]
		rows = append(rows, render.DriftRow{
			Path: f.Path, ExpectedManager: f.ExpectedManager,
			Change:     string(f.Change),
			Attributed: f.Attributed, ActualOwner: f.ActualOwner,
			Desired: f.Desired, Live: f.Live, ValuesHidden: f.ValuesHidden,
		})
	}
	return rows
}

// removalsUnchecked is the same for every object, so it is printed once.
const removalsUnchecked = "removed fields are not reported without --expect-manager (they cannot be told apart from server defaults)"

func runDriftManifest(o *cmdOptions, data []byte, expectManager string, includeStatus bool, streams genericiooptions.IOStreams) error {
	targets, resolveErr := o.manifestTargets("drift -f", data, streams.ErrOut)
	// Check every object even when one fails; report all errors at the end.
	errs := []error{resolveErr}
	envs := []render.Envelope{}
	conflicts, saidUnchecked := false, false
	for _, t := range targets {
		findings, warnings, err := o.diffTarget(t, expectManager, includeStatus)
		if err != nil {
			err = drift.HideSecretValue(t.live, err)
			errs = append(errs, fmt.Errorf("diffing %s: %w", o.ref(t.live), err))
			if findings == nil {
				continue
			}
		}
		conflicts = conflicts || conflictCount(findings) > 0
		for _, w := range warnings {
			if w == removalsUnchecked {
				if saidUnchecked {
					continue
				}
				saidUnchecked = true
			} else if o.fromManifest {
				w = o.ref(t.live) + ": " + w
			}
			fmt.Fprintf(streams.ErrOut, "warning: %s\n", render.Printable(w))
		}
		if err != nil {
			warnings = append(warnings, err.Error()) // stderr gets it as the error
		}
		if o.g.output != "table" {
			envs = append(envs, driftEnvelope(t.live, findings, warnings, "", ""))
			continue
		}
		fmt.Fprintf(streams.Out, "# %s drift vs manifest (%s)\n", o.ref(t.live), manifestBaseline(expectManager))
		if err := render.DriftTable(streams.Out, toRows(findings), o.g.noColor, o.showValues); err != nil {
			return err
		}
	}
	return o.finish(streams.Out, envs, o.fromManifest, errs, conflicts)
}

// diffTarget compares one object with its manifest. Findings can come with an error,
// when nothing can tell who owns some of them.
func (o *cmdOptions) diffTarget(t manifestTarget, expectManager string, includeStatus bool) ([]drift.Finding, []string, error) {
	live, desired := t.live, t.desired
	if desired.GetAPIVersion() == "" {
		desired.SetAPIVersion(live.GetAPIVersion())
	}
	if desired.GetKind() == "" {
		desired.SetKind(live.GetKind())
	}

	mf, managerOwned := drift.Ownership(live, expectManager)
	model := ownership.Build(mf)

	scrubbedDesired, scrubbedLive := drift.Scrub(desired, includeStatus), drift.Scrub(live, includeStatus)
	drift.FoldStringData(scrubbedDesired)
	cmp, schemaUsed, err := o.diff(scrubbedDesired, scrubbedLive, managerOwned)
	if err != nil {
		return nil, nil, err
	}
	added, modified, removed := drift.CollectChanged(cmp)
	findings := drift.Manifest(added, modified, removed, model, expectManager, o.ignore, schemaUsed)

	warnings := append([]string{}, model.Warnings...)
	// Removed fields are only reported when the expected manager owns them;
	// say so when that filter hides every removal.
	switch {
	case expectManager == "":
		warnings = append(warnings, removalsUnchecked)
	case managerOwned.Empty():
		warnings = append(warnings, fmt.Sprintf("%q owns no fields on %s/%s; removed fields are not reported", expectManager, live.GetKind(), live.GetName()))
	}
	if !schemaUsed {
		warnings = append(warnings, fmt.Sprintf("no usable OpenAPI schema for %s; list-element drift reported at containing-list granularity and left unattributed", live.GetKind()))
	}
	if o.showValues {
		for _, p := range drift.AddValues(findings, cmp, scrubbedDesired, scrubbedLive) {
			warnings = append(warnings, fmt.Sprintf("could not read the value of %s", p))
		}
	}
	var unowned, notCompared []string
	for i := range findings {
		f := &findings[i]
		if f.Attributed || f.Change == drift.ChangeAdded {
			continue
		}
		if owner := ownerForPath(model, f.Path, "", ""); owner != nil {
			notCompared = append(notCompared, fmt.Sprintf("%s (%q through %s)", f.Path, owner.Manager, owner.Subresource))
		} else {
			unowned = append(unowned, f.Path)
		}
	}
	if len(notCompared) > 0 {
		warnings = append(warnings, "changed fields owned only through a subresource are not counted as conflicts: "+strings.Join(notCompared, ", "))
	}
	if gap := ownershipGap(mf, model, live.GetAPIVersion()); gap != "" && len(unowned) > 0 && expectManager != "" {
		return findings, warnings, fmt.Errorf("cannot tell who owns %s, so a conflict with %q is possible: %s", strings.Join(unowned, ", "), expectManager, gap)
	}
	if schemaUsed {
		for _, p := range unowned {
			warnings = append(warnings, fmt.Sprintf("changed field %s has no owner in managedFields, so it is not counted as a conflict", p))
		}
	}
	return findings, warnings, nil
}

// ownershipGap says why a field without an owner may have one after all, or returns
// "". Without a gap nobody wrote the field: it is a server default.
func ownershipGap(entries []metav1.ManagedFieldsEntry, model ownership.Model, apiVersion string) string {
	for _, e := range entries {
		if e.Subresource == "" && e.APIVersion != apiVersion {
			return fmt.Sprintf("%q wrote the object as %s, where fields can have other names than in %s", e.Manager, e.APIVersion, apiVersion)
		}
	}
	if len(model.Warnings) > 0 {
		return model.Warnings[0]
	}
	return ""
}

func conflictCount(findings []drift.Finding) int {
	n := 0
	for i := range findings {
		if findings[i].Conflict {
			n++
		}
	}
	return n
}

func realDriftDiff(o *cmdOptions) diffFunc {
	converters := map[schema.GroupVersion]managedfields.TypeConverter{} // each one downloads a schema
	return func(desired, live *unstructured.Unstructured, managerOwned *fieldpath.Set) (*typed.Comparison, bool, error) {
		gv := live.GroupVersionKind().GroupVersion()
		tc, ok := converters[gv]
		if !ok {
			disco, err := o.configFlags.ToDiscoveryClient()
			if err != nil {
				return nil, false, fmt.Errorf("discovery client: %w", err)
			}
			// Not found: a server without OpenAPI v3, so there is no schema. After any
			// other error the comparison could miss conflicts in lists.
			if tc, err = drift.BuildTypeConverter(disco, gv); apierrors.IsNotFound(err) {
				tc = nil
			} else if err != nil {
				return nil, false, fmt.Errorf("reading the OpenAPI schema of %s: %w", gv, err)
			}
			converters[gv] = tc
		}
		return drift.Diff(desired, live, tc, managerOwned)
	}
}

func driftEnvelope(u *unstructured.Unstructured, findings []drift.Finding, warnings []string, server, tier string) render.Envelope {
	gvk := u.GroupVersionKind()
	if warnings == nil {
		warnings = []string{}
	}
	if findings == nil {
		findings = []drift.Finding{} // public envelope: [] not null
	}
	return render.Envelope{
		SchemaVersion: render.SchemaVersion,
		Command:       "drift",
		Resource: render.ResourceRef{
			Group: gvk.Group, Version: gvk.Version, Kind: gvk.Kind,
			Namespace: u.GetNamespace(), Name: u.GetName(),
		},
		ServerVersion: server,
		SupportTier:   tier,
		Findings:      findings,
		Warnings:      warnings,
	}
}
