package cmd

import (
	"strings"
	"testing"

	"github.com/alexremn/kubectl-fieldlord/pkg/kube"
)

func TestTierWarning_BelowFullSupportWarns(t *testing.T) {
	for _, tc := range []struct {
		tier, want string
	}{
		{"full", ""},
		{"best-effort", "best-effort"},
		{"unsupported", "below the supported floor"},
	} {
		got := tierWarning(kube.Tier{Name: tc.tier, GitVersion: "v1.20.0"})
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("tier %s: warning %q, want one containing %q", tc.tier, got, tc.want)
		}
	}
}
