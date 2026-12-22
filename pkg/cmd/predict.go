package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/cli-runtime/pkg/genericiooptions"
	"k8s.io/cli-runtime/pkg/resource"

	"github.com/alexremn/kubectl-fieldlord/pkg/drift"
	"github.com/alexremn/kubectl-fieldlord/pkg/kube"
	"github.com/alexremn/kubectl-fieldlord/pkg/ownership"
	"github.com/alexremn/kubectl-fieldlord/pkg/predict"
	"github.com/alexremn/kubectl-fieldlord/pkg/render"
)

const knownBuggyConflictMinor = 27 // kubernetes #119141, ~v1.27.x

func newPredictCmd(cf *genericclioptions.ConfigFlags, g *globalOptions, streams genericiooptions.IOStreams) *cobra.Command {
	o := newCmdOptions(cf, g)
	o.predict = realPredict(cf)
	var manifestPath, asManager string
	var showFix bool
	cmd := &cobra.Command{
		Use:           "predict [<resource>] -f <manifest> --as-manager <name>",
		Short:         "Predict which fields a --force-conflicts apply would clobber",
		Example:       "  kubectl fieldlord predict deploy/api -f desired.yaml --as-manager argocd-controller\n  helm template api ./chart --no-hooks | kubectl fieldlord predict -f - --as-manager helm",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			o.args = args
			if err := validateOutput(o.g.output); err != nil {
				return err
			}
			if len(args) > 1 {
				return fmt.Errorf("predict takes at most one resource (e.g. deploy/api); without one it checks every object in the manifest")
			}
			o.fromManifest = len(args) == 0
			if manifestPath == "" {
				return fmt.Errorf("predict requires -f <manifest> (use - for stdin)")
			}
			if asManager == "" {
				return fmt.Errorf("predict requires --as-manager <name>")
			}
			data, err := readManifest(manifestPath, streams.In)
			if err != nil {
				return err
			}
			if err := o.resolveNamespace(); err != nil {
				return err
			}
			if showFix {
				flags, hidden := clusterFlags(cmd.Flags())
				o.fix = &fix{manifest: manifestPath, flags: flags, hidden: hidden}
			}
			return runPredict(o, data, asManager, streams)
		},
	}
	cmd.Flags().StringVarP(&manifestPath, "filename", "f", "", "Desired manifest (YAML or JSON; - for stdin)")
	o.addAllowMissingFlag(cmd.Flags())
	cmd.Flags().StringVar(&asManager, "as-manager", "", "Field manager whose forced apply to simulate (required)")
	cmd.Flags().BoolVar(&showFix, "show-fix", false, "Print the kubectl commands that would take the reported fields, on stderr. They are never run")
	return cmd
}

func readManifest(path string, stdin io.Reader) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(stdin)
	}
	return os.ReadFile(path) // G304: path is an operator-supplied -f flag, excluded in .golangci.yml
}

func runPredict(o *cmdOptions, data []byte, manager string, streams genericiooptions.IOStreams) error {
	server, tier, minor, probed := predictTier(o, streams)
	if probed && !ssaSupported(tier) {
		return fmt.Errorf("predict requires SSA (Kubernetes >= 1.22); server is %s", server)
	}

	targets, resolveErr := o.manifestTargets("predict", data, streams.ErrOut)
	// Check every object even when one fails; report all errors at the end.
	errs := []error{resolveErr}
	envs := []render.Envelope{}
	conflicts := false
	for _, t := range targets {
		findings, warnings, err := o.predictTarget(t, manager, minor == knownBuggyConflictMinor, streams.ErrOut)
		if err != nil {
			errs = append(errs, fmt.Errorf("could not predict for %s: %w", o.ref(t.live), drift.HideSecretValue(t.live, err)))
			continue
		}
		conflicts = conflicts || len(findings) > 0
		if o.fix != nil {
			for _, f := range findings {
				if f.CurrentOwner != nil && f.CurrentOwner.Subresource == "scale" {
					o.fix.scaled = append(o.fix.scaled, o.ref(t.live)+" "+f.Path)
				}
			}
		}
		if o.g.output != "table" {
			envs = append(envs, predictEnvelope(t.live, findings, warnings, server, tier))
			continue
		}
		fmt.Fprintf(streams.Out, "# %s would-clobber set\n", o.ref(t.live))
		if err := render.PredictTable(streams.Out, toPredictRows(findings), o.g.noColor); err != nil {
			return err
		}
	}
	result := o.finish(streams.Out, envs, o.fromManifest, errs, conflicts)
	if o.fix != nil && conflicts {
		explicit := ""
		if ns := o.configFlags.Namespace; ns != nil {
			explicit = *ns
		}
		o.fix.print(streams.ErrOut, manager, explicit, targets, o.skippedMissing || errors.Join(errs...) != nil)
	}
	return result
}

