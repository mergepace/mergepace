package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/pace"
)

// RunFeed keeps each repository's recent CI runs and jobs (#3500): from
// the workflow run and workflow job events (event true, which also notes
// when the newest of each kind arrived), and from the reads that fill it
// when events stop (event false). It is shared by every server copy (the
// database), and keeps each repository's newest FeedRunsKept runs and
// FeedJobsKept jobs. A newer copy of a run or job replaces an older one,
// never the other way round. Repositories are owner/name, any case.
type RunFeed interface {
	SaveRuns(ctx context.Context, repo string, runs []Run, event bool, at time.Time) error
	SaveJobs(ctx context.Context, repo string, jobs []CIJob, event bool, at time.Time) error
	// Runs are repo's kept runs, newest first (by creation).
	Runs(ctx context.Context, repo string) ([]Run, error)
	// Jobs are repo's kept jobs of the runs runIDs, any attempt.
	Jobs(ctx context.Context, repo string, runIDs []int64) ([]CIJob, error)
	// LastEvents is when repo's newest workflow run and workflow job
	// events arrived (zero for none).
	LastEvents(ctx context.Context, repo string) (runs, jobs time.Time, err error)
}

// PushFeed is a RunFeed that also keeps the last push to each repository
// branch (NotePush), so every server copy and a restart know of it
// (#3895). It keeps one per branch, the later one, and drops it once a run
// for its head is kept. Without it, each Client keeps its own in memory.
type PushFeed interface {
	RunFeed
	SavePush(ctx context.Context, repo, branch, sha string, at time.Time) error
	// Push is repo's branch's push (an empty sha for none).
	Push(ctx context.Context, repo, branch string) (sha string, at time.Time, err error)
	// DropPush drops repo's branch's push, unless it is of another head.
	DropPush(ctx context.Context, repo, branch, sha string) error
}

// CIJob is a GitHub Actions job as a workflow_job event and the jobs list
// carry it.
type CIJob struct {
	ID          int64      `json:"id"`
	RunID       int64      `json:"run_id"`
	RunAttempt  int        `json:"run_attempt"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	CreatedAt   time.Time  `json:"created_at"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
	// Labels are what the job asks of its runner (runs-on).
	Labels []string `json:"labels"`
}

const (
	// FeedRunsKept and FeedJobsKept are how many of each repository's
	// newest runs and jobs a RunFeed keeps.
	FeedRunsKept = 300
	FeedJobsKept = 3000
	// EventsFresh is how recent a repository's newest event must be for
	// the kept runs (and, for job times, jobs) to be read instead of
	// GitHub. Once events stop for longer, GitHub is read again (the
	// backstop), as without events.
	EventsFresh = 10 * time.Minute
	// feedFillEvery is how long one read from GitHub fills a kind of
	// answer: past it GitHub is read once again even while events
	// arrive, so a delivery that never came is made up within the hour.
	feedFillEvery = time.Hour
	// maxFeedFills caps the fill times a Client remembers.
	maxFeedFills = 5000
	// defaultFeedWait is how long a read or write of the RunFeed may take; one
	// that takes longer, or fails, reads GitHub as without it.
	defaultFeedWait = 2 * time.Second
)

// KeepRuns makes BranchRuns, RunnerWaits and the deploy fact's
// WorkflowRuns and CommitRuns read feed instead of GitHub
// while the repository's events arrive, and saves their GitHub answers
// into it (#3500). Without it they read GitHub every time.
func (c *Client) KeepRuns(feed RunFeed) {
	c.feedMu.Lock()
	c.feed = feed
	c.feedN++
	c.fills = nil
	c.feedMu.Unlock()
}

// NoteRunEvent keeps run, from a workflow_run event of owner/name, in the
// RunFeed (nothing without one). When it can't be kept, this copy's next
// reads for owner/name ask GitHub.
func (c *Client) NoteRunEvent(ctx context.Context, owner, name string, run Run) error {
	return c.noteRun(ctx, owner, name, run, true)
}

