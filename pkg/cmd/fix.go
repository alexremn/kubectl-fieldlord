package cmd

import (
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/spf13/pflag"
	"k8s.io/cli-runtime/pkg/genericclioptions"

	"github.com/alexremn/kubectl-fieldlord/pkg/render"
)

// fix holds what predict --show-fix needs to print the kubectl commands that take the
// predicted fields. The commands are only ever printed.
type fix struct {
	manifest string   // the -f argument
	flags    []string // the caller's cluster flags, quoted: the commands must reach the same cluster
	hidden   bool     // flags has placeholders for credentials
	scaled   []string // conflicts on fields written through the scale subresource
}

// print writes the commands to stderr, so JSON and YAML output stays valid. A forced
// apply writes the whole manifest, so when some of it is unchecked, or the command
// would not work, it only says why there is none.
func (f *fix) print(w io.Writer, manager, namespace string, targets []manifestTarget, unchecked bool) {
	if unchecked {
		fmt.Fprintln(w, "\nNo fix command: some objects were not checked, and applying the manifest would change or create them too.")
		return
	}
	for _, t := range targets {
		if t.desired.GetName() == "" {
			fmt.Fprintf(w, "\nNo fix command: the manifest does not name %s, and kubectl apply needs that.\n", render.Printable(t.live.GetKind()+"/"+t.live.GetName()))
			return
		}
		if ns := t.live.GetNamespace(); namespace != "" && ns != "" && ns != namespace {
			fmt.Fprintf(w, "\nNo fix command: %s is in namespace %s, and kubectl apply -n %s refuses it. Check one namespace at a time.\n", render.Printable(t.live.GetKind()+"/"+t.live.GetName()), ns, namespace)
			return
		}
	}
	args := strings.Join(append([]string{"--server-side", "--force-conflicts", "--field-manager=" + shellQuote(manager)}, append(f.flags, "-f", shellQuote(f.manifest))...), " ")
	if render.Printable(args) != args {
		fmt.Fprintln(w, "\nNo fix command: the manager, the file name or a flag contains control characters.")
		return
	}
	fmt.Fprintf(w, "\nTo take these fields for %q and overwrite their values, apply the manifest. This changes everything in it, not only these fields.\n", manager)
	if f.manifest == "-" {
		fmt.Fprintln(w, "Pass the same manifest on stdin; rendering it again can give a different one.")
	}
	if f.hidden {
		fmt.Fprintln(w, "Replace the placeholders in <>: those flags hold credentials.")
	}
	fmt.Fprintf(w, "Preview:\n  kubectl diff %s\nApply:\n  kubectl apply %s\n", args, args)
	fmt.Fprintln(w, "To leave these fields to their current owners, remove them from the manifest.")
	for _, s := range f.scaled {
		fmt.Fprintf(w, "%s was set through the scale subresource. If an autoscaler did that, it will change the field back: remove it from the manifest.\n", render.Printable(s))
	}
}

// clusterFlags returns the kubectl connection flags set on the command line, ready to
// paste. Credentials, a token or a login in a URL, are replaced with a placeholder,
// because the output often ends up in a log.
func clusterFlags(set *pflag.FlagSet) (out []string, hidden bool) {
	known := pflag.NewFlagSet("", pflag.ContinueOnError)
	genericclioptions.NewConfigFlags(true).AddFlags(known)
	set.Visit(func(fl *pflag.Flag) {
		if known.Lookup(fl.Name) == nil {
			return
		}
		values := []string{fl.Value.String()}
		if s, ok := fl.Value.(pflag.SliceValue); ok {
			values = s.GetSlice()
		}
		for _, v := range values {
			if fl.Name == "token" || strings.Contains(v, "://") && strings.Contains(v, "@") {
				v, hidden = "<"+fl.Name+">", true
			}
			out = append(out, "--"+fl.Name+"="+shellQuote(v))
		}
	})
	return out, hidden
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_./:@%+,-]+$`)

func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
