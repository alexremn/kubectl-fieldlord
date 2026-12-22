package cmd

import (
	"fmt"

	"k8s.io/cli-runtime/pkg/genericiooptions"

	"github.com/alexremn/kubectl-fieldlord/pkg/kube"
	"github.com/alexremn/kubectl-fieldlord/pkg/render"
)

// probe runs the capability probe and returns (serverVersion, tier) for the
// output envelope. It never blocks: probe failures warn to stderr and proceed.
// When --skip-version-check is set it returns empty strings (omitted from output).
func probe(o *cmdOptions, streams genericiooptions.IOStreams) (server, tier string) {
	if o.g.skipVersionCheck {
		return "", ""
	}
	disco, err := o.configFlags.ToDiscoveryClient()
	if err != nil {
		fmt.Fprintln(streams.ErrOut, "warning: could not determine server version; proceeding")
		return "", "unknown"
	}
	t, derr := kube.DetectTier(disco)
	if derr != nil {
		fmt.Fprintln(streams.ErrOut, "warning: could not determine server version; proceeding")
		return "", "unknown"
	}
	t.GitVersion = render.Printable(t.GitVersion)
	if w := tierWarning(t); w != "" {
		fmt.Fprintln(streams.ErrOut, "warning:", w)
	}
	return t.GitVersion, t.Name
}

// tierWarning is the startup warning for a server below full support, or "".
func tierWarning(t kube.Tier) string {
	switch t.Name {
	case "unsupported":
		return fmt.Sprintf("server %s is below the supported floor (1.18); managedFields may be incomplete", t.GitVersion)
	case "best-effort":
		return fmt.Sprintf("server %s has best-effort support (1.18-1.21); Server-Side Apply is beta there, so results may be incomplete", t.GitVersion)
	}
	return ""
}