// NoteStaleRunEvent keeps run as NoteRunEvent does, from a delivery too
// old to say events arrive now (a redelivery, #3885): the feed doesn't
// look fresh because of it.
func (c *Client) NoteStaleRunEvent(ctx context.Context, owner, name string, run Run) error {
	return c.noteRun(ctx, owner, name, run, false)
}

func (c *Client) noteRun(ctx context.Context, owner, name string, run Run, fresh bool) error {
	feed := c.runFeed()
	if feed == nil || run.ID == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, c.feedWait())
	defer cancel()
	err := feed.SaveRuns(ctx, owner+"/"+name, []Run{run}, fresh, c.now())
	if err != nil {
		c.forgetFills(owner, name)
	}
	return err
}

// NoteJobEvent keeps job, from a workflow_job event of owner/name, in the
// RunFeed (nothing without one). When it can't be kept, this copy's next
// reads for owner/name ask GitHub.
func (c *Client) NoteJobEvent(ctx context.Context, owner, name string, job CIJob) error {
	return c.noteJob(ctx, owner, name, job, true)
}

// NoteStaleJobEvent keeps job as NoteJobEvent does, from a delivery too
// old to say events arrive now (a redelivery, #3885): the feed doesn't
// look fresh because of it.
func (c *Client) NoteStaleJobEvent(ctx context.Context, owner, name string, job CIJob) error {
	return c.noteJob(ctx, owner, name, job, false)
}

func (c *Client) noteJob(ctx context.Context, owner, name string, job CIJob, fresh bool) error {
	feed := c.runFeed()
	if feed == nil || job.ID == 0 || job.RunID == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, c.feedWait())
	defer cancel()
	err := feed.SaveJobs(ctx, owner+"/"+name, []CIJob{job}, fresh, c.now())
	if err != nil {
		c.forgetFills(owner, name)
	}
	return err
}

func (c *Client) runFeed() RunFeed {
	c.feedMu.Lock()
	defer c.feedMu.Unlock()
	return c.feed
}

// fillKey is the key of a kind of answer's fill time for owner/name.
func fillKey(kind, owner, name string) string {
	return kind + "\n" + strings.ToLower(owner+"/"+name)
}

// feedRuns are owner/name's kept runs, newest first, when they can answer
// kind: GitHub filled them for kind less than reuse ago (the backstop
// reads no more often than that), or less than feedFillEvery ago and the
// repository's workflow run events (and, with jobs, its workflow job
// events) arrived in the last EventsFresh. Otherwise ok is false and
// GitHub is read, as without a feed: no events, events stopped, a fill too
// old, or the feed can't be read.
func (c *Client) feedRuns(ctx context.Context, kind, owner, name string, jobs bool, reuse time.Duration) (runs []Run, ok bool) {
	c.feedMu.Lock()
	feed, filled := c.feed, c.fills[fillKey(kind, owner, name)]
	c.feedMu.Unlock()
	now := c.now()
	if feed == nil || filled.IsZero() || now.Sub(filled) >= feedFillEvery {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, c.feedWait())
	defer cancel()
	repo := owner + "/" + name
	if now.Sub(filled) >= reuse {
		runsAt, jobsAt, err := feed.LastEvents(ctx, repo)
		if err != nil || now.Sub(runsAt) >= EventsFresh || jobs && now.Sub(jobsAt) >= EventsFresh {
			return nil, false
		}
	}
	runs, err := feed.Runs(ctx, repo)
	if err != nil {
		return nil, false
	}
	return runs, true
}

// runsLive reports whether every run of runs that hasn't finished showed
// something in the last EventsFresh: the run changed, or one of its
// attempt's kept jobs was created, started or finished. False when the
// jobs can't be read.
func (c *Client) runsLive(ctx context.Context, owner, name string, runs []Run) bool {
	now := c.now()
	quiet := map[int64]Run{}
	var ids []int64
	for _, r := range runs {
		last := r.UpdatedAt
		if r.RunStartedAt != nil && r.RunStartedAt.After(last) {
			last = *r.RunStartedAt
		}
		if r.Status != "completed" && now.Sub(last) >= EventsFresh {
			quiet[r.ID] = r
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return true
	}
	feed := c.runFeed()
	if feed == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, c.feedWait())
	defer cancel()
	jobs, err := feed.Jobs(ctx, owner+"/"+name, ids)
	if err != nil {
		return false
	}
	for _, j := range jobs {
		r, ok := quiet[j.RunID]
		if !ok || r.RunAttempt != 0 && j.RunAttempt != r.RunAttempt {
			continue
		}
		for _, at := range []*time.Time{&j.CreatedAt, j.StartedAt, j.CompletedAt} {
			if at != nil && now.Sub(*at) < EventsFresh {
				delete(quiet, j.RunID)
			}
		}
	}
	return len(quiet) == 0
}

