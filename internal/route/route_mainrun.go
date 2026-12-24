package route

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/events"
)

// Main breaks (docs/design/stats/README.md, the main_red / main_green row
// and build step 12): the default branch's runs, followed one workflow at
// a time as they finish, record main_red when one fails while none was
// failing, and main_green when every failing one has passed again.

// mainRunsRead is how many of the default branch's newest runs are read to
// learn whether it is red after a restart: the same read as mainRed's.
const mainRunsRead = 10

// maxMainWorkflows caps the workflows followed per repository. Passing ones
// are forgotten first; past the cap, new names are left out.
const maxMainWorkflows = 100

// mainRun is the newest finished run NoteMainRun knows of one workflow.
type mainRun struct {
	id      string
	attempt int
	at      time.Time
	failed  bool
}

// mainState is one repository's default branch as NoteMainRun follows it.
type mainState struct {
	runs map[string]mainRun // runKey (kind and name) → its newest finished run
	// recordedRed is whether the last main_red / main_green recorded for the
	// repository was main_red: events are made when the workflows' state
	// differs from it, so a restart neither repeats nor loses one.
	recordedRed bool
	// pullsFails counts MergedPullForCommit failures in a row; pullsOff is when
	// it may be read again (backoff like the merge check's).
	pullsFails int
	pullsOff   time.Time
}

func (m *mainState) red() bool {
	for _, r := range m.runs {
		if r.failed {
			return true
		}
	}
	return false
}

// olderThan reports whether run comes after the run known as was: a
// re-run of the same run (same ID, higher attempt), then by creation time,
// then by ID.
func (was mainRun) olderThan(run codehost.Run) bool {
	if was.id == run.ID {
		return was.attempt < run.Attempt
	}
	if !was.at.IsZero() && !run.Created.IsZero() && !was.at.Equal(run.Created) {
		return was.at.Before(run.Created)
	}
	return idBefore(was.id, run.ID)
}

// idBefore reports whether run ID a is an older number than b (a shorter
// one is smaller). For IDs that aren't numbers it only picks one, always the
// same way.
func idBefore(a, b string) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

// mainVerdict is whether a finished run says the branch passes (false) or
// fails (true); ok is false for runs that aren't a verdict (skipped,
// neutral, cancelled, not finished), as failingRuns reads them.
func mainVerdict(run codehost.Run) (failed, ok bool) {
	if run.Failing() {
		return true, true
	}
	return false, run.Result == codehost.RunPassed
}

