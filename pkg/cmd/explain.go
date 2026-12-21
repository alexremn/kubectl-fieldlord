package cmd

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/managedfields"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	"sigs.k8s.io/structured-merge-diff/v7/typed"

	"github.com/alexremn/kubectl-fieldlord/pkg/drift"
	"github.com/alexremn/kubectl-fieldlord/pkg/ownership"
	"github.com/alexremn/kubectl-fieldlord/pkg/render"
)

func schemaGVK(g, v, k string) schema.GroupVersionKind {
	return schema.GroupVersionKind{Group: g, Version: v, Kind: k}
}

func newExplainCmd(cf *genericclioptions.ConfigFlags, g *globalOptions, streams genericiooptions.IOStreams) *cobra.Command {
	o := newCmdOptions(cf, g)
	o.typeConverter = func(gvs []schema.GroupVersion) (managedfields.TypeConverter, error) {
		disco, err := cf.ToDiscoveryClient()
		if err != nil {
			return nil, err
		}
		return drift.BuildTypeConverter(disco, gvs...)
	}
	cmd := &cobra.Command{
		Use:           "explain <resource>...",
		Aliases:       []string{"own", "who"},
		Short:         "Show per-field ownership from managedFields",
		Example:       "  kubectl fieldlord explain deploy/api\n  kubectl fieldlord explain deploy/api -o json\n  kubectl fieldlord explain deploy -l app=api -A",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(_ *cobra.Command, args []string) error {
			o.args = args
			if err := validateOutput(o.g.output); err != nil {
				return err
			}
			if len(args) == 0 {
				return fmt.Errorf("at least one resource (e.g. deploy/api) is required")
			}
			if err := o.resolveNamespace(); err != nil {
				return err
			}
			return runExplain(o, streams)
		},
	}
	o.addFilterFlags(cmd.Flags())
	return cmd
}

func runExplain(o *cmdOptions, streams genericiooptions.IOStreams) error {
	server, tier := probe(o, streams)
	infos, resolveErr := o.resolve(o.configFlags, o.namespace, o.args)
	if resolveErr != nil && len(infos) == 0 {
		return resolveErr
	}
	warnNothingMatched(streams.ErrOut, infos)
	// Only json/yaml show atomic, so the table needs no schema.
	var tc managedfields.TypeConverter
	var tcErr error
	if o.g.output != "table" && len(infos) > 0 {
		gvs := make([]schema.GroupVersion, 0, len(infos))
		for _, info := range infos {
			gvs = append(gvs, info.Object.GetObjectKind().GroupVersionKind().GroupVersion())
		}
		tc, tcErr = o.typeConverter(gvs)
	}
	envs := []render.Envelope{}
	for _, info := range infos {
		u, ok := info.Object.(*unstructured.Unstructured)
		if !ok {
			return fmt.Errorf("unexpected object type %T for %s", info.Object, info.Name)
		}
		model := ownership.Build(u.GetManagedFields())
		if o.g.output == "table" {
			if err := renderExplainTable(streams.Out, o.g.noColor, o.ref(u), model, server, tier); err != nil {
				return err
			}
			continue
		}
		if err := markAtomic(&model, u, tc, tcErr); err != nil {
			model.Warnings = append(model.Warnings, fmt.Sprintf("no usable OpenAPI schema for %s, so atomic lists and maps are not marked: %v", u.GetKind(), err))
		}
		envs = append(envs, explainEnvelope(u, model, server, tier))
	}
	if o.g.output != "table" {
		if err := renderEnvelopes(streams.Out, o.g.output, envs, o.asArray(infos, resolveErr)); err != nil {
			return err
		}
	}
	return resolveErr // objects that were found are shown; the missing ones still fail
}

func markAtomic(m *ownership.Model, u *unstructured.Unstructured, tc managedfields.TypeConverter, tcErr error) error {
	if tcErr != nil {
		return tcErr
	}
	tv, err := tc.ObjectToTyped(u, typed.AllowDuplicates)
	if err != nil {
		return err
	}
	m.MarkAtomic(tv.Schema(), tv.TypeRef())
	return nil
}

// renderEnvelopes writes a top-level array, or the bare object when exactly one
// object was asked for and found (asArray false).
func renderEnvelopes(w io.Writer, output string, envs []render.Envelope, asArray bool) error {
	var v any = envs
	if !asArray && len(envs) == 1 {
		v = envs[0]
	}
	if output == "json" {
		return render.JSON(w, v)
	}
	return render.YAML(w, v)
}

func renderExplainTable(w io.Writer, noColor bool, ref string, m ownership.Model, server, tier string) error {
	fmt.Fprintf(w, "# %s (server %s, tier %s)\n", ref, server, tier)
	if err := render.ExplainTable(w, m, noColor); err != nil {
		return err
	}
	for _, warn := range m.Warnings {
		fmt.Fprintf(w, "warning: %s\n", render.Printable(warn))
	}
	return nil
}

func explainEnvelope(u *unstructured.Unstructured, m ownership.Model, server, tier string) render.Envelope {
	gvk := u.GroupVersionKind()
	warnings := m.Warnings
	if warnings == nil {
		warnings = []string{}
	}
	return render.Envelope{
		SchemaVersion: render.SchemaVersion,
		Command:       "explain",
		Resource: render.ResourceRef{
			Group: gvk.Group, Version: gvk.Version, Kind: gvk.Kind,
			Namespace: u.GetNamespace(), Name: u.GetName(),
		},
		ServerVersion: server,
		SupportTier:   tier,
		Findings:      m.Paths,
		Warnings:      warnings,
	}
}