// forgetFills drops owner/name's fill times, so its next reads ask
// GitHub: a delivery for it couldn't be kept.
func (c *Client) forgetFills(owner, name string) {
	suffix := "\n" + strings.ToLower(owner+"/"+name)
	c.feedMu.Lock()
	defer c.feedMu.Unlock()
	for k := range c.fills {
		if strings.HasSuffix(k, suffix) {
			delete(c.fills, k)
		}
	}
}

// fillFeed saves runs and jobs, read from GitHub for kind, into the
// RunFeed, and notes the fill once both are saved: from then on the kept
// runs answer kind while events arrive.
func (c *Client) fillFeed(ctx context.Context, kind, owner, name string, runs []Run, jobs []CIJob) {
	c.feedMu.Lock()
	feed, n := c.feed, c.feedN
	c.feedMu.Unlock()
	if feed == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, c.feedWait())
	defer cancel()
	repo, now := owner+"/"+name, c.now()
	if err := feed.SaveRuns(ctx, repo, runs, false, now); err != nil {
		return
	}
	if len(jobs) > 0 {
		if err := feed.SaveJobs(ctx, repo, jobs, false, now); err != nil {
			return
		}
	}
	c.feedMu.Lock()
	defer c.feedMu.Unlock()
	if c.feedN != n {
		return // KeepRuns gave another feed meanwhile
	}
	key := fillKey(kind, owner, name)
	if c.fills == nil {
		c.fills = map[string]time.Time{}
	}
	makeRoom(c.fills, key, func(t time.Time) time.Time { return t })
	c.fills[key] = now
}

// maxFeedFillsPerRepo caps one repository's entries in the fill and push
// tables, so many commit fills in one repository can't push out the
// others'.
const maxFeedFillsPerRepo = 200

// makeRoom makes room in m (a fill or push table, keyed by fillKey) for a
// new entry under key. It drops only the oldest entries, never the whole
// table: when key's repository already holds maxFeedFillsPerRepo, its
// oldest goes; when the table holds maxFeedFills, the oldest tenth goes.
// Recently filled repositories keep answering from the table, so a full
// table never sends every repository to GitHub at once. at gives an
// entry's time. An existing key needs no room.
func makeRoom[V any](m map[string]V, key string, at func(V) time.Time) {
	if _, have := m[key]; have {
		return
	}
	repo := key[strings.LastIndex(key, "\n")+1:]
	var mine []string
	for k := range m {
		if strings.HasSuffix(k, "\n"+repo) {
			mine = append(mine, k)
		}
	}
	if len(mine) >= maxFeedFillsPerRepo {
		dropOldest(m, mine, len(mine)-maxFeedFillsPerRepo+1, at)
	}
	if len(m) >= maxFeedFills {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		dropOldest(m, keys, len(m)-maxFeedFills+maxFeedFills/10, at)
	}
}

// dropOldest deletes the n oldest of keys from m.
func dropOldest[V any](m map[string]V, keys []string, n int, at func(V) time.Time) {
	sort.Slice(keys, func(i, j int) bool {
		ti, tj := at(m[keys[i]]), at(m[keys[j]])
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		return keys[i] < keys[j]
	})
	for _, k := range keys[:min(n, len(keys))] {
		delete(m, k)
	}
}

// maxRunJobs is the most jobs RunnerLost reads of a run: one page. A run
// with more is never counted as lost.
const maxRunJobs = 100

// runJob is a run's job as RunnerLost reads it.
type runJob struct {
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Steps      []struct {
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	} `json:"steps"`
}

