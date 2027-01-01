package github

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/deploy"
)

// deployGitHub answers the deploy fact's reads from answers, by path
// (with "?sha" added for a commit's deployments).
func deployGitHub(t *testing.T, answers map[string]string) (DeployHost, func(path, body string)) {
	t.Helper()
	var mu sync.Mutex
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		key := r.URL.Path
		if r.URL.Query().Get("sha") != "" {
			key += "?sha"
		}
		// A read by ref may have its own answer ("?ref=<ref>").
		body, ok := answers[key+"?ref="+r.URL.Query().Get("ref")]
		if !ok {
			body, ok = answers[key]
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	set := func(path, body string) {
		mu.Lock()
		defer mu.Unlock()
		answers[path] = body
	}
	return DeployHost{Client: &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}, Skip: "Mergepace merge rules"}, set
}

// DeployHost reads GitHub: deployments of the default branch (not
// previews), the newest commit's results, a deploy workflow's runs (not
// the skipped ones); a commit's CI from Actions without the deploy
// workflow and runs waiting for a person, else from other CI.
func TestDeployHost(t *testing.T) {
	t.Parallel()
	g, set := deployGitHub(t, map[string]string{
		"/repos/acme/app/deployments": `[
			{"id":1,"sha":"abc1234","ref":"main","environment":"production","created_at":"2026-11-19T09:00:00Z"},
			{"id":2,"sha":"fff0000","ref":"feature","environment":"preview","created_at":"2026-11-19T08:00:00Z"},
			{"id":3,"sha":"eee0000","ref":"refs/heads/main","environment":"production","created_at":"2026-11-18T08:00:00Z"}]`,
		"/repos/acme/app/deployments?sha":        `[]`,
		"/repos/acme/app/deployments/1/statuses": `[{"state":"inactive","environment_url":"https://app.example.com"}]`,
		"/repos/acme/app/actions/workflows/deploy.yml/runs": `{"workflow_runs":[
			{"id":8,"head_sha":"abc1234","status":"completed","conclusion":"skipped","created_at":"2026-11-19T09:30:00Z"},
			{"id":9,"head_sha":"abc1234","status":"completed","conclusion":"failure","created_at":"2026-11-19T09:00:00Z"}]}`,
		"/repos/acme/app/actions/runs": `{"workflow_runs":[
			{"id":1,"path":".github/workflows/ci.yml","head_sha":"abc1234","status":"completed","conclusion":"success","updated_at":"2026-11-19T09:10:00Z"},
			{"id":2,"path":".github/workflows/deploy.yml","head_sha":"abc1234","status":"in_progress","updated_at":"2026-11-19T09:20:00Z"},
			{"id":3,"path":".github/workflows/release.yml","head_sha":"abc1234","status":"waiting","updated_at":"2026-11-19T09:30:00Z"}]}`,
		"/repos/acme/app/commits/abc1234/status":     `{"sha":"abc1234","statuses":[{"id":3,"state":"success","context":"jenkins","updated_at":"2026-11-19T09:40:00Z"}]}`,
		"/repos/acme/app/commits/abc1234/check-runs": `{"check_runs":[]}`,
	})
	ctx := context.Background()
	seen, err := g.Deploys(ctx, "acme/app", "main", "abc1234", "")
	if err != nil || len(seen) != 2 || !seen[0].Done || !seen[0].OK || seen[0].URL != "https://app.example.com" || seen[1].Commit != "eee0000" || seen[1].Done {
		t.Fatalf("deployments: %+v %v", seen, err)
	}
	seen, err = g.Deploys(ctx, "acme/app", "main", "abc1234", "deploy.yml")
	if err != nil || len(seen) != 1 || !seen[0].Done || seen[0].OK || !seen[0].At.Equal(time.Date(2026, 11, 19, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("deploy workflow (skipped run left out): %+v %v", seen, err)
	}
	// Without deploy.workflow, and no deployment linking it, the running
	// deploy workflow is CI still running.
	if at, err := g.CIPassed(ctx, "acme/app", "abc1234", ""); err != nil || !at.IsZero() {
		t.Fatalf("CI with the deploy running: %v %v", at, err)
	}
	// Named as the deploy workflow it isn't CI; the run waiting for a
	// person isn't either.
	at, err := g.CIPassed(ctx, "acme/app", "abc1234", "deploy.yml")
	if err != nil || !at.Equal(time.Date(2026, 11, 19, 9, 10, 0, 0, time.UTC)) {
		t.Fatalf("CI without the deploy: %v %v", at, err)
	}
	// No Actions runs: other CI's statuses count.
	set("/repos/acme/app/actions/runs", `{"workflow_runs":[]}`)
	at, err = g.CIPassed(ctx, "acme/app", "abc1234", "")
	if err != nil || !at.Equal(time.Date(2026, 11, 19, 9, 40, 0, 0, time.UTC)) {
		t.Fatalf("other CI: %v %v", at, err)
	}
}

// #2895 review: with no deploy.workflow, the deploy job in the CI run
// failed (and a later job skipped), and a workflow_run deploy on the same
// commit waits for an approval: CI passed, at its last finished non-deploy
// job, so the deploy_missing clock starts.
func TestDeployHostDeployJobsArentCI(t *testing.T) {
	t.Parallel()
	g, set := deployGitHub(t, map[string]string{
		"/repos/acme/app/actions/runs": `{"workflow_runs":[
			{"id":1,"path":".github/workflows/ci.yml","head_sha":"abc1234","status":"completed","conclusion":"failure","updated_at":"2026-11-19T09:20:00Z"},
			{"id":2,"path":".github/workflows/deploy.yml","head_sha":"abc1234","status":"waiting","updated_at":"2026-11-19T09:30:00Z"}]}`,
		"/repos/acme/app/deployments?sha": `[
			{"id":5,"sha":"abc1234","ref":"main","environment":"production"},
			{"id":6,"sha":"abc1234","ref":"abc1234","environment":"staging"}]`,
		"/repos/acme/app/deployments/5/statuses": `[{"state":"failure","log_url":"https://github.com/acme/app/actions/runs/1/job/12"}]`,
		"/repos/acme/app/deployments/6/statuses": `[{"state":"waiting","target_url":"https://github.com/acme/app/actions/runs/2/job/21?pr=1"}]`,
		"/repos/acme/app/actions/runs/1/jobs": `{"total_count":3,"jobs":[
			{"id":11,"status":"completed","conclusion":"success","completed_at":"2026-11-19T09:10:00Z"},
			{"id":12,"status":"completed","conclusion":"failure","completed_at":"2026-11-19T09:18:00Z"},
			{"id":13,"status":"completed","conclusion":"skipped","completed_at":"2026-11-19T09:12:00Z"}]}`,
		"/repos/acme/app/actions/runs/2/jobs": `{"total_count":2,"jobs":[
			{"id":20,"status":"completed","conclusion":"success","completed_at":"2026-11-19T09:05:00Z"},
			{"id":21,"status":"waiting"}]}`,
	})
	ctx := context.Background()
	at, err := g.CIPassed(ctx, "acme/app", "abc1234", "")
	if err != nil || !at.Equal(time.Date(2026, 11, 19, 9, 12, 0, 0, time.UTC)) {
		t.Fatalf("CI with the deploy failed and waiting: %v %v", at, err)
	}
	// A real test job that failed still fails CI.
	set("/repos/acme/app/actions/runs/1/jobs", `{"total_count":2,"jobs":[
		{"id":11,"status":"completed","conclusion":"failure","completed_at":"2026-11-19T09:10:00Z"},
		{"id":12,"status":"completed","conclusion":"failure","completed_at":"2026-11-19T09:18:00Z"}]}`)
	if at, err := g.CIPassed(ctx, "acme/app", "abc1234", ""); err != nil || !at.IsZero() {
		t.Fatalf("failed test job: %v %v", at, err)
	}
	// More jobs than one page: read as still running.
	set("/repos/acme/app/actions/runs/1/jobs", `{"total_count":500,"jobs":[{"id":11,"status":"completed","conclusion":"success","completed_at":"2026-11-19T09:10:00Z"}]}`)
	if at, err := g.CIPassed(ctx, "acme/app", "abc1234", ""); err != nil || !at.IsZero() {
		t.Fatalf("jobs not all read: %v %v", at, err)
	}
	// A link to another repository's run doesn't make a run a deploy.
	set("/repos/acme/app/actions/runs/1/jobs", `{"total_count":1,"jobs":[{"id":11,"status":"completed","conclusion":"success","completed_at":"2026-11-19T09:10:00Z"}]}`)
	set("/repos/acme/app/deployments/5/statuses", `[{"state":"failure","log_url":"https://github.com/other/app/actions/runs/1/job/12"}]`)
	if at, err := g.CIPassed(ctx, "acme/app", "abc1234", ""); err != nil || !at.IsZero() {
		t.Fatalf("another repository's link: %v %v", at, err)
	}
}

func TestActionsJob(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		u        string
		run, job int64
		ok       bool
	}{
		{"https://github.com/acme/app/actions/runs/1/job/12", 1, 12, true},
		{"https://ghe.example.com/Acme/App/actions/runs/7", 7, 0, true},
		{"https://github.com/acme/app/actions/runs/7/job/9?check_suite_focus=true#step", 7, 9, true},
		{"https://github.com/acme/other/actions/runs/1/job/12", 0, 0, false},
		{"https://github.com/acme/app/runs/12?check_suite_focus=true", 0, 12, true},
		{"https://github.com/acme/other/runs/12", 0, 0, false},
		{"https://github.com/acme/app/runs/x", 0, 0, false},
		{"https://github.com/acme/app/commit/abc/checks", 0, 0, false},
		{"https://github.com/acme/app/actions/runs/x", 0, 0, false},
		{"/acme/app/actions/runs/1", 0, 0, false},
		{"", 0, 0, false},
	} {
		run, job, ok := actionsJob(c.u, "acme", "app")
		if run != c.run || job != c.job || ok != c.ok {
			t.Errorf("%q: %d %d %v", c.u, run, job, ok)
		}
	}
}

