package web

// CI failures and cleanup facts for the dispatch decision (split from dispatch.go).

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
)

// freshCIFailing reads again, just before a fixer could be started for it
// (#910), the CI of the failing head the dispatcher would start one for:
// the kept "failing" decision can be minutes old, and CI may have been run
// again since. The dispatcher starts at most one fixer for failing CI per
// run, for the first head in f.CIFailing it may start for, so heads go in
// that order and reading stops at the first one that still fails. Heads
// it wouldn't start for aren't read and stay as they are: a held task, a
// head with a fixer already started for it or a fixing builder on its
// way to the pull request (from the starts, as the dispatcher sees them),
// and, while main is broken, a head whose failing tests, read in the last
// dispatchFailedReread, all fail on main too (dispatch.FailsAsMain: it
// waits for main to be fixed, #4738). While main is broken, the failing
// jobs of each head read are kept and matched against main's: a head that
// matches doesn't stop the reading either, since it gets no fixer. A head
// that also has changes asked for doesn't stop the reading, since that
// rule may take the pull request first.
//
// A head whose CI no longer fails, or that has a run queued or in
// progress (a re-run of the failed one), leaves the list: it isn't failing
// now. A head whose CI can't be read, or that comes after
// dispatchCIRereads reads, gets no fixer this run (the next run reads
// again): it leaves the list too, except a fix-main pull request, which
// stays so the "isn't moving" hold keeps its date (#740). A source that
// can't read CI keeps the list. Only a cancelled ctx is an error.
//
// ciFor gives, per pull request, its base branch and the accounts whose
// success statuses don't count (CommitCIFor); a pull request missing from
// it has no base known, so its CI can't be green.
func (s *Server) freshCIFailing(ctx context.Context, repo, owner, name string, f dispatch.RepoFacts, ciFor map[int]headCIFor) ([]dispatch.CIFailure, error) {
	reader, _ := s.Router.SrcOf(repo).(ciReader)
	if reader == nil || len(f.CIFailing) == 0 {
		return f.CIFailing, nil
	}
	changes := map[int]bool{}
	for _, c := range f.ChangesRequested {
		if !c.TaskHeld && c.AnsweredAt.IsZero() {
			changes[c.PR] = true
		}
	}
	var onItsWay func(dispatch.CIFailure) bool // read once, when needed
	out := make([]dispatch.CIFailure, 0, len(f.CIFailing))
	reads, found := 0, false
	var (
		named     []string // ci.setup_steps, read with the first head
		namedRead bool
	)
	// While main is red, another pull request's failure is matched
	// against main's (#4738): one failing only in tests main fails too gets
	// no fixer, so its CI isn't read again on every run.
	matching := f.MainRed && len(f.MainFailed) > 0
	// Enough red pull requests to share a cause (#6458): their failing
	// tests, where an earlier read kept them, are named so the dispatcher
	// can say so once. No new read for it.
	shared := len(f.CIFailing) >= dispatch.SharedFailureMin
	for _, c := range f.CIFailing {
		if shared && len(c.Failed) == 0 {
			if jobs, ok := s.keptFailed(repo, c.Head); ok {
				c.Failed = jobs // kept from an earlier read: no read now
			}
		}
		if trainFailureKept(c) {
			out = append(out, c)
			continue
		}
		if matching && !c.FixMain {
			if jobs, ok := s.keptFailed(repo, c.Head); ok {
				c.Failed = jobs
				if dispatch.FailsAsMain(jobs, f.MainFailed) {
					out = append(out, c)
					continue
				}
			}
		}
		// A task waiting for an answer gets no fixer (#895): no read.
		if found || c.TaskHeld || f.AskedUnread || (f.QuestionLabel != "" && (f.Asked[c.Task] || f.AskedPRs[c.PR])) {
			out = append(out, c)
			continue
		}
		if onItsWay == nil {
			onItsWay = s.fixerOnItsWay(ctx, repo, f.CIFailing, f.Claiming)
		}
		if onItsWay(c) {
			out = append(out, c)
			continue
		}
		if reads == dispatchCIRereads {
			if c.FixMain {
				out = append(out, c)
			}
			continue
		}
		reads++
		var ci github.CI
		if !namedRead {
			named, namedRead = setupStepsIn(s.Router, repo), true // once a run, when a head is read
		}
		still, need, err := ciStillFailing(ctx, reader, owner, name, c.PR, c.Head, s.appID(), ciFor[c.PR], named, &ci)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			s.Log.Warn("dispatch: couldn't read a failing pull request's CI again; trying next time", "repo", repo, "pr", c.PR, "err", err)
			if c.FixMain {
				out = append(out, c)
			}
			continue
		}
		s.noteCI(repo, c.PR, c.Head, need)
		s.noteCIRead(repo, c.PR, c.Head)
		if still && need.kind == setupFailed {
			// Failed only in a setup step (#816): no fixer, the
			// dispatcher holds it saying so; the reading goes on.
			c.SetupStep = need.app
			out = append(out, c)
			continue
		}
		if still {
			// Only when a flaky test is known, or main's failures to match
			// (#4738): nothing else uses the jobs.
			if matching && !c.FixMain {
				c.Failed = s.failedJobs(ctx, owner, name, c.Head, ci)
				s.keepFailed(repo, c.Head, c.Failed)
				if dispatch.FailsAsMain(c.Failed, f.MainFailed) {
					out = append(out, c) // waits for main: no fixer
					continue
				}
			} else if len(f.Flaky) > 0 {
				c.Failed = s.failedJobs(ctx, owner, name, c.Head, ci)
				s.keepFailed(repo, c.Head, c.Failed)
			}
			found = !changes[c.PR]
			if found {
				// The head a fixer would be started for: its start text
				// names the failing jobs and tests, and start_info hands
				// over their logs' ends, read once per head (#6640).
				c.Failed = s.fixerFailure(ctx, repo, owner, name, c, ci)
			}
			out = append(out, c)
		}
	}
	return out, nil
}