// RunnerLost reports whether attempt of run runID (0: its latest attempt)
// failed only because its runner was lost: see runnerLost. A run it can't
// read fully (more than one page of jobs) is not lost.
func (c *Client) RunnerLost(ctx context.Context, owner, name string, runID int64, attempt int) (bool, error) {
	var page struct {
		TotalCount int      `json:"total_count"`
		Jobs       []runJob `json:"jobs"`
	}
	if err := c.get(ctx, runJobsPath(owner, name, runID, attempt, maxRunJobs), &page); err != nil {
		return false, err
	}
	if page.TotalCount > len(page.Jobs) {
		return false, nil
	}
	return runnerLost(page.Jobs), nil
}

// runnerLost reports whether jobs, a failed run's, show a lost runner and
// nothing else: every job passed or was skipped, except at least one that
// failed while a step was still running, after at least one step passed,
// with no step failed or stopped. Anything else (a failed, cancelled or
// timed-out step or job, a job not finished, a failed job with no step
// running or none passed) is not a lost runner: main is then broken as for
// any failure.
func runnerLost(jobs []runJob) bool {
	passed := func(conclusion string) bool {
		return conclusion == "success" || conclusion == "skipped" || conclusion == "neutral"
	}
	lost := 0
	for _, j := range jobs {
		if j.Status == "completed" && passed(j.Conclusion) {
			continue
		}
		if j.Status != "completed" || j.Conclusion != "failure" {
			return false
		}
		done, running := 0, 0
		for _, st := range j.Steps {
			switch {
			case st.Status != "completed":
				running++
			case passed(st.Conclusion):
				done++
			default:
				return false // a step failed or was stopped
			}
		}
		if done == 0 || running == 0 {
			return false
		}
		lost++
	}
	return lost > 0
}

// maxWaitRuns is the most runs RunnerWaits reads the jobs of (the newest):
// at most this many calls plus one per read, however busy the repository.
const maxWaitRuns = 20

// RunnerWaits returns the queued and started times of the CI jobs of the
// runs created since the given time, and of older ones that aren't done
// (waitRuns; at most maxWaitRuns runs from GitHub), for the runner wait of
// the pace: a job still waiting has a zero Started. An empty answer means no job was queued then: the wait isn't
// known. Job times come with job results, so it needs no new permission.
// While the repository's workflow run and workflow job events arrive
// (KeepRuns), the times are read from the runs and jobs kept from them,
// with no call to GitHub; without them, GitHub is read at most every
// EventsFresh and the kept answer serves in between.
func (c *Client) RunnerWaits(ctx context.Context, owner, name string, since time.Time) ([]pace.JobWait, error) {
	if all, ok := c.feedRuns(ctx, "waits", owner, name, true, EventsFresh); ok {
		if out, ok := c.feedWaits(ctx, owner, name, all, since); ok {
			return out, nil
		}
	}
	var runs struct {
		WorkflowRuns []Run `json:"workflow_runs"`
	}
	path := repoPath(owner, name) + fmt.Sprintf("/actions/runs?created=%s&per_page=%d", url.QueryEscape(">="+queuedSince(since).UTC().Format(time.RFC3339)), maxWaitRuns)
	if err := c.get(ctx, path, &runs); err != nil {
		return nil, err
	}
	var out []pace.JobWait
	var kept []CIJob
	read := waitRuns(runs.WorkflowRuns, since)
	for _, run := range read {
		var page struct {
			Jobs []CIJob `json:"jobs"`
		}
		if err := c.get(ctx, runJobsPath(owner, name, run.ID, run.RunAttempt, maxRunJobs), &page); err != nil {
			return nil, err
		}
		out = appendWaits(out, page.Jobs)
		for _, j := range page.Jobs {
			if j.RunID == 0 {
				j.RunID = run.ID
			}
			if j.RunAttempt == 0 {
				j.RunAttempt = run.RunAttempt
			}
			kept = append(kept, j)
		}
	}
	c.fillFeed(ctx, "waits", owner, name, read, kept)
	return out, nil
}