func (r *Router) mainLock(key string) func() {
	r.mu.Lock()
	if r.mainLocks == nil {
		r.mainLocks = map[string]*sync.Mutex{}
	}
	l, ok := r.mainLocks[key]
	if !ok {
		l = &sync.Mutex{}
		r.mainLocks[key] = l
	}
	r.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// NoteMainRun follows one finished workflow run, check run or commit
// status (run.Kind, as BranchChecks reads them) on repo's default branch
// (branch) and returns the event it makes, if any: main_red when run fails
// and no workflow was failing, main_green when run passes and no workflow
// is failing any more, nil otherwise. Detail is run's commit (12
// characters). Runs that aren't a verdict, and runs older than the newest
// one known of their workflow, change nothing.
//
// What was failing before run is kept in memory. After a restart it is
// read once from the branch's newest runs (BranchRuns, as mainRed reads
// them), leaving out run and anything newer, so a restart doesn't record a
// second main_red or miss a main_green. If that read fails, nothing is
// recorded and the next run tries again.
//
// main_red names the pull request whose merge commit is run's commit,
// read once with MergedPullForCommit when the Source has it (CommitPulls). A refused read
// backs off (30 s, doubling, at most 10 minutes); the event is then
// recorded without a pull request.
//
// With ci.rerun_failed_on_main on, a failing workflow run of the branch's
// newest commit is first re-run once (noteRerun, rerunmain.go): that reads
// the branch's runs and head and makes the one re-run call.
//
// recorded, when not nil, says whether the last main_red / main_green
// already recorded for repo was main_red (known false when none is); it is
// read once, when the state is first built after a start.
func (r *Router) NoteMainRun(ctx context.Context, repo, branch string, run codehost.Run, recorded func() (red, known bool)) (*events.Event, error) {
	failed, ok := mainVerdict(run)
	if !ok || strings.TrimSpace(run.Name) == "" || run.Name == ownCheck {
		return nil, nil
	}
	key := strings.ToLower(repo)
	r.forgetMainChecks(repo) // an event about main: its checks are read again
	if failed && run.Kind != codehost.KindStatus && r.onlyQuarantinedFailed(ctx, repo, run) {
		// Only quarantined tests failed (#3940): main isn't red, and
		// nothing is re-run.
		failed = false
	}
	// A failing run of the newest commit may be re-run once first
	// (ci.rerun_failed_on_main); a re-run's result ends its wait.
	r.noteRerun(ctx, repo, branch, run, failed)
	unlock := r.mainLock(key)
	defer unlock()
	owner, name, _ := strings.Cut(repo, "/")
	r.mu.Lock()
	st := r.mains[key]
	r.mu.Unlock()
	var seeded []codehost.Run // the runs read to seed the state, this call only
	if st == nil {
		runs, err := r.mainRuns(ctx, owner, name, branch)
		if err != nil {
			return nil, fmt.Errorf("reading the runs on %s: %w", branch, err)
		}
		runs = r.quietQuarantined(ctx, repo, runs)
		st = seedMain(runs, run)
		seeded = runs
		st.recordedRed = st.red()
		if recorded != nil {
			if red, known := recorded(); known {
				st.recordedRed = red
			}
		}
		r.mu.Lock()
		if r.mains == nil {
			r.mains = map[string]*mainState{}
		}
		r.mains[key] = st
		r.mu.Unlock()
	}
	// On the seeding call (right after a restart) a delivered run counts
	// only if GitHub's fresh non-empty list still holds it by ID: a
	// redelivered old run of a workflow that was renamed or deleted, or
	// whose newer run is past mainRunsRead, is absent from the list and
	// would otherwise set main's state from a stale body (#1820). Ignored,
	// main's state stays as the list says. An empty list is no evidence
	// (Actions unreadable, or the run not listed yet), so the run counts as
	// before and the next read catches up.
	// A run created after every listed run of its workflow is a new one
	// the list doesn't show yet, not a stale redelivery, so it counts.
	staleAfterSeed := len(seeded) > 0 && !hasRunID(seeded, run.ID) && !newestOfWorkflow(seeded, run)
	if was, seen := st.runs[runKey(run)]; (seen && !was.olderThan(run)) || staleAfterSeed {
		// This run, or an older one, delivered late. Right after a restart
		// the runs just read may say main changed while Mergepace was down
		// (a newer run's delivery is still to come and will be skipped as
		// seen): record that change now.
		if seeded != nil && st.red() != st.recordedRed {
			return r.seededChange(ctx, st, repo, owner, name, seeded), nil
		}
		return nil, nil
	}
	if _, seen := st.runs[runKey(run)]; !seen && len(st.runs) >= maxMainWorkflows {
		for n, w := range st.runs {
			if !w.failed {
				delete(st.runs, n)
				break
			}
		}
		if len(st.runs) >= maxMainWorkflows {
			return nil, nil
		}
	}
	st.runs[runKey(run)] = mainRun{id: run.ID, attempt: run.Attempt, at: run.Created, failed: failed}
	isRed := st.red()
	now := r.now()
	sha := run.SHA[:min(len(run.SHA), 12)]
	switch {
	case !st.recordedRed && isRed:
		st.recordedRed = true
		return &events.Event{At: now, Repo: repo, Kind: events.MainRed, PR: r.mergedAs(ctx, st, owner, name, run.SHA, now), Detail: sha}, nil
	case st.recordedRed && !isRed:
		st.recordedRed = false
		return &events.Event{At: now, Repo: repo, Kind: events.MainGreen, Detail: sha}, nil
	}
	return nil, nil
}

// newestOfWorkflow reports whether run was created after every run in runs
// of its workflow, and runs holds at least one. A workflow the list doesn't
// show at all gives no evidence, so its run doesn't count as newest.
func newestOfWorkflow(runs []codehost.Run, run codehost.Run) bool {
	found := false
	for _, o := range runs {
		if runKey(o) != runKey(run) {
			continue
		}
		if !run.Created.After(o.Created) {
			return false
		}
		found = true
	}
	return found
}

// hasRunID reports whether runs holds a run with ID id.
func hasRunID(runs []codehost.Run, id string) bool {
	for _, o := range runs {
		if o.ID == id {
			return true
		}
	}
	return false
}

// seededChange records the change the just-read runs show against what was
// recorded: main_red with the newest failing run's commit, or main_green
// with the newest finished run's commit.
func (r *Router) seededChange(ctx context.Context, st *mainState, repo, owner, name string, runs []codehost.Run) *events.Event {
	red := st.red()
	var pick codehost.Run
	for _, o := range runs {
		w, seen := st.runs[runKey(o)]
		if !seen || w.id != o.ID || (red && !w.failed) {
			continue
		}
		if pick.ID == "" || o.Created.After(pick.Created) {
			pick = o
		}
	}
	st.recordedRed = red
	now := r.now()
	sha := pick.SHA[:min(len(pick.SHA), 12)]
	if red {
		return &events.Event{At: now, Repo: repo, Kind: events.MainRed, PR: r.mergedAs(ctx, st, owner, name, pick.SHA, now), Detail: sha}
	}
	return &events.Event{At: now, Repo: repo, Kind: events.MainGreen, Detail: sha}
}

// seedMain is what runs (the branch's newest) say about each workflow
// apart from run itself: every other finished run stays, of any workflow and
// even newer ones of run's own workflow, because their deliveries may have
// come before the start and won't come again (whether that turned the branch
// red or green is in recordedRed, from what was recorded). A run older than
// the newest finished run of its workflow is then rejected by olderThan.
func seedMain(runs []codehost.Run, run codehost.Run) *mainState {
	before := make([]codehost.Run, 0, len(runs))
	for _, o := range runs {
		// Only run itself is left out. Newer finished runs of its workflow
		// stay: runs can finish out of order, and their deliveries may have
		// come before the restart and won't come again, so olderThan then
		// rejects run (a late delivery or a re-run of an old run) exactly as
		// it does without a restart.
		if o.ID == run.ID {
			continue
		}
		before = append(before, o)
	}
	st := &mainState{runs: map[string]mainRun{}}
	failing := map[string]bool{}
	for _, f := range failingRuns(before) { // sorts before newest first
		failing[f.ID] = true
	}
	for _, o := range before {
		if _, ok := mainVerdict(o); !ok || o.Name == "" {
			continue
		}
		if _, seen := st.runs[runKey(o)]; seen || len(st.runs) >= maxMainWorkflows {
			continue
		}
		st.runs[runKey(o)] = mainRun{id: o.ID, attempt: o.Attempt, at: o.Created, failed: failing[o.ID]}
	}
	return st
}

// mergedAs is the pull request whose merge commit is sha, or 0 when the
// Source can't tell, none is, or reads are backing off.
func (r *Router) mergedAs(ctx context.Context, st *mainState, owner, name, sha string, now time.Time) int {
	cp, ok := r.SrcOf(owner + "/" + name).(CommitPulls)
	if !ok || sha == "" || now.Before(st.pullsOff) {
		return 0
	}
	pr, err := cp.MergedPullForCommit(ctx, owner, name, sha)
	if err != nil {
		st.pullsFails++
		st.pullsOff = now.Add(mainBackoff(st.pullsFails))
		return 0
	}
	st.pullsFails, st.pullsOff = 0, time.Time{}
	return pr
}

// mainBackoff is how long MergedPullForCommit waits after the n-th failure in a
// row: 30 s, doubling, at most 10 minutes (the merge check's backoff).
func mainBackoff(n int) time.Duration {
	d := 30 * time.Second
	for i := 1; i < n && d < 10*time.Minute; i++ {
		d *= 2
	}
	return min(d, 10*time.Minute)
}