// appID is the GitHub App's ID, 0 when it isn't set.
func (s *Server) appID() int64 {
	if s.App == nil {
		return 0
	}
	return s.App.ID
}

// fixerOnItsWay says, for the failing heads in list, which ones the
// dispatcher won't start a fixer for because of an earlier start: a fixer
// already started for that head (whatever its age), or a builder started
// to fix the pull request (requested changes, failing CI or a merge
// conflict) that still counts as running (dispatch.StartRunning) or whose
// agent holds a live claim (claiming, the dispatcher's Claiming), so a
// fixer that called in and holds no claim stops counting IdleGrace after
// its last call, as for the dispatcher (#2620). Starts the launcher
// refused or limited don't count, as for the dispatcher. Without a
// database, or when the starts can't be read, none counts.
func (s *Server) fixerOnItsWay(ctx context.Context, repo string, list []dispatch.CIFailure, claiming map[string]bool) func(dispatch.CIFailure) bool {
	none := func(dispatch.CIFailure) bool { return false }
	if s.Launch.Store == nil {
		return none
	}
	now := s.Now()
	recent, err := s.Launch.Store.RecentStarts(ctx, repo, now.Add(-dispatch.BudgetWindow))
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("dispatch: couldn't read the recent starts before reading CI again", "repo", repo, "err", err)
		}
		return none
	}
	starts := recent
	if db, ok := s.Launch.Store.(headStarter); ok {
		heads := make([]string, 0, len(list))
		for _, c := range list {
			heads = append(heads, c.Head)
		}
		old, err := db.HeadStarts(ctx, repo, heads)
		if err != nil {
			if ctx.Err() == nil {
				s.Log.Warn("dispatch: couldn't read the starts by head before reading CI again", "repo", repo, "err", err)
			}
		}
		// A start read both ways counts once, as the recent read has it (as
		// the dispatcher merges them): the starts by head don't carry the
		// end, and one ci_failing start isn't two tries.
		seen := make(map[string]bool, len(recent))
		for _, st := range recent {
			seen[st.ID] = true
		}
		starts = slices.Clip(starts)
		for _, st := range old {
			if !seen[st.ID] {
				seen[st.ID] = true
				starts = append(starts, st)
			}
		}
	}
	red := s.redWindows(repo)
	return func(c dispatch.CIFailure) bool {
		tries := 0 // ci_failing starts for this head (the dispatcher allows CIFailingTries)
		for _, st := range starts {
			if st.Role != launcher.RoleBuilder || st.PR != c.PR || st.Result == launcher.ResultFailed || st.Result == launcher.ResultLimited {
				continue
			}
			rule := dispatch.Rule(st.Rule)
			if rule == dispatch.RuleCIFailing && st.Head == c.Head && st.ClaimGranted && !inRedWindow(red, st.At) { // as startsFor: a start with no claim never tried (#3831); one made while main was red isn't the pull request's own try (#6026)
				if tries++; tries >= dispatch.CIFailingTries {
					return true
				}
			}
			if rule != dispatch.RuleCIFailing && rule != dispatch.RuleChanges && rule != dispatch.RuleConflict && rule != dispatch.RuleChecks {
				continue
			}
			// As the dispatcher sees it (its first call-in only, its role,
			// its live claim), so a start it counts as ended isn't skipped
			// here.
			if st.ID != "" && claiming[strings.ToLower(st.ID)] {
				return true
			}
			if dispatch.StartRunning(dispatch.Start{Role: dispatch.Role(st.Role), At: st.At, LastSeen: st.CalledIn, Ended: !st.Ended.IsZero()}, now) {
				return true
			}
		}
		return false
	}
}

