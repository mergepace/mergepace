package route

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/stats"
)

// JobAttempts is the optional part of a Source that lists every attempt of
// every CI job on a commit, not only the newest (GitHub: check runs with
// filter=all), and the tests a failed attempt names (GitHub: its check
// run's annotations). NoteFlaky reads it; a Source without it records no
// flaky events.
type JobAttempts interface {
	JobAttempts(ctx context.Context, owner, name, sha string) ([]codehost.JobAttempt, error)
	FailedTests(ctx context.Context, owner, name string, attemptID int64) ([]string, error)
}

// JobAttemptFiles is the optional part of a JobAttempts code host that also
// says the file each failed test is in, when it knows it. NoteFlaky uses it
// when the code host has it, so the flaky test's issue can say Paths.
type JobAttemptFiles interface {
	FailedTestFiles(ctx context.Context, owner, name string, attemptID int64) ([]events.FailedTest, error)
}

// JobAttemptRunner is the optional part of a JobAttempts code host that
// also says whether a failed attempt failed only because its runner was
// lost or its run was cancelled (GitHub: its annotations), from the same
// read as the tests. NoteFlaky uses it when the code host has it: a job
// whose failed attempts were all runner problems isn't flaky.
type JobAttemptRunner interface {
	FailedAttempt(ctx context.Context, owner, name string, attemptID int64) (tests []events.FailedTest, runnerProblem bool, err error)
}

// JobSetupFailure is the optional part of a JobAttemptRunner code host that
// says whether a failed attempt failed only in a setup step, before any
// test ran (github.Client.SetupFailedAttempt, the check the queue calls
// setupFailed; named are ci.setup_steps). NoteFlaky counts such an attempt
// as the runner's failure, not a test's (#969). An error counts as no.
type JobSetupFailure interface {
	SetupFailedAttempt(ctx context.Context, owner, name string, attemptID int64, named []string) (bool, error)
}

// JobLogLines is the optional part of a JobAttempts code host that reads the
// end of a failed job's log (GitHub: its Actions log). NoteFlaky uses it for
// a failed attempt whose check output names no test (#6443), so the flaky
// item names the test, not only the job. The lines are CI output: outside
// text, read only for test names (stats.FailedTestsFromLog).
type JobLogLines interface {
	JobLogTail(ctx context.Context, owner, name string, jobID int64, n int) ([]string, error)
}

// flakyLogLines is how many lines of a log's end are searched for tests.
const flakyLogLines = 2000

const (
	// flakyMaxJobs is the most flaky jobs one commit records, and
	// flakyTestReads the most attempts whose tests are read for it, so
	// one run never makes many calls to the code host.
	flakyMaxJobs   = 10
	flakyTestReads = 5
)

