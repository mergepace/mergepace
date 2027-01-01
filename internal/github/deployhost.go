package github

import (
	"context"
	"encoding/json"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/deploy"
)

// DeployHost reads the deploy fact (internal/deploy) from GitHub:
// deployments and their newest status, or a deploy workflow's runs, and a
// commit's CI (its GitHub Actions runs without the deploys, or, without
// any, other CI's checks and statuses).
type DeployHost struct {
	Client *Client
	// Skip is the check run name that is Mergepace's own, never CI.
	Skip string
}

const (
	// deployStatusReads bounds the deployments of a commit whose result is
	// read in one check (the newest of each environment).
	deployStatusReads = 10
	// deployCommitReads is how many of a commit's deployments are listed, so
	// the environment that counts isn't pushed out by previews.
	deployCommitReads = deploy.MaxDeploys
	// deployCommitRuns is the most CI runs of a commit read.
	deployCommitRuns = 100
	// deployLinkRuns is the most runs searched for the job a deployment's
	// check-run link names.
	deployLinkRuns = 10
	// deployStartReads is how many of the newest deployments are read to
	// tell how deploys start.
	deployStartReads = 5
)

var (
	_ deploy.Host    = DeployHost{}
	_ deploy.Starter = DeployHost{}
)

// Deploys implements deploy.Host. With workflow set, its runs that didn't
// skip are the deploys (a workflow that runs on every push and deploys only
// sometimes ends skipped otherwise); else the deployments of branch (by
// ref) or of head, so previews of other branches don't count.
func (g DeployHost) Deploys(ctx context.Context, repo, branch, head, workflow string) ([]deploy.Seen, error) {
	owner, name, _ := strings.Cut(repo, "/")
	var out []deploy.Seen
	if workflow != "" {
		runs, err := g.Client.WorkflowRuns(ctx, owner, name, workflow, branch, deploy.MaxDeploys)
		if err != nil {
			return nil, err
		}
		for _, r := range runs {
			if r.Status == "completed" && r.Conclusion == "skipped" {
				continue // it didn't deploy
			}
			out = append(out, deploy.Seen{Commit: r.HeadSHA, At: r.CreatedAt, Done: r.Status == "completed", OK: r.Status == "completed" && r.Conclusion == "success"})
		}
		return out, nil
	}
	ds, branchEnvs, err := g.branchDeployments(ctx, owner, name, branch, head)
	if err != nil {
		return nil, err
	}
	reads := 0
	read := map[string]bool{}
	for _, d := range ds {
		onBranch := d.Ref == branch || d.Ref == "refs/heads/"+branch
		// The head commit counts in the environments the branch deploys
		// to, not in a preview's or another environment's.
		ofHead := head != "" && strings.EqualFold(d.SHA, head) && (onBranch || branchEnvs[d.Environment])
		if !ofHead && !onBranch {
			continue
		}
		seen := deploy.Seen{Commit: d.SHA, At: d.CreatedAt, Environment: d.Environment}
		if ofHead && !read[d.Environment] && reads < deployStatusReads {
			read[d.Environment] = true // newest first: the first of an environment is its latest
			reads++
			st, found, err := g.Client.DeploymentState(ctx, owner, name, d.ID)
			if err != nil {
				return nil, err
			}
			switch {
			case !found:
			case st.State == "success" || st.State == "inactive":
				// inactive: a later deploy to the environment replaced
				// it, so it was deployed.
				seen.Done, seen.OK, seen.URL = true, true, st.EnvironmentURL
			case st.State == "failure" || st.State == "error":
				seen.Done = true
			}
		}
		out = append(out, seen)
	}
	return out, nil
}