// headCIFor is how ciStillFailing reads a pull request's CI: base is its
// base branch, untrusted the accounts whose success statuses don't count
// (its author, the agent accounts and whoever made any of its commits, as
// the merge decision read them (mergeAnswer.people, #2326);
// ciStillFailing adds the head's own author and committer, read again).
//
// head, when headKnown, is the head's own author and committer as the
// decision read them, so ciStillFailing needn't read the commit again.
// trusted are the ci.trusted_statuses in force (#5884), as the decision
// read CI with them.
type headCIFor struct {
	base      string
	untrusted []string
	trusted   []config.TrustedStatus
	head      []string
	headKnown bool
}

// notFinished is what a head's failing CI needs when it didn't finish (a
// job was cancelled or timed out and only a summary job failed after it,
// #84): a re-run, not a fix. Like cleanupStep and noRunner it is a kind of
// cleanupMark.
const notFinished = "not_finished"

// setupFailed is what a head's failing CI needs when it failed only in a
// setup step before any test ran (#816, the client's SetupOnly): a re-run,
// not a fix. Its mark's app is the step's name. Unlike the other kinds the
// head stays failing (still), so the dispatcher holds it with a line that
// names the step.
const setupFailed = "setup_failed"

// didNotFinishReader is a git host that can tell CI that only didn't
// finish (github.Client.DidNotFinish).
type didNotFinishReader interface {
	DidNotFinish(ctx context.Context, owner, name string, ci github.CI, runs github.ActionsRuns) (bool, error)
}

