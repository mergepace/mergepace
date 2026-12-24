package web

import (
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// #816: CI that failed in a setup step (the code host's own, or one the
// repository names in ci.setup_steps) before any test ran starts no fixer:
// the head is kept with its step, so the dispatcher holds it saying so
// (TestDecideSetupOnlyStartsNoFixer), and Stuck shows the step. The same step not named, or a test that failed
// after it, still starts a fixer.
func TestRepoFactsCIFailingSetupStep(t *testing.T) {
	t.Parallel()
	const (
		disk   = "Run ./.github/actions/check-disk"
		checks = `{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"failure","app":{"id":15368,"slug":"github-actions"}}]}`
		runs   = `{"total_count":1,"workflow_runs":[{"id":5,"status":"completed","conclusion":"failure","run_attempt":1}]}`
	)
	job := func(steps string) string {
		return fmt.Sprintf(`{"status":"completed","conclusion":"failure","started_at":"2026-12-24T10:00:00Z","completed_at":"2026-12-24T10:01:00Z","steps":[%s]}`, steps)
	}
	step := func(name, conclusion string) string {
		return fmt.Sprintf(`{"name":%q,"status":"completed","conclusion":%q}`, name, conclusion)
	}
	ownSetup := job(step("Set up job", "success") + "," + step(disk, "failure") + "," + step("Run go test", "skipped"))
	summary := `{"status":"completed","conclusion":"failure","started_at":"2026-12-24T10:01:10Z","completed_at":"2026-12-24T10:01:20Z","steps":[` + step("All passed", "failure") + `]}`
	for _, c := range []struct {
		name, jobs string
		named      config.SetupSteps
		want       string // the setup step kept; "" starts a fixer
	}{
		{"named step, then the summary job", `{"total_count":2,"jobs":[` + ownSetup + "," + summary + `]}`, config.SetupSteps{disk}, disk},
		{"the same step not named", `{"total_count":2,"jobs":[` + ownSetup + "," + summary + `]}`, nil, ""},
		{"set up job failed", `{"total_count":1,"jobs":[` + job(step("Set up job", "failure")+","+step("Run go test", "skipped")) + `]}`, nil, "Set up job"},
		{"a test ran after the named step", `{"total_count":1,"jobs":[` + job(step(disk, "failure")+","+step("Run go test", "failure")) + `]}`, config.SetupSteps{disk}, ""},
	} {
		h := newDispatchHost(t)
		h.people = true
		h.app.Router.Config.CI.SetupSteps = c.named // before the first read
		h.set(func() {
			h.pulls = []string{agentPull(1, "h1", -time.Hour)}
			h.bodies[1] = "Closes #11"
			h.extra["/repos/acme/app/commits/h1/check-runs"] = checks
			h.extra["runs/h1"] = runs
			h.extra["/repos/acme/app/actions/runs/5/attempts/1/jobs"] = c.jobs
		})
		h.app.keepAnswer(answer(1, "h1", github.ChecksFailing, mergerule.ReviewerAgent, false))
		f := h.facts(t)
		if len(f.CIFailing) != 1 || f.CIFailing[0].SetupStep != c.want {
			t.Fatalf("%s: CI failing %+v, want setup step %q", c.name, f.CIFailing, c.want)
		}
		if p := stuckPR(h); p.SetupStep != c.want {
			t.Fatalf("%s: Stuck sees setup step %q, want %q", c.name, p.SetupStep, c.want)
		}
	}
}