// #2913 items 1 and 2: the deployments are asked by the branch (so previews
// of other pull requests can't push main's out of the newest 30), and the
// head commit's deployment counts only in an environment the branch deploys
// to: a preview of that commit doesn't mark main as deployed.
func TestDeployHostByBranchAndEnvironment(t *testing.T) {
	t.Parallel()
	g, set := deployGitHub(t, map[string]string{
		"/repos/acme/app/deployments?ref=main": `[
			{"id":1,"sha":"eee0000","ref":"main","environment":"production","created_at":"2026-11-18T08:00:00Z"}]`,
		"/repos/acme/app/deployments?ref=refs/heads/main": `[]`,
		// What the repository has at all (not read by ref): previews only.
		"/repos/acme/app/deployments": `[
			{"id":9,"sha":"fff0000","ref":"feature","environment":"preview","created_at":"2026-11-19T08:00:00Z"}]`,
		"/repos/acme/app/deployments?sha": `[
			{"id":4,"sha":"abc1234","ref":"abc1234","environment":"preview","created_at":"2026-11-19T09:00:00Z"}]`,
		"/repos/acme/app/deployments/4/statuses": `[{"state":"success","environment_url":"https://pr-1.example.com"}]`,
		"/repos/acme/app/deployments/1/statuses": `[{"state":"success"}]`,
	})
	ctx := context.Background()
	seen, err := g.Deploys(ctx, "acme/app", "main", "abc1234", "")
	if err != nil || len(seen) != 1 || seen[0].Commit != "eee0000" {
		t.Fatalf("main's deploy was lost or a preview counted: %+v %v", seen, err)
	}
	// The same commit deployed to an environment main deploys to counts.
	set("/repos/acme/app/deployments?sha", `[
		{"id":4,"sha":"abc1234","ref":"abc1234","environment":"preview","created_at":"2026-11-19T09:00:00Z"},
		{"id":5,"sha":"abc1234","ref":"abc1234","environment":"production","created_at":"2026-11-19T09:10:00Z"}]`)
	set("/repos/acme/app/deployments/5/statuses", `[{"state":"success","environment_url":"https://app.example.com"}]`)
	seen, err = g.Deploys(ctx, "acme/app", "main", "abc1234", "")
	if err != nil || len(seen) != 2 || seen[0].Commit != "abc1234" || seen[0].Environment != "production" || !seen[0].OK || seen[0].URL != "https://app.example.com" {
		t.Fatalf("deploy to main's environment: %+v %v", seen, err)
	}
}