// branchDeployments are the newest deployments made for branch (by ref,
// so previews of other pull requests can't push them out of the list) and
// those of head (by sha), newest first, each once; with the environments
// the branch's own deployments went to.
func (g DeployHost) branchDeployments(ctx context.Context, owner, name, branch, head string) ([]Deployment, map[string]bool, error) {
	var all []Deployment
	have := map[int64]bool{}
	envs := map[string]bool{}
	add := func(ds []Deployment, branchOwn bool) {
		for _, d := range ds {
			if branchOwn {
				envs[d.Environment] = true
			}
			if !have[d.ID] {
				have[d.ID] = true
				all = append(all, d)
			}
		}
	}
	for _, ref := range []string{branch, "refs/heads/" + branch} {
		ds, err := g.Client.Deployments(ctx, owner, name, "", ref, deploy.MaxDeploys)
		if err != nil {
			return nil, nil, err
		}
		add(ds, true)
	}
	if head != "" {
		ds, err := g.Client.Deployments(ctx, owner, name, head, "", deployCommitReads)
		if err != nil {
			return nil, nil, err
		}
		add(ds, false)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].CreatedAt.After(all[j].CreatedAt) })
	return all, envs, nil
}

// StartedApart implements deploy.Starter: with workflow set, from its runs
// that didn't skip; else from the GitHub Actions runs that made the newest
// deployStartReads deployments of branch. A deployment nothing links to a
// run could follow the push, so it says no. It is asked again on each check
// while an alert waits; answers that didn't change cost no call (ETag).
func (g DeployHost) StartedApart(ctx context.Context, repo, branch, workflow string) (bool, error) {
	owner, name, _ := strings.Cut(repo, "/")
	if workflow != "" {
		runs, err := g.Client.WorkflowRuns(ctx, owner, name, workflow, branch, deploy.MaxDeploys)
		if err != nil {
			return false, err
		}
		found := false
		for _, r := range runs {
			if r.Status == "completed" && r.Conclusion == "skipped" {
				continue // it didn't deploy
			}
			if !startedApart(r.Event) {
				return false, nil
			}
			found = true
		}
		return found, nil
	}
	ds, _, err := g.branchDeployments(ctx, owner, name, branch, "")
	if err != nil {
		return false, err
	}
	ds = ds[:min(len(ds), deployStartReads)]
	for _, d := range ds {
		event, err := g.deployEvent(ctx, owner, name, d)
		if err != nil || !startedApart(event) {
			return false, err
		}
	}
	return len(ds) > 0, nil
}

// deployEvent is what started the GitHub Actions run that made d; "" when
// no run of its commit is known to have made it.
func (g DeployHost) deployEvent(ctx context.Context, owner, name string, d Deployment) (string, error) {
	st, found, err := g.Client.DeploymentState(ctx, owner, name, d.ID)
	if err != nil || !found || !isCommit(d.SHA) {
		return "", err
	}
	id, _, ok := actionsJob(st.LogURL, owner, name)
	if !ok {
		id, _, ok = actionsJob(st.TargetURL, owner, name)
	}
	if !ok || id == 0 {
		return "", nil
	}
	runs, err := g.Client.CommitRuns(ctx, owner, name, d.SHA, deployCommitRuns)
	if err != nil {
		return "", err
	}
	for _, r := range runs {
		if r.ID == id {
			return r.Event, nil
		}
	}
	return "", nil
}

// startedApart says whether event, what started a run, is a timer or a
// person (or a tool in their place), not a push or what follows one.
func startedApart(event string) bool {
	return event == "schedule" || event == "workflow_dispatch"
}

