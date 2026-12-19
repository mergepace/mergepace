package mergerule

import (
	"strings"
	"testing"
)

// #184: the waiting line for unreported agent checks names both ways to
// report them, the MCP tool and the CLI command, and keeps the prefix the
// stuck view matches on.
func TestAgentChecksWaitNamesBothWays(t *testing.T) {
	t.Parallel()
	got := Facts{CI: Passing}.agentChecksNeed()
	for _, want := range []string{"report_checks", "mergepace report-checks"} {
		if !strings.Contains(got, want) {
			t.Errorf("waiting line %q doesn't name %q", got, want)
		}
	}
	if !strings.HasPrefix(got, "Waiting for the agent to report the checks") {
		t.Errorf("waiting line %q lost the prefix the stuck view matches on", got)
	}
}