// #2913 item 3: a test job still queued is CI to come (CI hasn't passed),
// wherever it is in the jobs list (#2959).
func TestDeployHostQueuedTestJob(t *testing.T) {
	t.Parallel()
	g, set := deployGitHub(t, map[string]string{
		"/repos/acme/app/actions/runs": `{"workflow_runs":[
			{"id":1,"path":".github/workflows/ci.yml","head_sha":"abc1234","status":"in_progress","updated_at":"2026-11-19T09:20:00Z"}]}`,
		"/repos/acme/app/deployments?sha":        `[{"id":5,"sha":"abc1234","ref":"main","environment":"production"}]`,
		"/repos/acme/app/deployments/5/statuses": `[{"state":"queued","log_url":"https://github.com/acme/app/actions/runs/1/job/13"}]`,
		"/repos/acme/app/actions/runs/1/jobs": `{"total_count":3,"jobs":[
			{"id":11,"status":"completed","conclusion":"success","completed_at":"2026-11-19T09:10:00Z"},
			{"id":12,"status":"queued"},
			{"id":13,"status":"queued"}]}`,
	})
	ctx := context.Background()
	if at, err := g.CIPassed(ctx, "acme/app", "abc1234", ""); err != nil || !at.IsZero() {
		t.Fatalf("a test job still queued: %v %v", at, err)
	}
	set("/repos/acme/app/actions/runs/1/jobs", `{"total_count":3,"jobs":[
		{"id":11,"status":"completed","conclusion":"success","completed_at":"2026-11-19T09:10:00Z"},
		{"id":12,"status":"completed","conclusion":"success","completed_at":"2026-11-19T09:15:00Z"},
		{"id":13,"status":"queued"}]}`)
	if at, err := g.CIPassed(ctx, "acme/app", "abc1234", ""); err != nil || !at.Equal(time.Date(2026, 11, 19, 9, 15, 0, 0, time.UTC)) {
		t.Fatalf("only the deploy job queued: %v %v", at, err)
	}
}