// queuedSince is how far back a job that still waits counts, when a started
// one counts from since (pace.RunnerWaitWindow ago).
func queuedSince(since time.Time) time.Time {
	return since.Add(pace.RunnerWaitWindow - pace.RunnerQueuedWindow)
}

// waitRuns are the runs of all (newest first) whose jobs say how long jobs
// wait: the newest maxWaitRuns since then, and every older one that isn't
// done, whose jobs may be the ones that wait the longest.
func waitRuns(all []Run, since time.Time) []Run {
	var runs []Run
	for _, r := range all {
		newest := !r.CreatedAt.Before(since) && len(runs) < maxWaitRuns
		if newest || r.Status != "completed" && !r.CreatedAt.Before(queuedSince(since)) {
			runs = append(runs, r)
		}
	}
	return runs
}

// feedWaits is RunnerWaits from the kept runs all (newest first) and their
// kept jobs: those of each run's latest attempt, at most maxRunJobs a run, as
// GitHub lists them. ok is false when the jobs can't be read.
func (c *Client) feedWaits(ctx context.Context, owner, name string, all []Run, since time.Time) (out []pace.JobWait, ok bool) {
	runs := waitRuns(all, since)
	if len(runs) == 0 {
		return nil, true
	}
	ids := make([]int64, len(runs))
	for i, r := range runs {
		ids[i] = r.ID
	}
	ctx, cancel := context.WithTimeout(ctx, c.feedWait())
	defer cancel()
	jobs, err := c.runFeed().Jobs(ctx, owner+"/"+name, ids)
	if err != nil {
		return nil, false
	}
	for _, r := range runs {
		var of []CIJob
		for _, j := range jobs {
			if j.RunID == r.ID && (r.RunAttempt == 0 || j.RunAttempt == r.RunAttempt) && len(of) < maxRunJobs {
				of = append(of, j)
			}
		}
		out = appendWaits(out, of)
	}
	return out, true
}

// appendWaits adds the runner waits of jobs to out: a queued job's
// creation, a started one's creation and start. A job that never needed a
// runner says nothing about the wait for one and is left out: it waits on
// approval, was skipped, or was cancelled before a runner took it.
func appendWaits(out []pace.JobWait, jobs []CIJob) []pace.JobWait {
	for _, j := range jobs {
		w := pace.JobWait{Created: j.CreatedAt, Kind: j.runnerKind()}
		switch {
		case j.neverRan():
			continue
		case j.Status == "queued":
		case j.StartedAt != nil && !j.StartedAt.IsZero():
			w.Started = *j.StartedAt
		default:
			continue // waiting on approval
		}
		out = append(out, w)
	}
	return out
}

// runnerKind names the kind of runner the job needs: its labels, in one order
// ("" when it has none, as for a job kept before labels were).
func (j CIJob) runnerKind() string {
	labels := slices.Clone(j.Labels)
	for i, l := range labels {
		labels[i] = strings.ToLower(l)
	}
	slices.Sort(labels)
	return strings.Join(slices.Compact(labels), ",")
}

// neverRan reports whether the job ended without a runner: skipped, or
// cancelled while it was still queued. GitHub gives such a job the time it
// was created as its start.
func (j CIJob) neverRan() bool {
	switch j.Conclusion {
	case "skipped":
		return true
	case "cancelled":
		return j.StartedAt == nil || !j.StartedAt.After(j.CreatedAt)
	}
	return false
}

// MergedPullForCommit is the pull request whose merge commit is sha (0 when
// none is), from the pull requests the commit belongs to (GET
// /repos/{o}/{r}/commits/{sha}/pulls, the same list PullsForCommit reads
// for open ones).
func (c *Client) MergedPullForCommit(ctx context.Context, owner, name, sha string) (int, error) {
	var prs []struct {
		Number         int        `json:"number"`
		MergedAt       *time.Time `json:"merged_at"`
		MergeCommitSHA string     `json:"merge_commit_sha"`
	}
	if err := c.get(ctx, repoPath(owner, name)+"/commits/"+url.PathEscape(sha)+"/pulls?per_page=20", &prs); err != nil {
		return 0, err
	}
	for _, p := range prs {
		if p.MergedAt != nil && strings.EqualFold(p.MergeCommitSHA, sha) {
			return p.Number, nil
		}
	}
	return 0, nil
}

