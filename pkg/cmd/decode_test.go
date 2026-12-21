package cmd

import (
	"strings"
	"testing"

	"k8s.io/cli-runtime/pkg/genericiooptions"
)

// Parsers quote what they cannot read, and a broken Secret may not even say that
// it is one.
func TestBrokenManifestErrorsHideContent(t *testing.T) {
	const head = "apiVersion: v1\nkind: Secret\nmetadata: {name: s}\n"
	for name, manifest := range map[string]string{
		"no kind":           "apiVersion: v1\nmetadata: {name: s}\nstringData: {p: hunter2}\n",
		"no kind, JSON":     "{\n\"apiVersion\": \"v1\",\n\"stringData\": {\"p\": \"hunter2\"}}\n",
		"two without kind":  "stringData: {p: hunter2}\n---\nstringData: {p: hunter2}\n",
		"unquoted asterisk": head + "stringData: {p: *hunter2}\n",
		"wrong tag":         head + "stringData: {p: !!int hunter2}\n",
		"map as key":        head + "stringData: {? {hunter2: x} : y}\n",
		"bad separator":     head + "---hunter2\n",
		"bad indent":        head + "stringData:\n  a: hunter2\n b: hunter2\n",
	} {
		t.Run(name, func(t *testing.T) {
			for _, args := range [][]string{{"drift"}, {"predict", "--as-manager", "helm"}} {
				streams, in, out, errOut := genericiooptions.NewTestIOStreams()
				in.WriteString(manifest)
				root := NewRootCmd(streams)
				// No server: decoding fails before anything is looked up.
				root.SetArgs(append(args, "-f", "-", "-n", "default", "--server", "http://127.0.0.1:1", "--skip-version-check"))
				err := root.Execute()
				if err == nil || !strings.Contains(err.Error(), "desired manifest") {
					t.Fatalf("%s: got %v, want a manifest error", args[0], err)
				}
				if all := err.Error() + out.String() + errOut.String(); strings.Contains(all, "hunter2") {
					t.Errorf("%s printed manifest content: %s", args[0], all)
				}
			}
			if _, _, err := singleDocument([]byte(manifest)); err != nil && strings.Contains(err.Error(), "hunter2") {
				t.Errorf("named resource: %v", err)
			}
		})
	}
	_, _, err := singleDocument([]byte(head + "stringData:\n  a: x\n b: y\n"))
	if err == nil || !strings.Contains(err.Error(), "(line ") {
		t.Errorf("got %v, want the line of the syntax error", err)
	}
}
