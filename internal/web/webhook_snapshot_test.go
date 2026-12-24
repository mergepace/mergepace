package web

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/route"
)

// Each delivery drops only what it can change in the router's view
// (#3501): issues the task list and that issue; a pull request itself, as
// carried (with the refs its description names); runs and pushes to the
// default branch main's runs and the CI queue; other pushes nothing.
func TestSnapshotChange(t *testing.T) {
	t.Parallel()
	repo := `"repository":{"full_name":"acme/app","default_branch":"main"}`
	pr := `"pull_request":{"number":4,"state":"open","body":"Fixes #12","head":{"sha":"abc","ref":"b"},"updated_at":"2026-11-21T10:00:00Z"}`
	closed := `"pull_request":{"number":4,"state":"closed","merged":true,"head":{"sha":"abc"}}`
	for _, c := range []struct {
		event, body string
		want        route.Change
		pull        bool // the change carries pull request #4
	}{
		{"issues", `{"action":"labeled",` + repo + `,"issue":{"number":6}}`, route.Change{Tasks: true, Issue: 6}, false},
		{"pull_request", `{"action":"synchronize",` + repo + `,` + pr + `}`, route.Change{}, true},
		{"pull_request", `{"action":"closed",` + repo + `,` + closed + `}`, route.Change{Issue: 4, Merged: true, Tasks: true}, true},
		{"pull_request", `{"action":"opened",` + repo + `}`, route.Change{Pulls: true}, false},
		{"workflow_run", `{"action":"completed",` + repo + `,"workflow_run":{"head_branch":"main"}}`, route.Change{Queue: true, Main: true}, false},
		{"workflow_run", `{"action":"completed",` + repo + `,"workflow_run":{"head_branch":"feature"}}`, route.Change{Queue: true}, false},
		{"workflow_run", `{"action":"completed",` + repo + `,"workflow_run":{}}`, route.Change{Queue: true, Main: true}, false}, // branch unknown: main too
		{"push", `{"ref":"refs/heads/main",` + repo + `}`, route.Change{Queue: true, Main: true}, false},
		{"push", `{"ref":"refs/heads/feature",` + repo + `}`, route.Change{}, false},
	} {
		var p webhookPayload
		if err := json.Unmarshal([]byte(c.body), &p); err != nil {
			t.Fatal(err)
		}
		got := snapshotChange(c.event, &p, []byte(c.body))
		pull := got.Pull
		got.Pull = nil
		if got != c.want || (pull != nil) != c.pull {
			t.Errorf("%s %s: %+v (pull %v), want %+v (pull %v)", c.event, c.body, got, pull != nil, c.want, c.pull)
			continue
		}
		if pull != nil && (pull.Number != 4 || pull.HeadSHA != "abc") {
			t.Errorf("%s: carried %+v, want #4 at abc", c.event, pull)
		}
		if pull != nil && pull.State == "open" && !slices.Equal(pull.Closes, []int{12}) {
			t.Errorf("%s: carried closes %v, want [12]", c.event, pull.Closes)
		}
	}
}