// #2913 item 4: a deployment status that links the deploy job's check-run
// page (/<owner>/<repo>/runs/<job>) still marks that job as the deploy, so
// its failure doesn't fail CI.
func TestDeployHostCheckRunLink(t *testing.T) {
	t.Parallel()
	g, _ := deployGitHub(t, map[string]string{
		"/repos/acme/app/actions/runs": `{"workflow_runs":[
			{"id":1,"path":".github/workflows/ci.yml","head_sha":"abc1234","status":"completed","conclusion":"failure","updated_at":"2026-11-19T09:20:00Z"}]}`,
		"/repos/acme/app/deployments?sha":        `[{"id":5,"sha":"abc1234","ref":"main","environment":"production"}]`,
		"/repos/acme/app/deployments/5/statuses": `[{"state":"failure","target_url":"https://github.com/acme/app/runs/12?check_suite_focus=true"}]`,
		"/repos/acme/app/actions/runs/1/jobs": `{"total_count":2,"jobs":[
			{"id":11,"status":"completed","conclusion":"success","completed_at":"2026-11-19T09:10:00Z"},
			{"id":12,"status":"completed","conclusion":"failure","completed_at":"2026-11-19T09:18:00Z"}]}`,
	})
	at, err := g.CIPassed(context.Background(), "acme/app", "abc1234", "")
	if err != nil || !at.Equal(time.Date(2026, 11, 19, 9, 10, 0, 0, time.UTC)) {
		t.Fatalf("failed deploy linked by its check run: %v %v", at, err)
	}
}

