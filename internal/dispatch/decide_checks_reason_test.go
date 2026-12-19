package dispatch

import (
	"strings"
	"testing"
)

// #184: a builder started only to report checks is told both ways to
// report them: the tool, and the command for runs that use the CLI.
func TestChecksStartNamesTheCommand(t *testing.T) {
	t.Parallel()
	got := checksStart(ChecksMissing{PR: 7, Head: "abc123"}, "acme/app").Reason
	for _, want := range []string{"(report_checks", `mergepace report-checks --repo acme/app --pr 7 --head abc123 --check "<name>=<passed|failed|skipped>"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("reason %q, want it to contain %q", got, want)
		}
	}
}