// CIPassed implements deploy.Host. The deploy is never CI: with workflow
// set, its runs are left out; else a run that made a deployment of commit
// (its status links the run's job) is judged by its other jobs, leaving
// out the deploy jobs and the jobs that haven't started (they wait on the
// deploy), and a run linked without a job is left out. So a deploy that
// fails, is queued or waits for an approval still lets CI pass. Other runs
// waiting for a person (an environment's approval) aren't CI to come.
func (g DeployHost) CIPassed(ctx context.Context, repo, commit, workflow string) (time.Time, error) {
	owner, name, _ := strings.Cut(repo, "/")
	runs, err := g.Client.CommitRuns(ctx, owner, name, commit, deployCommitRuns)
	if err != nil {
		return time.Time{}, err
	}
	var deployJobs map[int64]map[int64]bool
	var loose map[int64]bool
	if workflow == "" && len(runs) > 0 {
		if deployJobs, loose, err = g.deployJobs(ctx, owner, name, commit); err != nil {
			return time.Time{}, err
		}
	}
	// A deploy linked by its check run's page names a job, not its run:
	// find the run that has that job (a bounded number of runs are read).
	for i, r := range runs {
		if len(loose) == 0 || i >= deployLinkRuns {
			break
		}
		if _, ok := deployJobs[r.ID]; ok {
			continue
		}
		jobs, _, err := g.Client.RunJobs(ctx, owner, name, r.ID, r.RunAttempt)
		if err != nil {
			return time.Time{}, err
		}
		for _, j := range jobs {
			if loose[j.ID] {
				if deployJobs == nil {
					deployJobs = map[int64]map[int64]bool{}
				}
				if deployJobs[r.ID] == nil {
					deployJobs[r.ID] = map[int64]bool{}
				}
				deployJobs[r.ID][j.ID] = true
			}
		}
	}
	var rs []deploy.Result
	for _, r := range runs {
		if workflow != "" && path.Base(r.Path) == workflow {
			continue // the deploy itself isn't CI
		}
		if jobs, ok := deployJobs[r.ID]; ok {
			got, err := g.jobResults(ctx, owner, name, r.ID, r.RunAttempt, jobs)
			if err != nil {
				return time.Time{}, err
			}
			rs = append(rs, got...)
			continue
		}
		switch r.Status {
		case "waiting", "pending", "requested", "action_required":
			continue // waits for a person (an environment's approval), not CI to come
		}
		rs = append(rs, deploy.Result{Done: r.Status == "completed", OK: passedConclusion(r.Conclusion), At: r.UpdatedAt})
	}
	if len(rs) == 0 {
		other, err := g.Client.CommitResults(ctx, owner, name, commit, g.Skip)
		if err != nil {
			return time.Time{}, err
		}
		for _, r := range other {
			rs = append(rs, deploy.Result{Done: r.Conclusion != "", OK: passedConclusion(r.Conclusion), At: r.UpdatedAt})
		}
	}
	return deploy.PassedAt(rs), nil
}

// deployJobs are the GitHub Actions runs that made a deployment of commit
// (its newest deployment of each environment, up to deployStatusReads), each with the job IDs
// that deployed; an empty set when the link names the run but no job. Jobs
// named by a check-run link alone (no run) come back as loose.
func (g DeployHost) deployJobs(ctx context.Context, owner, name, commit string) (byRun map[int64]map[int64]bool, loose map[int64]bool, err error) {
	ds, err := g.Client.Deployments(ctx, owner, name, commit, "", deployCommitReads)
	if err != nil {
		return nil, nil, err
	}
	out := map[int64]map[int64]bool{}
	loose = map[int64]bool{}
	read := map[string]bool{}
	for _, d := range ds {
		if len(read) == deployStatusReads {
			break
		}
		// The newest deployment of each environment, so previews of the
		// commit don't push the production one out.
		if !strings.EqualFold(d.SHA, commit) || read[d.Environment] {
			continue
		}
		read[d.Environment] = true
		st, found, err := g.Client.DeploymentState(ctx, owner, name, d.ID)
		if err != nil {
			return nil, nil, err
		}
		if !found {
			continue
		}
		for _, u := range []string{st.LogURL, st.TargetURL} {
			run, job, ok := actionsJob(u, owner, name)
			if !ok {
				continue
			}
			if run == 0 {
				loose[job] = true
				break
			}
			if out[run] == nil {
				out[run] = map[int64]bool{}
			}
			if job != 0 {
				out[run][job] = true
			}
			break
		}
	}
	return out, loose, nil
}

// jobResults are run id's CI results without the deploy jobs. A job that
// hasn't started counts as CI still to come, wherever it is in the list: the
// list's order isn't the order of the jobs' needs, and the API doesn't say
// which job needs which, so a job that may wait on the deploy can't be told
// from one that doesn't. That errs towards "CI hasn't passed yet": no alert
// early. With no deploy job known (deployed empty), none. A run with more
// jobs than one page reads as still running.
func (g DeployHost) jobResults(ctx context.Context, owner, name string, id int64, attempt int, deployed map[int64]bool) ([]deploy.Result, error) {
	if len(deployed) == 0 {
		return nil, nil
	}
	jobs, all, err := g.Client.RunJobs(ctx, owner, name, id, attempt)
	if err != nil {
		return nil, err
	}
	if !all {
		return []deploy.Result{{}}, nil
	}
	var out []deploy.Result
	for _, j := range jobs {
		if deployed[j.ID] {
			continue
		}
		out = append(out, deploy.Result{Done: j.Status == "completed", OK: passedConclusion(j.Conclusion), At: j.CompletedAt})
	}
	return out, nil
}