// ciStillFailing reads head's CI again (HeadRuns reads the same
// actions/runs list as github.Client.EarlyFailures, which keeps its own
// per-head cache, so one run of the dispatcher may read that list twice;
// CleanupOnly reads no list of its own, it takes the one HeadRuns read):
// still is yes only when it still fails and no GitHub Actions run on head
// is queued or running (a re-run of the failed one included). Other CI's
// re-runs show only through their checks going back to pending. need says
// what the failure needs instead of a fix, when that is all it needs
// (still is then no): its kind (cleanupStep, noRunner, otherApp) and, for
// otherApp, the apps' names. A failure only in a setup step (a built-in
// one or one of named, ci.setup_steps) is still yes, with need setupFailed
// and the step's name as its app (#816). pr is the pull request whose head
// it is.
//
// When it reads the head's checks, it keeps them in *got (when not nil), so
// the caller can name the jobs that failed.
func ciStillFailing(ctx context.Context, reader ciReader, owner, name string, pr int, head string, app int64, by headCIFor, named []string, got *github.CI) (still bool, need cleanupMark, err error) {
	need.head = head
	// Whoever wrote or committed the head can't make its CI green with a
	// status either (#1632): a success status from them could hide the
	// failure from the fixer (#1841). The people of every commit come
	// from the decision (by.untrusted, #2326), and so are the head's own
	// (by.head, #2271). Without them (the decision didn't read them) they
	// are read here, for at most dispatchCIRereads heads a run. A read
	// that fails is an error: the head is read again next run.
	untrusted := by.untrusted
	if by.headKnown {
		// The decision read them for this head (#2271): no second read.
		untrusted = append(slices.Clip(untrusted), by.head...)
	} else if people, ok := reader.(commitPeopleReader); ok {
		author, committer, err := people.CommitPeople(ctx, owner, name, head)
		if err != nil {
			return false, need, err
		}
		untrusted = append(slices.Clip(untrusted), author, committer)
	}
	ci, err := reader.CommitCIFor(ctx, owner, name, head, CheckName, app, by.base, untrusted, by.trusted)
	if err != nil {
		return false, need, err
	}
	if got != nil {
		*got = ci
	}
	if ci.State != github.ChecksFailing {
		return false, need, nil
	}
	runs, err := reader.HeadRuns(ctx, owner, name, head)
	if err != nil {
		return false, need, err
	}
	if runs.Active() {
		return false, need, nil
	}
	// CI that didn't finish (a job cancelled or timed out, then a summary
	// job failing because of it) tested nothing to fix (#84). A read that
	// fails counts as a failure, as before.
	if dr, ok := reader.(didNotFinishReader); ok {
		if stopped, err := dr.DidNotFinish(ctx, owner, name, ci, runs); err == nil && stopped {
			need.kind = notFinished
			return false, need, nil
		}
	}
	// CI that failed only in a setup step tested nothing (#816): no
	// builder, a re-run. A read that fails counts as a failure, as before.
	if so, ok := reader.(setupOnlyReader); ok {
		if step, err := so.SetupOnly(ctx, owner, name, ci, runs, named); err == nil && step != "" {
			need.kind, need.app = setupFailed, step
			return true, need, nil
		}
	}
	// CI that failed only in a clean-up step (a full runner disk when the
	// cache is saved) has no code to fix: a builder would only re-run it
	// (#1132). A read that fails counts as a failure, as before.
	if cr, ok := reader.(cleanupReader); ok {
		if only, err := cr.CleanupOnly(ctx, owner, name, ci, runs); err == nil && only {
			need.kind = cleanupStep
			return false, need, nil
		}
	}
	// Jobs that never got a runner tested nothing: a builder has nothing
	// to fix, a person has to fix the runner or billing (#1339).
	if nr, ok := reader.(noRunnerReader); ok {
		if none, err := nr.NoRunner(ctx, owner, name, ci, runs); err == nil && none {
			need.kind = noRunner
			return false, need, nil
		}
	}
	// Only checks from other apps that aren't required failed (a website
	// preview): no code for a builder to fix, a person must look (#1365).
	// Merge rules still count them as failing. A read that fails counts
	// as a failure to fix.
	if or, ok := reader.(otherAppReader); ok {
		if apps, err := or.OtherAppsOnly(ctx, owner, name, pr, ci); err == nil && apps != "" {
			need.kind, need.app = otherApp, apps
			return false, need, nil
		}
	}
	return true, need, nil
}

// noteCleanup remembers whether pull request pr's head failed only in a
// clean-up step (ciStillFailing), for the Stuck page (cleanupHead). A
// newer CI failure on that head forgets it (forgetCleanup) until the
// dispatcher reads the head again.
//
// The mark is kept in memory, by each copy of Mergepace for itself, on
// purpose: it only changes what the Stuck page says (a re-run, not a
// builder, helps), never what is merged or started, and each copy's
// dispatcher reads the head again and notes it anew. With several copies,
// a copy that didn't get the CI failure's webhook may show the head as
// clean-up only until its own dispatcher reads it again (one dispatch
// run); reading the runs again for each Stuck page would cost a GitHub
// read per failing pull request on every page view.
func (s *Server) noteCleanup(repo string, pr int, head, kind string) {
	s.noteCI(repo, pr, head, cleanupMark{head: head, kind: kind})
}