// #2913 item 5: a deployment waiting for approval, whose status has no job
// link, doesn't stop CI from passing: the hour starts.
func TestDeployHostWaitingDeploymentWithoutLink(t *testing.T) {
	t.Parallel()
	g, _ := deployGitHub(t, map[string]string{
		"/repos/acme/app/actions/runs": `{"workflow_runs":[
			{"id":1,"path":".github/workflows/ci.yml","head_sha":"abc1234","status":"completed","conclusion":"success","updated_at":"2026-11-19T09:10:00Z"},
			{"id":2,"path":".github/workflows/deploy.yml","head_sha":"abc1234","status":"waiting","updated_at":"2026-11-19T09:30:00Z"}]}`,
		"/repos/acme/app/deployments?sha":        `[{"id":6,"sha":"abc1234","ref":"main","environment":"production"}]`,
		"/repos/acme/app/deployments/6/statuses": `[{"state":"waiting"}]`,
	})
	at, err := g.CIPassed(context.Background(), "acme/app", "abc1234", "")
	if err != nil || !at.Equal(time.Date(2026, 11, 19, 9, 10, 0, 0, time.UTC)) {
		t.Fatalf("waiting deployment without a link: %v %v", at, err)
	}
}

// #2959 item 1: a production deployment behind more than 3 previews of the
// same commit is still found, and its result read.
func TestDeployHostProductionBehindManyDeployments(t *testing.T) {
	t.Parallel()
	g, _ := deployGitHub(t, map[string]string{
		"/repos/acme/app/deployments?ref=main":            `[]`,
		"/repos/acme/app/deployments?ref=refs/heads/main": `[]`,
		"/repos/acme/app/deployments?sha": `[
			{"id":11,"sha":"abc1234","ref":"abc1234","environment":"preview-1","created_at":"2026-11-19T09:50:00Z"},
			{"id":12,"sha":"abc1234","ref":"abc1234","environment":"preview-2","created_at":"2026-11-19T09:40:00Z"},
			{"id":13,"sha":"abc1234","ref":"abc1234","environment":"preview-3","created_at":"2026-11-19T09:30:00Z"},
			{"id":14,"sha":"abc1234","ref":"abc1234","environment":"preview-4","created_at":"2026-11-19T09:20:00Z"},
			{"id":15,"sha":"abc1234","ref":"main","environment":"production","created_at":"2026-11-19T09:10:00Z"}]`,
		"/repos/acme/app/deployments/15/statuses": `[{"state":"success","environment_url":"https://app.example.com"}]`,
	})
	// The by-ref reads are empty, so the environment of main comes from the
	// commit's own production deployment.
	seen, err := g.Deploys(context.Background(), "acme/app", "main", "abc1234", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range seen {
		if s.Environment == "production" && s.OK && s.URL == "https://app.example.com" {
			return
		}
	}
	t.Fatalf("production behind 4 previews was lost: %+v", seen)
}

// #2959 item 1, CI side: with 5 deployments of the commit, the production
// one is still found as the deploy job, so its failure isn't CI's.
func TestDeployHostDeployJobBehindManyDeployments(t *testing.T) {
	t.Parallel()
	g, _ := deployGitHub(t, map[string]string{
		"/repos/acme/app/actions/runs": `{"workflow_runs":[
			{"id":1,"path":".github/workflows/ci.yml","head_sha":"abc1234","status":"completed","conclusion":"failure","updated_at":"2026-11-19T09:20:00Z"}]}`,
		"/repos/acme/app/deployments?sha": `[
			{"id":11,"sha":"abc1234","environment":"preview-1"},{"id":12,"sha":"abc1234","environment":"preview-2"},
			{"id":13,"sha":"abc1234","environment":"preview-3"},{"id":14,"sha":"abc1234","environment":"preview-4"},
			{"id":15,"sha":"abc1234","environment":"production"}]`,
		"/repos/acme/app/deployments/15/statuses": `[{"state":"failure","log_url":"https://github.com/acme/app/actions/runs/1/job/12"}]`,
		"/repos/acme/app/actions/runs/1/jobs": `{"total_count":2,"jobs":[
			{"id":11,"status":"completed","conclusion":"success","completed_at":"2026-11-19T09:10:00Z"},
			{"id":12,"status":"completed","conclusion":"failure","completed_at":"2026-11-19T09:18:00Z"}]}`,
	})
	at, err := g.CIPassed(context.Background(), "acme/app", "abc1234", "")
	if err != nil || !at.Equal(time.Date(2026, 11, 19, 9, 10, 0, 0, time.UTC)) {
		t.Fatalf("deploy job behind 4 previews: %v %v", at, err)
	}
}

// #2959 item 2: a job isn't judged "after the deploy" by its place in the
// jobs list.
func TestDeployHostJobOrderDoesntDecide(t *testing.T) {
	t.Parallel()
	g, _ := deployGitHub(t, map[string]string{
		"/repos/acme/app/actions/runs": `{"workflow_runs":[
			{"id":1,"path":".github/workflows/ci.yml","head_sha":"abc1234","status":"in_progress","updated_at":"2026-11-19T09:20:00Z"}]}`,
		"/repos/acme/app/deployments?sha":        `[{"id":5,"sha":"abc1234","ref":"main","environment":"production"}]`,
		"/repos/acme/app/deployments/5/statuses": `[{"state":"success","log_url":"https://github.com/acme/app/actions/runs/1/job/13"}]`,
		"/repos/acme/app/actions/runs/1/jobs": `{"total_count":3,"jobs":[
			{"id":11,"status":"completed","conclusion":"success","completed_at":"2026-11-19T09:10:00Z"},
			{"id":13,"status":"completed","conclusion":"success","completed_at":"2026-11-19T09:12:00Z"},
			{"id":12,"status":"queued"}]}`,
	})
	// Job 12 is listed after the finished deploy job and still queued: it
	// is CI to come, so CI isn't done (list order isn't "needs").
	if at, err := g.CIPassed(context.Background(), "acme/app", "abc1234", ""); err != nil || !at.IsZero() {
		t.Fatalf("a queued job listed before the deploy job: %v %v", at, err)
	}
}

// A deployment_status delivery is a preview of its deployment's exact
// commit: building while it runs, ready at its environment's address once
// it succeeded, failed when it failed. A production deploy, an inactive
// status and a body without a deployment are no preview; the link to the
// logs never counts as the address.
func TestPreviewOfStatus(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a1", 20)
	body := func(state, envURL string, prod bool) string {
		return fmt.Sprintf(`{"action":"created","deployment_status":{"state":%q,"environment_url":%q,"target_url":"https://ci.example.com/logs/1"},
			"deployment":{"sha":%q,"ref":"feature","environment":"pr-7","production_environment":%v}}`, state, envURL, sha, prod)
	}
	cases := []struct {
		name string
		body string
		want deploy.Report
		ok   bool
	}{
		{"success", body("success", "https://pr-7.example.com", false), deploy.Report{Commit: sha, State: deploy.PreviewReady, URL: "https://pr-7.example.com", Environment: "pr-7"}, true},
		{"success, no address", body("success", "", false), deploy.Report{Commit: sha, State: deploy.PreviewReady, Environment: "pr-7"}, true},
		{"in progress", body("in_progress", "", false), deploy.Report{Commit: sha, State: deploy.PreviewBuilding, Environment: "pr-7"}, true},
		{"queued", body("queued", "", false), deploy.Report{Commit: sha, State: deploy.PreviewBuilding, Environment: "pr-7"}, true},
		{"failure", body("failure", "", false), deploy.Report{Commit: sha, State: deploy.PreviewFailed, Environment: "pr-7"}, true},
		{"error", body("error", "", false), deploy.Report{Commit: sha, State: deploy.PreviewFailed, Environment: "pr-7"}, true},
		{"inactive", body("inactive", "https://pr-7.example.com", false), deploy.Report{}, false},
		{"production", body("success", "https://app.example.com", true), deploy.Report{}, false},
		{"no deployment", `{"action":"created","deployment_status":{"state":"success"}}`, deploy.Report{}, false},
		{"not json", `nope`, deploy.Report{}, false},
	}
	for _, c := range cases {
		got, ok := PreviewOfStatus([]byte(c.body))
		if ok != c.ok || got != c.want {
			t.Errorf("%s: %+v %v, want %+v %v", c.name, got, ok, c.want, c.ok)
		}
	}
	// A success without an address is read, and then counts for nothing.
	r, _ := PreviewOfStatus([]byte(body("success", "", false)))
	if _, ok := deploy.From("acme/app", PreviewSource, r, time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)); ok {
		t.Fatal("a finished deploy without an address counted")
	}
}
