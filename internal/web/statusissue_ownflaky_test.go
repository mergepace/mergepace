package web

import (
	"context"
	"testing"

	"github.com/mergepace/mergepace/internal/route"
)

// #616: an issue about an unreliable test is handed out as Mergepace wrote
// it when the run was of the repository's own code. After a pull request's
// run, which may be a stranger's, it waits for a person's label.
func TestOwnFlakyIssueIsHandedOut(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		tests int
		own   bool
	}{{"own, one test", 1, true}, {"own, together", route.FlakyTogether, true}, {"pull request, one test", 1, false}, {"pull request, together", route.FlakyTogether, false}} {
		host := newFakeFlakyHost()
		s := flakyServer("flaky:\n  issues: true\n", host)
		texts := &acceptTexts{rows: map[string]route.TaskText{}}
		s.Router = &route.Router{TaskTexts: texts}
		write := s.writeFlakyIssues
		if c.own {
			write = s.writeOwnFlakyIssues
		}
		write(context.Background(), "acme/app", flakyWrite(manyTests(c.tests)...), flakyRun)
		if len(host.bodies) != 1 {
			t.Fatalf("%s: wrote %q", c.name, host.bodies)
		}
		if got := handedOut(t, texts, 1, host.bodies[0]); got != c.own {
			t.Errorf("%s: handed out %v, want %v", c.name, got, c.own)
		}
		if handedOut(t, texts, 1, host.bodies[0]+" more") {
			t.Errorf("%s: handed out after its text changed", c.name)
		}
	}
}

// Only events that need write access to start count as the repository's own.
func TestOwnRunEvent(t *testing.T) {
	t.Parallel()
	for event, want := range map[string]bool{"push": true, "schedule": true, "workflow_dispatch": true, "merge_group": true,
		"pull_request": false, "pull_request_target": false, "workflow_run": false, "issue_comment": false, "": false} {
		if got := ownRunEvent(event); got != want {
			t.Errorf("%q: %v", event, got)
		}
	}
}