// noteCI is noteCleanup with the whole mark (need.head is ignored: head is
// the head it is kept for), so an otherApp mark keeps the apps' names.
func (s *Server) noteCI(repo string, pr int, head string, need cleanupMark) {
	key := checkKey(repo, pr)
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	if need.kind == needsNothing {
		q.dispatch.cleanup.del(key)
		return
	}
	need.head = head
	q.dispatch.cleanup.put(key, need)
}

// noteOrgRefused records whether its organization's cap of repositories
// refused repo at this run (with the refusal's words, why), and says
// whether that is new (refused now but not at its last run), so the
// refusal is logged once. A repository taken on again is forgotten, so a
// later refusal is logged again. At dispatchSeenMax entries one is
// evicted to make room: a repository dropped from the list is logged
// again if it is still refused, nothing more.
func (s *Server) noteOrgRefused(repo, why string, refused bool) bool {
	key := strings.ToLower(repo)
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	if !refused {
		delete(q.dispatch.orgRefused, key)
		return false
	}
	_, known := q.dispatch.orgRefused[key]
	if q.dispatch.orgRefused == nil {
		q.dispatch.orgRefused = map[string]string{}
	}
	if !known && len(q.dispatch.orgRefused) >= dispatchSeenMax {
		for k := range q.dispatch.orgRefused {
			delete(q.dispatch.orgRefused, k)
			break
		}
	}
	q.dispatch.orgRefused[key] = why
	return !known
}

// orgRefusal is the words of the refusal repo's organization's cap of
// repositories gave at its last run, or "" (StartsHold).
func (s *Server) orgRefusal(repo string) string {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.dispatch.orgRefused[strings.ToLower(repo)]
}

// forgetCleanup drops what noteCleanup kept for pull request pr when it
// was kept for head: CI on that head failed again (a re-run included), so
// the last read no longer says clean-up only. A failure on another head
// (a late one for an older head) leaves the mark alone. An unknown head
// ("") forgets the mark whatever head it was kept for: failing shown is
// the safe side.
func (s *Server) forgetCleanup(repo string, pr int, head string) {
	key := checkKey(repo, pr)
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	if m, ok := q.dispatch.cleanup.get(key); ok && (head == "" || m.head == head) {
		q.dispatch.cleanup.del(key)
	}
}

// cleanupHead says whether the dispatcher last read pull request pr's
// head as failing only in a clean-up step, with no runner, or only in
// checks from other apps that aren't required (noteCleanup): it gives
// which (cleanupStep, noRunner, otherApp), or needsNothing. It reads
// nothing.
func (s *Server) cleanupHead(repo string, pr int, head string) string {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	m, ok := q.dispatch.cleanup.get(checkKey(repo, pr))
	if !ok || head == "" || m.head != head || m.kind == otherAppPending || m.kind == pendingNone {
		return needsNothing
	}
	return m.kind
}

// otherAppPendingHead gives the names of the other apps whose checks are
// all that still run on pull request pr's head, and since when its own CI
// finished, as the dispatcher last read it (readOtherAppsPending); "" when
// that isn't what it read. It reads nothing. The Stuck page shows them
// (stuck.PR.OtherApp with TestsRunning).
func (s *Server) otherAppPendingHead(repo string, pr int, head string) (string, time.Time) {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	m, ok := q.dispatch.cleanup.get(checkKey(repo, pr))
	if !ok || head == "" || m.head != head || m.kind != otherAppPending {
		return "", time.Time{}
	}
	return m.app, m.since
}

// pendingHead is a pull request whose tests are still running on head, as
// its kept decision says.
type pendingHead struct {
	pr   int
	head string
}