// QueuedRuns counts workflow runs waiting to start.
func (c *Client) QueuedRuns(ctx context.Context, owner, name string) (int, error) {
	var batch struct {
		TotalCount int `json:"total_count"`
	}
	err := c.get(ctx, repoPath(owner, name)+"/actions/runs?status=queued&per_page=1", &batch)
	return batch.TotalCount, err
}

// RunsForCommit returns how many runs of one workflow exist for a commit.
func (c *Client) RunsForCommit(ctx context.Context, owner, name string, workflowID int64, sha string) (int, error) {
	var batch struct {
		TotalCount int `json:"total_count"`
	}
	err := c.get(ctx, fmt.Sprintf("%s/actions/workflows/%d/runs?head_sha=%s&per_page=1", repoPath(owner, name), workflowID, url.QueryEscape(sha)), &batch)
	return batch.TotalCount, err
}

// WorkflowOfRun returns the workflow ID of a workflow run.
func (c *Client) WorkflowOfRun(ctx context.Context, owner, name string, runID int64) (int64, error) {
	var run struct {
		WorkflowID int64 `json:"workflow_id"`
	}
	err := c.get(ctx, fmt.Sprintf("%s/actions/runs/%d", repoPath(owner, name), runID), &run)
	return run.WorkflowID, err
}

// Permission returns a person's permission on a repository ("admin",
// "write", "read" or "none"), counting every source of access (team,
// organization base permission, direct). A person GitHub doesn't know as a
// collaborator gives "none".
// It also returns the account ID GitHub matched the login to (0 if none).
func (c *Client) Permission(ctx context.Context, owner, name, login string) (string, int64, error) {
	ctx = asInstallation(ctx) // who may do what: never a person's own view
	var out struct {
		Permission string `json:"permission"`
		User       struct {
			ID int64 `json:"id"`
		} `json:"user"`
	}
	err := c.get(ctx, repoPath(owner, name)+"/collaborators/"+url.PathEscape(login)+"/permission", &out)
	var ge *Error
	if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
		return "none", 0, nil
	}
	if err != nil {
		return "", 0, err
	}
	if out.Permission == "" {
		return "none", out.User.ID, nil
	}
	return out.Permission, out.User.ID, nil
}

// ErrNoSuchAccount is UserID's error when GitHub has no account with the
// login.
var ErrNoSuchAccount = errors.New("GitHub has no account with this login")

// UserID returns the account ID of the GitHub account login names, or
// ErrNoSuchAccount when there is none. It tells "no such account" from
// "no access to the repository", which Permission can't.
func (c *Client) UserID(ctx context.Context, login string) (int64, error) {
	var out struct {
		ID int64 `json:"id"`
	}
	err := c.get(ctx, "/users/"+url.PathEscape(login), &out)
	var ge *Error
	if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
		return 0, ErrNoSuchAccount
	}
	if err != nil {
		return 0, err
	}
	if out.ID <= 0 {
		return 0, ErrNoSuchAccount
	}
	return out.ID, nil
}

// MaxApprovers is where Approvers stops counting: the merge rules never
// need more than 10 approvers besides whoever opened the pull request.
const MaxApprovers = 11

// approversPages is how many pages of 100 Approvers reads at most.
const approversPages = 3

// ErrApproversUnknown is Approvers' error when the page limit is reached
// before the count is known: reading again soon gives the same answer.
var ErrApproversUnknown = errors.New("who can approve pull requests isn't known")