// actionsJobPath is a GitHub Actions run's (or job's) page:
// /<owner>/<name>/actions/runs/<run>[/job/<job>], or the job's check-run
// page, /<owner>/<name>/runs/<job> (an Actions job is a check run, with
// the same ID).
var actionsJobPath = regexp.MustCompile(`^/([^/]+)/([^/]+)/(?:actions/runs/([0-9]{1,19})(?:/job/([0-9]{1,19}))?|runs/([0-9]{1,19}))/?$`)

// actionsJob reads the run and job IDs from u, a page of owner/name's
// GitHub Actions run or job (job 0 when it names only the run; run 0 when
// it names a job by its check-run page, which doesn't say the run). The link
// is the deployer's text: only this repository's run pages count.
func actionsJob(u, owner, name string) (run, job int64, ok bool) {
	i := strings.Index(u, "://")
	if i < 0 {
		return 0, 0, false
	}
	rest := u[i+3:]
	slash := strings.IndexByte(rest, '/')
	if slash < 0 {
		return 0, 0, false
	}
	p := rest[slash:]
	if q := strings.IndexAny(p, "?#"); q >= 0 {
		p = p[:q]
	}
	m := actionsJobPath.FindStringSubmatch(p)
	if m == nil || !strings.EqualFold(m[1], owner) || !strings.EqualFold(m[2], name) {
		return 0, 0, false
	}
	if m[5] != "" {
		job, err := strconv.ParseInt(m[5], 10, 64)
		if err != nil || job <= 0 {
			return 0, 0, false
		}
		return 0, job, true
	}
	run, err := strconv.ParseInt(m[3], 10, 64)
	if err != nil || run <= 0 {
		return 0, 0, false
	}
	if m[4] != "" {
		if job, err = strconv.ParseInt(m[4], 10, 64); err != nil {
			return 0, 0, false
		}
	}
	return run, job, true
}

// passedConclusion: a finished CI result that didn't fail.
func passedConclusion(c string) bool {
	return c == "success" || c == "neutral" || c == "skipped"
}

// PreviewSource names the previews read from GitHub's deployments.
const PreviewSource = "github-deployments"

// deploymentStatusEvent is what PreviewOfStatus reads of a deployment_status
// delivery.
type deploymentStatusEvent struct {
	Status *struct {
		State          string `json:"state"`
		EnvironmentURL string `json:"environment_url"`
	} `json:"deployment_status"`
	Deployment *struct {
		SHA         string `json:"sha"`
		Environment string `json:"environment"`
		Production  bool   `json:"production_environment"`
	} `json:"deployment"`
}

// PreviewOfStatus reads a deployment_status delivery's body as a preview
// report (docs/design/kinds/tryit.md, "How it gets a running app"): the
// deployment's exact commit and, once it succeeded, its environment's
// address. ok is false for anything that is no preview: a body without a
// deployment, a deploy to a production environment (never a test app), and
// states that say nothing new (inactive: a later deploy replaced it). Only
// the environment's address counts, never the status's link to its logs.
// The text is outside text: deploy.From checks it before anything is saved.
func PreviewOfStatus(body []byte) (deploy.Report, bool) {
	var ev deploymentStatusEvent
	if err := json.Unmarshal(body, &ev); err != nil || ev.Status == nil || ev.Deployment == nil || ev.Deployment.Production {
		return deploy.Report{}, false
	}
	r := deploy.Report{Commit: ev.Deployment.SHA, Environment: ev.Deployment.Environment}
	switch ev.Status.State {
	case "success":
		r.State, r.URL = deploy.PreviewReady, ev.Status.EnvironmentURL
	case "pending", "queued", "in_progress":
		r.State = deploy.PreviewBuilding
	case "failure", "error":
		r.State = deploy.PreviewFailed
	default:
		return deploy.Report{}, false
	}
	return r, true
}