// readOtherAppsPending reads, for the pull requests in list whose tests
// are still running, whether the head's own CI has finished and only
// checks from other apps that aren't required still run (#1733), and
// keeps what it read for the Stuck page (otherAppPendingHead), which reads
// nothing itself. A head already found that way isn't read again (a new
// push is a new head; once the check finishes the decision isn't pending
// any more); one where nothing was found is read again after
// dispatchPendingReread, and at most dispatchPendingReads heads are read
// per run, so a burst of running CI spends few reads. A read that fails
// keeps nothing new: nothing is shown (pending still isn't green, so no
// rule changes either way). Only a cancelled ctx is an error.
func (s *Server) readOtherAppsPending(ctx context.Context, repo, owner, name string, list []pendingHead) error {
	reader, _ := s.Router.SrcOf(repo).(otherAppPendingReader)
	if reader == nil {
		return nil
	}
	now := s.Now()
	reads := 0
	for _, p := range list {
		if reads == dispatchPendingReads {
			break
		}
		q := s.queue()
		q.mu.Lock()
		m, ok := q.dispatch.cleanup.get(checkKey(repo, p.pr))
		q.mu.Unlock()
		if ok && m.head == p.head && (m.kind == otherAppPending || (m.kind == pendingNone && now.Sub(m.read) < dispatchPendingReread)) {
			continue
		}
		reads++
		apps, since, err := reader.OtherAppsPending(ctx, owner, name, p.pr, p.head, CheckName, s.appID())
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.Log.Warn("dispatch: couldn't read a running pull request's checks; trying next time", "repo", repo, "pr", p.pr, "err", err)
			continue
		}
		mark := cleanupMark{kind: pendingNone, read: now}
		if apps != "" {
			mark = cleanupMark{kind: otherAppPending, app: apps, since: since, read: now}
		}
		s.noteCI(repo, p.pr, p.head, mark)
	}
	return nil
}

// otherAppHead gives the names of the other apps whose checks are all
// that failed on pull request pr's head, as the dispatcher last read it
// (cleanupHead's otherApp), or "" when that isn't what it read. It reads
// nothing. The Stuck page shows them (stuck.PR.OtherApp).
func (s *Server) otherAppHead(repo string, pr int, head string) string {
	return cleanupApp(s.queue(), repo, pr, head, otherApp)
}

// cleanupApp is the app of the mark the dispatcher last kept in q for pull
// request pr's head when it is of kind: the other apps' names for
// otherApp, the setup step's name for setupFailed (#816); "" otherwise.
// It reads nothing.
func cleanupApp(q *checkQueue, repo string, pr int, head, kind string) string {
	q.mu.Lock()
	defer q.mu.Unlock()
	m, ok := q.dispatch.cleanup.get(checkKey(repo, pr))
	if !ok || head == "" || m.head != head || m.kind != kind {
		return ""
	}
	return m.app
}

// flakyKnown is the jobs (with their tests, when known) that failed and
// then passed on one commit of the default branch in the last
// dispatch.FlakyWindow, from the repository's `flaky` events: those with
// no pull request. Jobs that repeat are merged.
func flakyKnown(evs []events.Event, now time.Time) []dispatch.FlakyKnown {
	var out []dispatch.FlakyKnown
	at, jobOnly := map[string]int{}, map[string]bool{}
	for _, e := range evs {
		if e.Kind != events.Flaky || e.PR != 0 || e.At.Before(now.Add(-dispatch.FlakyWindow)) {
			continue
		}
		_, job, tests := events.ParseFlaky(e.Detail)
		if job == "" {
			continue
		}
		i, ok := at[job]
		if !ok {
			at[job] = len(out)
			out = append(out, dispatch.FlakyKnown{Job: job})
			i = len(out) - 1
		}
		if len(tests) == 0 {
			// An event without test names is the job alone: the job
			// matches by job, whatever the other events name.
			jobOnly[job] = true
		}
		if !jobOnly[job] {
			for _, t := range tests {
				// The same form the failed jobs' tests are saved in.
				if u := route.FlakyUnitName(t); u != "" {
					t = u
				}
				if !slices.Contains(out[i].Tests, t) {
					out[i].Tests = append(out[i].Tests, t)
				}
			}
		} else {
			out[i].Tests = nil
		}
	}
	return out
}

// failedTestReads is the most check runs whose failing tests failedJobs
// reads for one head, so one run makes few calls to the code host.
const failedTestReads = 5