// Approvers returns the accounts that can approve pull requests (write
// access or more, from every source of access), bots and the accounts in
// skip (any case) left out, in the order GitHub lists them. It stops at
// MaxApprovers accounts, counted after leaving those out. When the page
// limit is reached first, the count isn't known and it returns an error
// wrapping ErrApproversUnknown,
// so a list full of bots never reads as a low count. Needs only the
// repository's Metadata: read permission.
func (c *Client) Approvers(ctx context.Context, owner, name string, skip ...string) ([]string, error) {
	ctx = asInstallation(ctx) // who may approve: never a person's own view
	var out []string
	for page := 1; page <= approversPages; page++ {
		var batch []struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		}
		path := repoPath(owner, name) + fmt.Sprintf("/collaborators?affiliation=all&permission=push&per_page=100&page=%d", page)
		if err := c.get(ctx, path, &batch); err != nil {
			return nil, err
		}
		for _, u := range batch {
			if u.Login == "" || strings.EqualFold(u.Type, "Bot") || strings.HasSuffix(u.Login, "[bot]") || slices.ContainsFunc(skip, func(s string) bool { return strings.EqualFold(s, u.Login) }) {
				continue
			}
			out = append(out, u.Login)
			if len(out) >= MaxApprovers {
				return out, nil
			}
		}
		if len(batch) < 100 {
			return out, nil
		}
	}
	return nil, approversUnknown(fmt.Sprintf("who can approve pull requests in %s/%s isn't known: the first %d accounts with write access were mostly bots or reviewer accounts", owner, name, approversPages*100))
}

// approversUnknown is ErrApproversUnknown with the repository in the
// middle of the sentence, where it reads best.
type approversUnknown string

func (e approversUnknown) Error() string { return string(e) }
func (e approversUnknown) Unwrap() error { return ErrApproversUnknown }

// BranchHead returns the commit SHA a branch points to now.
// The answer, protection summary included, is kept a short while for the
// merge decision's required checks (requiredSummary), so the same
// decision doesn't read the branch twice. A caller that marked ctx with
// ShareRecent shares one read with the others and may get a head up to 15
// seconds old (sharedrepo.go); such an answer is never kept for the merge
// decision, which reads the branch itself.
func (c *Client) BranchHead(ctx context.Context, owner, name, branch string) (string, error) {
	v, err := c.shared(ctx, c.sharedRepoKey(ctx, owner, name, branch, true), func(ctx context.Context) (sharedValue, error) {
		var b branchAnswer
		err := c.get(ctx, repoPath(owner, name)+"/branches/"+url.PathEscape(branch), &b)
		if err == nil {
			c.kept().branches.put(c.BaseURL+"\x00"+strings.ToLower(owner+"/"+name)+"\x00"+branch, b, c.now())
		}
		return sharedValue{sha: b.Commit.SHA}, err
	})
	return v.sha, err
}

// timelinePages is how many pages of 100 events PullBaseChanges reads at
// most.
const timelinePages = 10

// ErrTimelineTooLong is PullBaseChanges' answer for a pull request with more
// events than it reads: a base change may be among the ones left out.
var ErrTimelineTooLong = errors.New("github: the pull request's timeline is longer than Mergepace reads, so it can't tell whether its base branch changed")

// PullBaseChanges lists when a pull request's base branch was changed
// (its timeline's base_ref_changed events), oldest first. A timeline longer
// than timelinePages pages is ErrTimelineTooLong, never a shorter answer:
// a change left out could make an approval count that shouldn't (#1631).
func (c *Client) PullBaseChanges(ctx context.Context, owner, name string, number int) ([]time.Time, error) {
	var out []time.Time
	for page := 1; ; page++ {
		if page > timelinePages {
			return nil, ErrTimelineTooLong
		}
		var batch []struct {
			Event     string    `json:"event"`
			CreatedAt time.Time `json:"created_at"`
		}
		path := repoPath(owner, name) + fmt.Sprintf("/issues/%d/timeline?per_page=100&page=%d", number, page)
		if err := c.get(ctx, path, &batch); err != nil {
			return nil, err
		}
		for _, e := range batch {
			if e.Event != "base_ref_changed" {
				continue
			}
			if e.CreatedAt.IsZero() {
				// A change without a time could be after anything.
				return nil, fmt.Errorf("github: %s: a base branch change without a time", path)
			}
			out = append(out, e.CreatedAt)
		}
		if len(batch) < 100 {
			break
		}
	}
	slices.SortFunc(out, func(a, b time.Time) int { return a.Compare(b) })
	return out, nil
}
