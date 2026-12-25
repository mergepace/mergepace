package github

import (
	"context"
	"testing"
)

// wantStartedApart checks what g says of main's deploys, by workflow.
func wantStartedApart(t *testing.T, g DeployHost, workflow string) func(name string, want bool) {
	return func(name string, want bool) {
		t.Helper()
		got, err := g.StartedApart(context.Background(), "acme/app", "main", workflow)
		if err != nil || got != want {
			t.Errorf("%s: %v %v, want %v", name, got, err, want)
		}
	}
}

// #1265: deploys start apart from the push only when every one of the
// newest was started by a timer or by hand; one the push started, or one
// whose start isn't known, says no.
func TestDeployHostStartedApartByDeployments(t *testing.T) {
	t.Parallel()
	const runs = "/repos/acme/app/actions/runs"
	g, set := deployGitHub(t, map[string]string{
		"/repos/acme/app/deployments?ref=main": `[
			{"id":1,"sha":"abc1234","ref":"main","environment":"production","created_at":"2026-12-25T15:35:00Z"},
			{"id":2,"sha":"abc1234","ref":"main","environment":"production","created_at":"2026-12-25T12:53:00Z"}]`,
		"/repos/acme/app/deployments?ref=refs/heads/main": `[]`,
		"/repos/acme/app/deployments/1/statuses":          `[{"state":"success","log_url":"https://github.com/acme/app/actions/runs/11/job/110"}]`,
		"/repos/acme/app/deployments/2/statuses":          `[{"state":"inactive","target_url":"https://github.com/acme/app/actions/runs/12/job/120"}]`,
		runs: `{"workflow_runs":[
			{"id":11,"head_sha":"abc1234","event":"workflow_dispatch"},
			{"id":12,"head_sha":"abc1234","event":"schedule"}]}`,
	})
	check := wantStartedApart(t, g, "")
	check("a timer and by hand", true)
	set(runs, `{"workflow_runs":[
		{"id":11,"head_sha":"abc1234","event":"workflow_dispatch"},
		{"id":12,"head_sha":"abc1234","event":"push"}]}`)
	check("one by the push", false)
	set(runs, `{"workflow_runs":[{"id":11,"head_sha":"abc1234","event":"workflow_dispatch"}]}`)
	check("a run that isn't listed", false)
	set("/repos/acme/app/deployments/2/statuses", `[{"state":"success","log_url":"https://ci.example.com/7"}]`)
	check("made by something else", false)
	set("/repos/acme/app/deployments/2/statuses", `[]`)
	check("no status yet", false)
	set("/repos/acme/app/deployments?ref=main", `[]`)
	check("no deploys", false)
}

func TestDeployHostStartedApartByWorkflow(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/app/actions/workflows/deploy.yml/runs"
	g, set := deployGitHub(t, map[string]string{path: `{"workflow_runs":[
		{"id":3,"event":"push","status":"completed","conclusion":"skipped"},
		{"id":2,"event":"schedule","status":"in_progress"},
		{"id":1,"event":"workflow_dispatch","status":"completed","conclusion":"success"}]}`})
	check := wantStartedApart(t, g, "deploy.yml")
	check("a timer and by hand, the push's run skipped", true)
	set(path, `{"workflow_runs":[
		{"id":2,"event":"workflow_dispatch","status":"completed","conclusion":"success"},
		{"id":1,"event":"push","status":"completed","conclusion":"success"}]}`)
	check("one by the push", false)
	set(path, `{"workflow_runs":[{"id":2,"event":"workflow_run","status":"completed","conclusion":"success"}]}`)
	check("after another workflow", false)
	set(path, `{"workflow_runs":[]}`)
	check("no runs", false)
}