// failedJobs names the jobs that failed in ci (the checks of sha) and, when
// the git host can say, the tests each failed in. Empty when the failures
// aren't all known (more checks than were read, or a failing status, which
// has no job): the start text then never says it is flaky.
func (s *Server) failedJobs(ctx context.Context, owner, name, sha string, ci github.CI) []dispatch.FailedJob {
	if ci.FailedMore || ci.StatusFailed || len(ci.Failed) == 0 {
		return nil
	}
	src, ok := s.Router.SrcOf(owner + "/" + name).(route.JobAttempts)
	if !ok {
		return s.failedJobsFrom(ctx, owner, name, ci, nil, false)
	}
	attempts, err := src.JobAttempts(ctx, owner, name, sha)
	return s.failedJobsFrom(ctx, owner, name, ci, attempts, err == nil)
}

// failedJobsFrom is failedJobs with sha's job attempts already read (read
// false: they couldn't be, and each job is named alone).
func (s *Server) failedJobsFrom(ctx context.Context, owner, name string, ci github.CI, attempts []codehost.JobAttempt, read bool) []dispatch.FailedJob {
	if ci.FailedMore || ci.StatusFailed || len(ci.Failed) == 0 {
		return nil
	}
	out := make([]dispatch.FailedJob, 0, len(ci.Failed))
	for _, c := range ci.Failed {
		out = append(out, dispatch.FailedJob{Name: c.Name})
	}
	if !read {
		return out // the job alone is still the unit
	}
	reads := 0
	for i := range out {
		newest := newestFailed(attempts, out[i].Name)
		if newest == nil || reads == failedTestReads {
			continue
		}
		reads++
		// Read once and saved per attempt (Router.FailedTestNames), in the
		// form the flaky events are matched in (flakyKnown).
		out[i].Tests = s.Router.FailedTestNames(ctx, owner, name, newest.ID)
	}
	return out
}

// branchHeadReader is a git host that names a branch's newest commit.
type branchHeadReader interface {
	BranchHead(ctx context.Context, owner, name, branch string) (string, error)
}

// mainFailedJobs reads the jobs failing on the default branch's newest
// commit, for the fixer's start text. None when it can't be read: the text
// then says nothing about flaky tests.
func (s *Server) mainFailedJobs(ctx context.Context, owner, name, branch string) []dispatch.FailedJob {
	heads, _ := s.Router.SrcOf(owner + "/" + name).(branchHeadReader)
	if heads == nil || branch == "" {
		return nil
	}
	sha, err := heads.BranchHead(ctx, owner, name, branch)
	if err != nil || sha == "" {
		return nil
	}
	return s.commitFailedJobs(ctx, owner, name, branch, sha)
}

// mainFailures is the jobs failing on main's current red (the one commit
// its failing runs are on, Router.MainFailingHead: no read), with their
// failing tests, kept for dispatchFailedReread (keptFailed) so they're read
// once, not on every run. Other pull requests' failures are matched
// against them (#4738). None when they can't be known: each pull
// request's failure then counts as its own (fail closed).
func (s *Server) mainFailures(ctx context.Context, repo, owner, name, branch string) []dispatch.FailedJob {
	sha, err := s.Router.MainFailingHead(ctx, repo)
	if err != nil || sha == "" {
		return nil
	}
	if jobs, ok := s.keptFailed(repo, sha); ok {
		return jobs
	}
	jobs := s.commitFailedJobs(ctx, owner, name, branch, sha)
	if ctx.Err() == nil {
		s.keepFailed(repo, sha, jobs)
	}
	return jobs
}

// commitFailedJobs reads the jobs failing on the default branch's commit
// sha (failedJobs). None when its CI isn't failing or can't be read.
func (s *Server) commitFailedJobs(ctx context.Context, owner, name, branch, sha string) []dispatch.FailedJob {
	reader, _ := s.Router.SrcOf(owner + "/" + name).(ciReader)
	if reader == nil || branch == "" {
		return nil
	}
	ci, err := reader.CommitCIFor(ctx, owner, name, sha, CheckName, s.appID(), branch, nil, nil)
	if err != nil || ci.State != github.ChecksFailing {
		return nil
	}
	return s.failedJobs(ctx, owner, name, sha, ci)
}