// NoteFlaky says which jobs of run's commit failed and then passed on that
// same commit, one flaky event each (not yet recorded: the caller adds them
// once per commit and job). pr is the pull request the commit is on, 0 for
// none. Only a finished, passing re-run can show a fail-then-pass, so any
// other run costs no call. Mergepace's own check is never counted. A
// failed read returns the error and no events; the next run tries again.
// The tests of a default branch commit's flaky events also go on the
// repository's quarantine list (quarantineFlaky, #3940).
func (r *Router) NoteFlaky(ctx context.Context, repo string, run codehost.Run, pr int) ([]events.Event, error) {
	src, ok := r.SrcOf(repo).(JobAttempts)
	if !ok || run.SHA == "" || run.Result != codehost.RunPassed || run.Attempt < 2 {
		return nil, nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	attempts, err := src.JobAttempts(ctx, owner, name, run.SHA)
	if err != nil {
		return nil, err
	}
	flaky := flakyJobs(attempts)
	if len(flaky) > flakyMaxJobs {
		flaky = flaky[:flakyMaxJobs]
	}
	var out, trusted []events.Event
	reads := 0
	for _, j := range flaky {
		var tests, files []string
		named := map[string]bool{} // the tests the code host named; the rest came from a log
		runnerOnly := len(j.failed) > 0
		for _, id := range j.failed {
			if reads == flakyTestReads {
				runnerOnly = false // not read: counts as it did
				break
			}
			reads++
			found, runner, err := r.readAttempt(ctx, repo, owner, name, id, true)
			fromLog := false
			if err != nil || !runner {
				runnerOnly = false
			}
			if err != nil {
				runnerOnly = false // not read: counts as it did
				continue           // the job alone is still the unit
			}
			if len(found) == 0 && !runner {
				found, fromLog = r.testsFromLog(ctx, owner, name, id), true
			}
			for _, t := range found {
				if i := slices.Index(tests, t.Name); i < 0 {
					tests, files = append(tests, t.Name), append(files, t.Path)
					named[t.Name] = !fromLog
				} else if files[i] == "" {
					files[i] = t.Path
				}
				if !fromLog {
					named[t.Name] = true
				}
			}
		}
		if runnerOnly {
			continue // the runner failed, not a test
		}
		out = append(out, events.Event{Repo: repo, Kind: events.Flaky, PR: pr, Detail: events.FlakyDetailFiles(run.SHA, j.job, tests, files)})
		// Only tests the code host named can be quarantined: a name read
		// from a log is text the tested code printed (see Quarantine).
		var qt, qf []string
		for i, n := range tests {
			if named[n] {
				qt, qf = append(qt, n), append(qf, files[i])
			}
		}
		trusted = append(trusted, events.Event{Repo: repo, Kind: events.Flaky, PR: pr, Detail: events.FlakyDetailFiles(run.SHA, j.job, qt, qf)})
	}
	r.quarantineFlaky(ctx, repo, run, trusted)
	return out, nil
}

// setupFailedAttempt says whether failed attempt id failed only in a setup
// step (a built-in one or one of the repository's ci.setup_steps): no test
// ran, so it is no flaky test. A code host that can't tell, a read that
// fails and settings that can't be read all say no (fail closed: the
// attempt counts as before).
func (r *Router) setupFailedAttempt(ctx context.Context, owner, name string, id int64) bool {
	f, ok := r.SrcOf(owner + "/" + name).(JobSetupFailure)
	if !ok {
		return false
	}
	var named []string
	if cfg, err := r.ConfigOf(owner + "/" + name); err == nil {
		named = cfg.CI.SetupSteps
	}
	yes, err := f.SetupFailedAttempt(ctx, owner, name, id, named)
	return err == nil && yes
}

// testsFromLog is the failing tests named in failed attempt id's job log,
// none when the code host can't read it or it names none: the job alone
// stays the unit then, as before.
func (r *Router) testsFromLog(ctx context.Context, owner, name string, id int64) []events.FailedTest {
	l, ok := r.SrcOf(owner + "/" + name).(JobLogLines)
	if !ok {
		return nil
	}
	lines, err := l.JobLogTail(ctx, owner, name, id, flakyLogLines)
	if err != nil {
		return nil
	}
	return stats.FailedTestsFromLog(lines)
}

// flakyJob is a job with a failed attempt before a passing one.
type flakyJob struct {
	job    string
	failed []int64 // the failed attempts, newest first
}

// flakyJobs finds the jobs in attempts that failed and then passed: a
// finished failure (failure or timed out) that started before a success.
// Cancelled, skipped and unfinished attempts say nothing. Jobs come in the
// order of their first failure.
func flakyJobs(attempts []codehost.JobAttempt) []flakyJob {
	type seen struct {
		failed  []codehost.JobAttempt
		lastOK  time.Time
		hasPass bool
	}
	byJob := map[string]*seen{}
	var order []string
	for _, a := range attempts {
		if a.Status != codehost.RunFinished || a.Job == "" || a.Job == ownCheck {
			continue
		}
		s := byJob[a.Job]
		if s == nil {
			s = &seen{}
			byJob[a.Job] = s
			order = append(order, a.Job)
		}
		switch {
		case a.TestsFailed():
			s.failed = append(s.failed, a)
		case a.Result == codehost.RunPassed:
			if !s.hasPass || a.Started.After(s.lastOK) {
				s.lastOK = a.Started
			}
			s.hasPass = true
		}
	}
	var out []flakyJob
	for _, job := range order {
		s := byJob[job]
		if !s.hasPass {
			continue
		}
		var before []codehost.JobAttempt
		for _, f := range s.failed {
			if f.Started.Before(s.lastOK) {
				before = append(before, f)
			}
		}
		if len(before) == 0 {
			continue
		}
		slices.SortFunc(before, func(a, b codehost.JobAttempt) int { return b.Started.Compare(a.Started) })
		j := flakyJob{job: job}
		for _, f := range before {
			j.failed = append(j.failed, f.ID)
		}
		out = append(out, j)
	}
	return out
}

// Quarantine (#3940): a test that failed on the default branch and then
// passed on a re-run of the same commit (a flaky event of main) goes on the
// repository's quarantine list. While the test's flaky test issue
// (FlakyIssueTitle, opened by Mergepace) is open, a failure on main of only
// quarantined tests doesn't count main as red: no fixer starts and new work
// isn't held. Only Mergepace's own facts count: the tests come from the
// code host's failed-test facts (JobAttempts), never from text people
// wrote. Anything that can't be read or told counts as red, as before
// (fail closed):
//   - a failure that names no test (a whole job, a runner problem, a
//     commit status), or any failed test not on the list;
//   - a test whose issue isn't found, can't be read or is closed (a closed
//     one takes the test off the list);
//   - a list that is full (QuarantineMax): no new test goes on it.

// QuarantineMax is the most tests a repository's quarantine list holds.
const QuarantineMax = 10

const (
	// quarantineCommits is the most failing commits of main one read
	// looks at for quarantined tests; the others count as red.
	quarantineCommits = 3
	// quarantineMissWait is how long a quarantined test whose flaky issue
	// wasn't found isn't looked for again (the search counts against the
	// code host's limits); it counts as red meanwhile.
	quarantineMissWait = 10 * time.Minute
	// quarantineFindFor is how long a test stays on a full list with no
	// flaky issue found for it (the repository doesn't have flaky.issues
	// on, say): past it, a new test may take its place.
	quarantineFindFor = 24 * time.Hour
	// maxQuarantineMisses caps the misses a Router remembers.
	maxQuarantineMisses = 1000
	// quarantineWait bounds each database call of the quarantine.
	quarantineWait = 3 * time.Second
)

// QuarantinedTest is one test on a repository's quarantine list. Test is
// the name its flaky test issue's title names (FlakyUnitFiles); Issue is
// that issue's number once found, 0 before.
type QuarantinedTest struct {
	Repo  string
	Test  string
	Job   string
	SHA   string
	Issue int
	Added time.Time
}

// QuarantineStore keeps each repository's quarantine list, and the tests
// each failed job attempt named (they never change once it finished), in
// the database (*store.DB), so a restart or another server copy starts
// from them.
type QuarantineStore interface {
	// AddQuarantined puts q on its repository's list unless the list
	// holds most tests already (false). A listed test stays as it is.
	AddQuarantined(ctx context.Context, q QuarantinedTest, most int) (bool, error)
	// Quarantined is repo's list, at most most tests, the oldest first.
	Quarantined(ctx context.Context, repo string, most int) ([]QuarantinedTest, error)
	// SetQuarantineIssue records test's flaky issue.
	SetQuarantineIssue(ctx context.Context, repo, test string, issue int) error
	// Unquarantine takes test off repo's list.
	Unquarantine(ctx context.Context, repo, test string) error
	// SaveFailedTests keeps the tests a failed job attempt named (named
	// false: none).
	SaveFailedTests(ctx context.Context, repo string, attempt int64, tests []string, named bool, at time.Time) error
	// FailedTests is what SaveFailedTests kept; found false when nothing.
	FailedTests(ctx context.Context, repo string, attempt int64) (tests []string, named, found bool, err error)
}

// FlakyIssueFinder finds the flaky test issue Mergepace opened with
// exactly title (FlakyIssues.FindTitledIssue): its number (0 for none) and
// whether it is open.
type FlakyIssueFinder interface {
	FindTitledIssue(ctx context.Context, owner, name, title string) (number int, open bool, err error)
}

// quarantineFlaky puts the tests of list (the flaky events NoteFlaky made
// for run) on repo's quarantine list, when run is of the default branch
// (as the router last read it; not known, nothing is added). A job that
// named no tests is never quarantined: a whole job's failures would pass
// unseen.
func (r *Router) quarantineFlaky(ctx context.Context, repo string, run codehost.Run, list []events.Event) {
	if r.Quarantine == nil || len(list) == 0 || strings.HasPrefix(run.Event, "pull_request") {
		return
	}
	if b := r.knownBranch(repo); b == "" || run.Branch != b {
		return
	}
	sha := run.SHA[:min(len(run.SHA), 12)]
	for _, e := range list {
		if all, _, _ := FlakyUnitFiles(e.Detail, FlakyTogether); len(all) >= FlakyTogether {
			// Tests that fail together get one issue for the job, not one
			// each (#401), so none of them is quarantined: main counts as
			// red when they fail, and they don't take the places of
			// single tests.
			continue
		}
		names, _, jobOnly := FlakyUnitFiles(e.Detail, QuarantineMax)
		if jobOnly {
			continue
		}
		_, job, _ := events.ParseFlaky(e.Detail)
		for _, n := range names {
			q := QuarantinedTest{Repo: repo, Test: n, Job: SafeFlakyName(job), SHA: sha, Added: r.now()}
			ok, err := r.addQuarantined(ctx, q)
			switch {
			case err != nil:
				r.logInfo("flaky tests: couldn't keep the test on the quarantine list; main counts as red when it fails", "repo", repo, "test", n, "err", err)
				return
			case !ok:
				r.logInfo("flaky tests: the quarantine list is full, so this test isn't quarantined; main counts as red when it fails", "repo", repo, "test", n)
				return
			}
		}
	}
}

// addQuarantined is Quarantine.AddQuarantined, and once more after taking
// the tests whose issues closed off a full list (pruneQuarantine).
func (r *Router) addQuarantined(ctx context.Context, q QuarantinedTest) (bool, error) {
	c, cancel := context.WithTimeout(ctx, quarantineWait)
	ok, err := r.Quarantine.AddQuarantined(c, q, QuarantineMax)
	cancel()
	if err != nil || ok || !r.pruneQuarantine(ctx, q.Repo) {
		return ok, err
	}
	c, cancel = context.WithTimeout(ctx, quarantineWait)
	defer cancel()
	return r.Quarantine.AddQuarantined(c, q, QuarantineMax)
}

// pruneQuarantine takes off repo's list the tests whose flaky issue is
// closed, and those with no issue found after quarantineFindFor; it
// reports whether it took any off.
func (r *Router) pruneQuarantine(ctx context.Context, repo string) bool {
	c, cancel := context.WithTimeout(ctx, quarantineWait)
	list, err := r.Quarantine.Quarantined(c, repo, QuarantineMax)
	cancel()
	if err != nil {
		return false
	}
	took := false
	for i := range list {
		q := &list[i]
		open, gone := r.quarantineIssue(ctx, repo, q)
		switch {
		case gone:
			took = true
		case !open && q.Issue == 0 && r.now().Sub(q.Added) >= quarantineFindFor:
			took = r.unquarantine(ctx, repo, q.Test) || took
		}
	}
	return took
}

// unquarantine takes test off repo's list; false when it couldn't.
func (r *Router) unquarantine(ctx context.Context, repo, test string) bool {
	c, cancel := context.WithTimeout(ctx, quarantineWait)
	defer cancel()
	if err := r.Quarantine.Unquarantine(c, repo, test); err != nil {
		return false
	}
	r.logInfo("flaky tests: the test left the quarantine list", "repo", repo, "test", test)
	return true
}

// knownBranch is repo's default branch as the router last read it, ""
// when it hasn't (no read is made for it).
func (r *Router) knownBranch(repo string) string {
	key := strings.ToLower(repo)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range []*snapshot{r.last[key], r.cachedLocked(key)} {
		if s != nil && s.branch != "" {
			return s.branch
		}
	}
	return ""
}

// leaveQuarantined is failing (main's failing runs) without those whose
// commit failed only in quarantined tests with open flaky issues. Without
// a list, or anything it can't read, failing is returned as it is.
//
// left names the quarantined tests it left out, each with its flaky issue
// (0 when not known yet), the commit and a run that failed on it, so the
// failure can be written on the issue (Router.QuarantinedFailed).
func (r *Router) leaveQuarantined(ctx context.Context, repo string, failing []codehost.Run) (kept []codehost.Run, left []QuarantinedFailure) {
	if r.Quarantine == nil || len(failing) == 0 {
		return failing, nil
	}
	if _, ok := r.SrcOf(repo).(JobAttempts); !ok {
		return failing, nil
	}
	c, cancel := context.WithTimeout(ctx, quarantineWait)
	list, err := r.Quarantine.Quarantined(c, repo, QuarantineMax)
	cancel()
	if err != nil || len(list) == 0 {
		return failing, nil
	}
	var shas []string
	for _, f := range failing {
		if f.Kind == codehost.KindStatus || f.SHA == "" || (f.Status != "" && f.Status != codehost.RunFinished) {
			continue
		}
		if !slices.Contains(shas, f.SHA) {
			shas = append(shas, f.SHA)
		}
	}
	quiet := map[string]bool{}
	for i, sha := range shas {
		if i == quarantineCommits {
			break
		}
		if tests, ok := r.onlyQuarantined(ctx, repo, sha, list); ok {
			quiet[sha] = true
			r.logInfo("flaky tests: only quarantined tests failed on main, so main counts as green", "repo", repo, "commit", sha[:min(len(sha), 12)], "tests", strings.Join(tests, ", "))
			var runID int64
			for _, f := range failing {
				if f.SHA == sha && f.Kind != codehost.KindStatus {
					runID = runNumber(f.ID)
					break
				}
			}
			for _, t := range tests {
				issue := 0
				if i := slices.IndexFunc(list, func(q QuarantinedTest) bool { return q.Test == t }); i >= 0 {
					issue = list[i].Issue
				}
				left = append(left, QuarantinedFailure{Test: t, Issue: issue, SHA: sha, RunID: runID})
			}
		}
	}
	if len(quiet) == 0 {
		return failing, nil
	}
	var out []codehost.Run
	for _, f := range failing {
		if quiet[f.SHA] && f.Kind != codehost.KindStatus && (f.Status == "" || f.Status == codehost.RunFinished) {
			continue
		}
		out = append(out, f)
	}
	return out, left
}

// QuarantinedFailure is one quarantined test that failed on main and was
// left out of main's red (leaveQuarantined).
type QuarantinedFailure struct {
	Test  string
	Issue int // its flaky issue, 0 when not known
	SHA   string
	RunID int64 // a run that failed on SHA, 0 when none
}

// quarantinedFirst moves the tasks that are the open flaky issue of a
// quarantined test (Task.quarantined) ahead of the other tasks, after
// the Mergepace-made and urgent ones. Stable: every other order stays.
func quarantinedFirst(tasks []Task) {
	group := func(t Task) int {
		switch {
		case t.late:
			return 4
		case t.SourceName == "mergepace":
			return 0
		case t.Urgent():
			return 1
		case t.quarantined:
			return 2
		}
		return 3
	}
	sort.SliceStable(tasks, func(i, j int) bool { return group(tasks[i]) < group(tasks[j]) })
}

// markQuarantined sets Task.quarantined on the tasks that are the flaky
// issue of a test on repo's quarantine list (from the saved list: no
// read of the code host) and orders them first.
func (r *Router) markQuarantined(ctx context.Context, repo string, tasks []Task) {
	if r.Quarantine == nil || len(tasks) == 0 {
		return
	}
	c, cancel := context.WithTimeout(ctx, quarantineWait)
	list, err := r.Quarantine.Quarantined(c, repo, QuarantineMax)
	cancel()
	if err != nil || len(list) == 0 {
		return
	}
	found := false
	for i := range tasks {
		n := issueNumber(tasks[i].Ref)
		if n > 0 && tasks[i].SourceName == "github" && slices.ContainsFunc(list, func(q QuarantinedTest) bool { return q.Issue == n }) {
			tasks[i].quarantined, found = true, true
		}
	}
	if found {
		quarantinedFirst(tasks)
	}
}

// quietQuarantined is runs (main's) with each failing run that
// leaveQuarantined leaves out counted as passed, so a state seeded from
// them after a restart doesn't call main red for it. A copy; runs isn't
// changed.
func (r *Router) quietQuarantined(ctx context.Context, repo string, runs []codehost.Run) []codehost.Run {
	if r.Quarantine == nil {
		return runs
	}
	failing := failingRuns(slices.Clone(runs)) // it sorts in place
	kept, _ := r.leaveQuarantined(ctx, repo, failing)
	if len(kept) == len(failing) {
		return runs
	}
	out := slices.Clone(runs)
	for i, o := range out {
		if slices.ContainsFunc(failing, func(f codehost.Run) bool { return f.ID == o.ID && f.Kind == o.Kind && f.Name == o.Name }) &&
			!slices.ContainsFunc(kept, func(f codehost.Run) bool { return f.ID == o.ID && f.Kind == o.Kind && f.Name == o.Name }) {
			out[i].Result, out[i].Failure = codehost.RunPassed, ""
		}
	}
	return out
}

// onlyQuarantined reports whether every job that failed on commit sha
// (each job's newest attempt) failed only in tests on list whose flaky
// issues are open, and names those tests. Any job still going, any
// failure it can't tell apart (no tests named, a runner problem, more
// than flakyTestReads failed jobs) or any read that fails says no.
func (r *Router) onlyQuarantined(ctx context.Context, repo, sha string, list []QuarantinedTest) ([]string, bool) {
	owner, name, _ := strings.Cut(repo, "/")
	attempts, err := r.SrcOf(repo).(JobAttempts).JobAttempts(ctx, owner, name, sha)
	if err != nil {
		return nil, false
	}
	failed, ok := newestFailed(attempts)
	if !ok || len(failed) == 0 || len(failed) > flakyTestReads {
		return nil, false
	}
	var tests []string
	for _, id := range failed {
		got, named := r.failedTests(ctx, repo, owner, name, id)
		if !named {
			return nil, false
		}
		for _, t := range got {
			if !slices.Contains(tests, t) {
				tests = append(tests, t)
			}
		}
	}
	for _, t := range tests {
		i := slices.IndexFunc(list, func(q QuarantinedTest) bool { return q.Test == t })
		if i < 0 {
			return nil, false
		}
		if open, _ := r.quarantineIssue(ctx, repo, &list[i]); !open {
			return nil, false
		}
	}
	return tests, true
}

// newestAttempts is each job's newest attempt in attempts (one commit's),
// in the order the jobs first appear; Mergepace's own check is left out.
func newestAttempts(attempts []codehost.JobAttempt) []codehost.JobAttempt {
	newest := map[string]int{}
	var out []codehost.JobAttempt
	for _, a := range attempts {
		if a.Job == "" || a.Job == ownCheck {
			continue
		}
		i, seen := newest[a.Job]
		if !seen {
			newest[a.Job] = len(out)
			out = append(out, a)
			continue
		}
		if n := out[i]; a.Started.After(n.Started) || (a.Started.Equal(n.Started) && a.ID > n.ID) {
			out[i] = a
		}
	}
	return out
}

// newestFailed is the IDs of the jobs in attempts (one commit's) whose
// newest attempt failed (failure or timed out). ok is false when a job's
// newest attempt hasn't finished or ended in a way that says nothing
// about tests (cancelled, startup failure …). Mergepace's own check is
// left out.
func newestFailed(attempts []codehost.JobAttempt) (ids []int64, ok bool) {
	for _, a := range newestAttempts(attempts) {
		if a.Status != codehost.RunFinished {
			return nil, false
		}
		switch {
		case a.Result == codehost.RunPassed, a.Skipped:
		case a.TestsFailed():
			ids = append(ids, a.ID)
		default:
			return nil, false
		}
	}
	return ids, true
}

// failedTests is the tests failed job attempt id named, as their flaky
// issues name them (flakyUnitName), from what was saved or read once and
// saved. named is false when it named none, a name can't be told, the
// runner failed, or the read failed.
func (r *Router) failedTests(ctx context.Context, repo, owner, name string, id int64) ([]string, bool) {
	if tests, named, found := r.savedFailedTests(ctx, repo, id); found {
		return tests, named && len(tests) > 0
	}
	got, runner, err := r.readAttempt(ctx, repo, owner, name, id, false)
	if err != nil {
		return nil, false // not saved: read again next time
	}
	return r.keepFailedTests(ctx, repo, id, got, runner)
}

// savedFailedTests is what keepFailedTests saved for failed job attempt
// id of repo; found is false when nothing was saved or it can't be read.
func (r *Router) savedFailedTests(ctx context.Context, repo string, id int64) (tests []string, named, found bool) {
	if r.Quarantine == nil {
		return nil, false, false
	}
	c, cancel := context.WithTimeout(ctx, quarantineWait)
	defer cancel()
	tests, named, found, err := r.Quarantine.FailedTests(c, repo, id)
	if err != nil {
		return nil, false, false
	}
	return tests, named, found
}

// keepFailedTests forms the names of the tests failed job attempt id
// named (got, as readAttempt read them; runner as it said), as their flaky
// issues name them (flakyUnitName), and saves them so the attempt is never
// read again. named is false when it named none, a name can't be told, the
// host cut the list or the runner failed.
func (r *Router) keepFailedTests(ctx context.Context, repo string, id int64, got []events.FailedTest, runner bool) (tests []string, named bool) {
	// A list the host cut (dispatch.FailedTestsCut names) may have more
	// failures behind it, and its names can collapse to fewer once formed
	// and deduplicated below: it is never fully named, saved or not.
	named = !runner && len(got) > 0 && len(got) < dispatch.FailedTestsCut
	for _, t := range got {
		u := flakyUnitName(t.Name)
		if u == "" {
			named = false
			continue
		}
		if !slices.Contains(tests, u) {
			tests = append(tests, u)
		}
	}
	if r.Quarantine != nil {
		c, cancel := context.WithTimeout(ctx, quarantineWait)
		_ = r.Quarantine.SaveFailedTests(c, repo, id, tests, named, r.now())
		cancel()
	}
	return tests, named
}

// readAttempt reads the tests failed job attempt id of repo named from its
// code host, through the most telling part it has: JobAttemptRunner (also
// whether the runner was lost or the run cancelled), then JobAttemptFiles
// (also each test's file), then JobAttempts. With setup, an attempt the
// runner didn't fail is also checked for a setup-only failure
// (setupFailedAttempt, #969), which then counts as the runner's: no test
// ran. The one place that reads an attempt's failed tests (NoteFlaky,
// failedTests, TrainFailures).
func (r *Router) readAttempt(ctx context.Context, repo, owner, name string, id int64, setup bool) (tests []events.FailedTest, runner bool, err error) {
	switch f := r.SrcOf(repo).(type) {
	case JobAttemptRunner:
		tests, runner, err = f.FailedAttempt(ctx, owner, name, id)
		if setup && err == nil && !runner && r.setupFailedAttempt(ctx, owner, name, id) {
			return nil, true, nil // no test ran (#969)
		}
		return tests, runner, err
	case JobAttemptFiles:
		tests, err = f.FailedTestFiles(ctx, owner, name, id)
		return tests, false, err
	case JobAttempts:
		var names []string
		names, err = f.FailedTests(ctx, owner, name, id)
		for _, n := range names {
			tests = append(tests, events.FailedTest{Name: n})
		}
		return tests, false, err
	}
	return nil, false, errors.New("the code host can't read a job's failed tests")
}

// FailedTestNames is the tests failed job attempt id of owner/name named,
// in the form flaky events and the "probably flaky" match use
// (FlakyUnitName), read from the code host once and then from what was
// saved (failedTests): a repeat read of the same attempt makes no call.
// None when the attempt named no test, one of its tests can't be named (a
// partial list could say "all of them"), the host's list reached
// dispatch.FailedTestsCut names (more may have failed; this holds on a read
// from what was saved too), the runner failed or the read failed: the job alone is then the unit.
func (r *Router) FailedTestNames(ctx context.Context, owner, name string, id int64) []string {
	if _, ok := r.SrcOf(owner + "/" + name).(JobAttempts); !ok {
		return nil
	}
	tests, named := r.failedTests(ctx, owner+"/"+name, owner, name, id)
	if !named {
		return nil
	}
	return tests
}

// FlakyUnitName is test's name in the form flaky events and the "probably
// flaky" match use: the one function that forms it, so no second copy of
// the parsing exists. "" when it can't be named.
func FlakyUnitName(test string) string { return flakyUnitName(test) }

// flakyUnitName is test's name as a flaky event, and so its issue's title,
// names it (FlakyDetail, FlakyUnitFiles); "" when it can't be named.
func flakyUnitName(test string) string {
	names, _, jobOnly := FlakyUnitFiles(events.FlakyDetail("0", "job", []string{test}), 1)
	if jobOnly || len(names) == 0 {
		return ""
	}
	return names[0]
}

// quarantineIssue reports whether q's flaky test issue is open, so q
// counts as quarantined. It finds the issue by its title the first time
// (and records its number), at most once each quarantineMissWait while it
// isn't found; after that it reads the issue's state. A closed issue takes
// q off the list (gone). Anything not found or not read is not open.
func (r *Router) quarantineIssue(ctx context.Context, repo string, q *QuarantinedTest) (open, gone bool) {
	owner, name, _ := strings.Cut(repo, "/")
	if q.Issue == 0 {
		if r.FlakyIssues == nil || r.quarantineMissed(repo, q.Test) {
			return false, false
		}
		n, open, err := r.FlakyIssues.FindTitledIssue(ctx, owner, name, FlakyIssueTitle(q.Test))
		if err != nil {
			return false, false
		}
		if n == 0 {
			r.noteQuarantineMiss(repo, q.Test)
			return false, false
		}
		q.Issue = n
		c, cancel := context.WithTimeout(ctx, quarantineWait)
		_ = r.Quarantine.SetQuarantineIssue(c, repo, q.Test, n)
		cancel()
		if !open {
			return false, r.unquarantine(ctx, repo, q.Test)
		}
		return true, false
	}
	st, ok := r.SrcOf(repo).(issueStater)
	if !ok {
		return false, false
	}
	state, err := st.IssueState(ctx, owner, name, q.Issue)
	if err != nil {
		return false, false
	}
	if state == "closed" {
		return false, r.unquarantine(ctx, repo, q.Test)
	}
	return state == "open", false
}

// quarantineMissed reports whether repo's test's flaky issue was looked
// for and not found within quarantineMissWait.
func (r *Router) quarantineMissed(repo, test string) bool {
	k := strings.ToLower(repo) + "|" + test
	r.mu.Lock()
	cache := r.quarantineMissLocked()
	r.mu.Unlock()
	at, ok := cache.Get(k)
	return ok && r.now().Sub(at) < quarantineMissWait
}

// noteQuarantineMiss remembers that repo's test's flaky issue wasn't
// found now.
func (r *Router) noteQuarantineMiss(repo, test string) {
	k := strings.ToLower(repo) + "|" + test
	r.mu.Lock()
	cache := r.quarantineMissLocked()
	r.mu.Unlock()
	cache.Put(k, r.now())
}

// quarantineMissLocked is the quarantine-miss cache, made on first use;
// when full it gives up the busiest organization's oldest entry, never
// another's (#3508). The caller holds r.mu.
func (r *Router) quarantineMissLocked() *listcache.LRU[string, time.Time] {
	if r.quarantineMiss == nil {
		r.quarantineMiss = listcache.NewLRU[string, time.Time](maxQuarantineMisses, maxQuarantineMisses, repoOwner)
	}
	return r.quarantineMiss
}

// logInfo logs to the router's log, when it has one.
func (r *Router) logInfo(msg string, args ...any) {
	if r.Log != nil {
		r.Log.Info(msg, args...)
	}
}

// quarantinedFailed tells QuarantinedFailed about each test in left.
func (r *Router) quarantinedFailed(ctx context.Context, repo string, left []QuarantinedFailure) {
	if r.QuarantinedFailed == nil {
		return
	}
	for _, f := range left {
		r.QuarantinedFailed(ctx, repo, f)
	}
}

// onlyQuarantinedFailed reports whether run failed only in quarantined
// tests (it tells QuarantinedFailed about them).
func (r *Router) onlyQuarantinedFailed(ctx context.Context, repo string, run codehost.Run) bool {
	kept, left := r.leaveQuarantined(ctx, repo, []codehost.Run{run})
	r.quarantinedFailed(ctx, repo, left)
	return len(kept) == 0
}

// QuarantinedFailureComment is the comment on a quarantined test's flaky
// issue when the test failed on main. run is a link to the failed run
// (built from the code host's address and the run's ID), or empty. Only
// names and commit IDs go in, as data.
func QuarantinedFailureComment(name, sha, run string) string {
	commit := SafeFlakyName(sha[:min(len(sha), 12)])
	links, why := flakyRunLinks("See the failed run", run)
	return message.Comment(message.Message{
		What:   "`" + SafeFlakyName(name) + "`, a test known to fail at random, failed again on `main`, on `" + flakyShort(commit) + "`.",
		Why:    why,
		Links:  links,
		Next:   "nothing to do. `main` still counts as green while this issue is open.",
		Detail: []string{"Commit: `" + commit + "`.", "Mergepace adds at most one comment a day."},
	}).Body
}