// predictTarget probes one object. Its warnings are printed as they happen and
// returned for the envelope.
func (o *cmdOptions) predictTarget(t manifestTarget, manager string, lowConf bool, errOut io.Writer) ([]predictFinding, []string, error) {
	warnings := []string{}
	warn := func(s string) {
		warnings = append(warnings, s)
		fmt.Fprintf(errOut, "warning: %s\n", render.Printable(s))
	}
	mf := t.live.GetManagedFields()
	if !hasApplyManager(mf, manager) {
		warn(fmt.Sprintf("%q is not an existing Apply manager on %s; the prediction may be meaningless", manager, o.ref(t.live)))
	}
	if drift.UsesStringData(t.desired, t.live, manager) {
		warn(fmt.Sprintf("%s has keys written as stringData; the apiserver reports no conflict between those and the same keys written as data, so an apply can overwrite more than is listed. Check with drift -f", o.ref(t.live)))
	}

	conflicts, err := o.predict(context.TODO(), t.info, t.doc, manager)
	if err != nil {
		return nil, nil, err
	}
	if lowConf && len(conflicts) > 0 {
		warn("server ~1.27 may report an inaccurate conflict set (kubernetes #119141)")
	}
	return enrichConflicts(conflicts, ownership.Build(mf), lowConf), warnings, nil
}

// predictTier probes the server tier for the predict floor + #119141 gating.
func predictTier(o *cmdOptions, streams genericiooptions.IOStreams) (server, tier string, minor int, probed bool) {
	if o.g.skipVersionCheck {
		return "", "", 0, false
	}
	disco, err := o.configFlags.ToDiscoveryClient()
	if err != nil {
		fmt.Fprintln(streams.ErrOut, "warning: could not determine server version; proceeding")
		return "", "unknown", 0, false
	}
	t, derr := kube.DetectTier(disco)
	if derr != nil {
		fmt.Fprintln(streams.ErrOut, "warning: could not determine server version; proceeding")
		return "", "unknown", 0, false
	}
	return t.GitVersion, t.Name, t.Minor, true
}

func predictEnvelope(u *unstructured.Unstructured, findings []predictFinding, warnings []string, server, tier string) render.Envelope {
	return render.Envelope{
		SchemaVersion: render.SchemaVersion,
		Command:       "predict",
		Resource:      resourceRefOf(u),
		ServerVersion: server,
		SupportTier:   tier,
		Findings:      findings,
		Warnings:      warnings,
	}
}

func toPredictRows(findings []predictFinding) []render.PredictRow {
	rows := make([]render.PredictRow, 0, len(findings))
	for _, f := range findings {
		r := render.PredictRow{Field: f.Path}
		if f.CurrentOwner != nil {
			r.Manager = f.CurrentOwner.Manager
			r.Operation = string(f.CurrentOwner.Operation)
		}
		rows = append(rows, r)
	}
	return rows
}

// realPredict builds the dynamic client and runs predict.Probe (the production path).
func realPredict(cf *genericclioptions.ConfigFlags) predictFunc {
	return func(ctx context.Context, info *resource.Info, data []byte, manager string) ([]predict.ConflictPath, error) {
		dyn, err := kube.DynamicClient(cf)
		if err != nil {
			return nil, err
		}
		ri, err := kube.ResourceInterfaceForInfo(dyn, info)
		if err != nil {
			return nil, err
		}
		return predict.Probe(ctx, ri, info.Name, data, manager)
	}
}
