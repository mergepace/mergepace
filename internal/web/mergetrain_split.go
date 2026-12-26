package web

// A red merge train splits in halves (#5871; docs/design/launch, "Merge
// train when the code host has no queue", "Red train"). Each half is tested
// as its own train (mergepace/train/<n>, made from the base branch's head at
// the time), one after another, down to single pull requests
// (mergequeue.Running.Red):
//   - a green half lands as a green train does (trainLand, landPull), and
//     the next half is built on what it landed;
//   - a single pull request that is red is tested once more, alone: green
//     then, it lands, and its check was flaky (a `flaky` event) only when
//     the retry tested the same commits as the failed run (its head on the
//     same base head, saved with the retry as RetryBase and RetryHead;
//     #6271): a pass on other commits says nothing about the failure;
//   - red again, it is blamed: it leaves the train with the reason "failed in
//     train: <check>" and merges on its own again, as before trains (it never
//     joins another train on that head: its train ended "red"); the rest go
//     on.
//
// The halves still to test and the pull requests blamed are saved with the
// running train (store.MergeTrain's Halves, RetryCheck, RetryBase,
// RetryHead, Blamed, SplitOf),
// and the next half's train starts in the same transaction that ends the
// one before (NextMergeTrain), so a restart or another server copy carries
// on the split from the saved train; only the copy that moves the saved
// train from testing to landing acts on its CI. Every save that changes
// the halves is guarded (store.MergeTrainIf): it applies only while the
// train is still in the state and with the halves that copy read, else
// the copy reads it again and decides again, so a pull request that left a
// half is never written back by a copy working from an older read (#5981).
//
// Nothing gets looser: a red or unfinished train merges nothing; a new push,
// changes asked, a lost approval or a close takes a pull request out of the
// split; trains turned off, a red main, the stop after a bad merge or the
// hourly cap (trainOps.halted) stop the split, and its pull requests go back to
// merging as without it. Each train's branch is deleted when it ends. A
// split reads nothing more per event than the CI result each train waits
// for, and the base branch's head when it builds the next half.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// trainRed acts on repo's red train run (trainCIDone), once: only the copy
// that moves the saved train from testing to landing. Nothing merges from
// it. A failure that is only known flaky tests or lost machines runs the
// train's failed jobs again once, on the same commit (trainRunAgain).
// Otherwise two or more pull requests split: the likely culprit alone after
// the others when there is one (mergequeue.Suspect), else in halves; a
// single one is tested once more, or, red on that retry too, is blamed;
// then the next half is built (trainNext).
func (s *Server) trainRed(ctx context.Context, repo string, run mergequeue.Running, check string) {
	ts := s.trainStore()
	if ts == nil {
		return
	}
	ok, err := ts.MoveMergeTrain(ctx, repo, run.Number, store.MergeTrainTesting, store.MergeTrainLanding, s.Now())
	if err != nil || !ok {
		return // another copy acts on it
	}
	ro, _ := s.train().opsFor(s).(trainRedOps)
	var fs []mergequeue.Failure
	if ro != nil {
		fs = ro.failures(ctx, repo, run.Head)
	}
	if ro != nil && !run.RanAgain && mergequeue.RunAgain(fs) {
		// Saved as read, not as trainCIDone changed it (a stopped run's mark).
		if saved, ok := s.trainReread(ctx, repo, run.Number); ok && saved.Head == run.Head &&
			trainRunAgain(ctx, ro, ts, s.Now(), s.Log, repo, saved) {
			s.forgetTrainKnown(repo)
			return
		}
	}
	suspect := trainSuspect(ctx, s.train(), s.trainHost(), repo, run.Pulls, fs)
	next := run.Red(check, suspect)
	why := "split"
	if next.Blamed != nil {
		// Ended "red" with only the blamed pull request in it: it never
		// joins another train on this head (MergeTrainFailed).
		why = "red"
		s.trainBlame(ctx, repo, run, *next.Blamed)
	}
	s.Log.Info("merge train: its tests failed, so nothing merges from it; its pull requests are tested apart", "repo", repo, "train", run.Number, "prs", run.Numbers(), "check", check, "suspect", suspect, "halves", len(next.Halves))
	s.trainNext(ctx, repo, run, why, func(r mergequeue.Running) mergequeue.Next { return r.Red(check, suspect) })
}

// trainRedOps is the optional part of trainOps a red train reads and
// re-runs with (serverTrainOps has it; without it a red train splits as
// before).
type trainRedOps interface {
	// failures are what failed on commit sha of repo, one for each failed
	// test (or job that named none); nil when not known.
	failures(ctx context.Context, repo, sha string) []mergequeue.Failure
	// rerun asks the code host to run sha's failed jobs again; it says
	// whether the host started them.
	rerun(ctx context.Context, repo, sha string) bool
}

// trainRunAgain runs red train saved's failed jobs again once, on the
// same commit (ro.rerun), and says whether it did: the caller found every
// failure a known flaky test or a lost machine (mergequeue.RunAgain) and
// moved the train to landing. It goes back to testing with RanAgain saved
// in ts, so a second failure, here or after a restart, splits it. A code
// host that doesn't run the jobs again or a save that fails says no: the
// split goes on at once. A pass after it is a flaky event, recorded as for
// any re-run that passes on the same commit (noteFlaky).
func trainRunAgain(ctx context.Context, ro trainRedOps, ts MergeTrainStore, now time.Time, log *slog.Logger, repo string, saved mergequeue.Running) bool {
	if !ro.rerun(ctx, repo, saved.Head) {
		log.Info("merge train: its failures look flaky, but the code host didn't run them again, so the train is tested apart", "repo", repo, "train", saved.Number)
		return false
	}
	saved.RanAgain = true
	t := savedOf(saved, store.MergeTrainTesting)
	t.If = &store.MergeTrainIf{State: store.MergeTrainLanding, Halves: savedHalves(saved.Halves)}
	if err := ts.SaveMergeTrain(ctx, repo, t, now); err != nil {
		log.Warn("merge train: couldn't save that its failed jobs run again, so the train is tested apart", "repo", repo, "train", saved.Number, "err", err)
		return false
	}
	log.Info("merge train: only known flaky tests or lost machines failed, so its failed jobs run again once", "repo", repo, "train", saved.Number, "prs", saved.Numbers())
	return true
}

// trainSuspect is the likely culprit among a red train's pulls
// (mergequeue.Suspect), with each one's changed files read from h as for a
// build (trainPullFiles); 0 for none, and when no failure names a file
// nothing is read.
func trainSuspect(ctx context.Context, st *trainState, h codehost.Host, repo string, pulls []mergequeue.TrainPull, fs []mergequeue.Failure) int {
	if h == nil || len(pulls) < 2 || !slices.ContainsFunc(fs, func(f mergequeue.Failure) bool { return f.File != "" }) {
		return 0
	}
	info, err := h.Repo(ctx, repo)
	if err != nil || info.ID == "" {
		return 0
	}
	withFiles := slices.Clone(pulls)
	for i := range withFiles {
		withFiles[i].Files = trainPullFiles(ctx, st, h, repo, info.ID, withFiles[i].Number, withFiles[i].Head)
	}
	return mergequeue.Suspect(withFiles, fs)
}

// trainBlame takes pull request b out of the split: it failed alone, on
// its retry too. It leaves with "failed in train: <check>" and merges on
// its own again, as before trains (checked again now).
func (s *Server) trainBlame(ctx context.Context, repo string, run mergequeue.Running, b mergequeue.Blamed) {
	s.trainFix(repo, []mergequeue.TrainPull{b.TrainPull}, b.Check).Blame(ctx, b)
	s.trainRestartWait(ctx, repo, b.Number) // its own tests failed
	s.Log.Info("merge train: a pull request failed alone, so it leaves the train", "repo", repo, "train", run.Number, "pr", b.Number, "check", b.Check)
	s.queueCheck(repo, b.Number)
}

// trainFlaky records that pull request f's check failed when it was tested
// alone and passed on the retry (run) of the same commits: a flaky check,
// not its failure ("Flaky tests don't stop the team"). The caller has
// f from run.Green, which names one only when the retry tested the same
// pull request head on the same base head as the failed run (#6271).
func (s *Server) trainFlaky(repo string, run mergequeue.Running, f mergequeue.Blamed) {
	s.Log.Info("merge train: a check failed alone and passed when tested once more, so it counts as flaky", "repo", repo, "train", run.Number, "pr", f.Number, "check", f.Check)
	if s.Events != nil {
		s.Events.Add(events.Event{Repo: repo, Kind: events.Flaky, PR: f.Number, Detail: events.FlakyDetail(run.Head, f.Check, nil)})
	}
}

// trainNext ends train run of repo with why and moves its split on to the
// next half (step(run).Halves[0]), saved in the same step, then builds it.
// With no half left, the train just ends. Trains turned off, a red main or
// the stop after a bad merge stop the split: the pull requests still
// waiting are checked again, and merge as without a train. The caller
// moved run to landing: it ends only while it is still there with the
// halves this copy read, so a pull request another copy took out of a half
// meanwhile (trainOutOfSplit) is never written back; then the halves are
// read again and step decides again. run.Branch is deleted and its CI
// stopped (mergequeue.StopEndedCI), unless it is "" (a landed train's:
// Land deleted it, and its CI is left alone).
func (s *Server) trainNext(ctx context.Context, repo string, run mergequeue.Running, why string, step func(mergequeue.Running) mergequeue.Next) {
	ts, ops := s.trainStore(), s.train().opsFor(s)
	for try := 1; ; try++ {
		next := step(run)
		if len(next.Halves) == 0 {
			s.trainEnd(ctx, repo, run, why)
			return
		}
		waiting := slices.Concat(next.Halves...)
		if ts == nil || !s.trainOn(ctx, repo) || ops.halted(ctx, repo) {
			s.Log.Info("merge train: trains are off, main's tests fail or merging stopped, so the split stops", "repo", repo, "train", run.Number)
			s.trainEnd(ctx, repo, run, why)
			s.trainRequeue(repo, waiting)
			return
		}
		saved := store.MergeTrain{BaseBranch: run.BaseBranch, RetryCheck: next.RetryCheck, RetryBase: next.RetryBase, RetryHead: next.RetryHead, SplitOf: run.SplitOf,
			If: &store.MergeTrainIf{State: store.MergeTrainLanding, Halves: savedHalves(run.Halves)}}
		if saved.SplitOf == 0 {
			saved.SplitOf = run.Number
		}
		saved.Halves = savedHalves(next.Halves)
		blamed := slices.Clone(run.Blamed)
		if next.Blamed != nil {
			blamed = append(blamed, *next.Blamed)
		}
		for _, b := range blamed {
			saved.Blamed = append(saved.Blamed, store.MergeTrainBlamed{PR: b.Number, Head: b.Head, Check: b.Check})
		}
		n, err := ts.NextMergeTrain(ctx, repo, run.Number, why, saved, s.Now())
		if errors.Is(err, store.ErrMergeTrainEnded) {
			return // another copy moved it on, or ended it
		}
		if errors.Is(err, store.ErrMergeTrainMoved) && try < trainMovedTries {
			// A pull request left a half meanwhile: decide again on the
			// halves as saved now.
			fresh, ok := s.trainReread(ctx, repo, run.Number)
			if !ok {
				return
			}
			run.Halves = fresh.Halves
			continue
		}
		if err != nil {
			s.Log.Warn("merge train: couldn't save the next half, so the split stops", "repo", repo, "train", run.Number, "err", err)
			s.trainEnd(ctx, repo, run, why)
			s.trainRequeue(repo, waiting)
			return
		}
		s.forgetTrainKnown(repo)
		s.trainDropBranch(ctx, repo, run.Branch)
		mergequeue.StopEndedCI(ctx, s.trainHost(), repo, run, s.goBackground, s.Log) // "" for a landed train's: left alone
		s.trainBuildHalf(ctx, repo, runningOf(store.MergeTrain{Number: n, State: store.MergeTrainBuilding, BaseBranch: saved.BaseBranch,
			Halves: saved.Halves, RetryCheck: saved.RetryCheck, RetryBase: saved.RetryBase, RetryHead: saved.RetryHead, Blamed: saved.Blamed, SplitOf: saved.SplitOf}))
		return
	}
}

// trainMovedTries is how many times a copy reads a split train again after
// another copy changed its halves under it (store.ErrMergeTrainMoved), before
// it gives up: then the split stops, or the pull request stays in it and
// landing decides it again at its exact head. Both fail closed.
const trainMovedTries = 3

// trainReread is repo's running train n as saved now, read again after a
// guarded save found it changed; ok is false when n doesn't run any more
// (another copy ended it or moved it on) or it can't be read.
func (s *Server) trainReread(ctx context.Context, repo string, n int) (mergequeue.Running, bool) {
	s.forgetTrainKnown(repo)
	ts := s.trainStore()
	if ts == nil {
		return mergequeue.Running{}, false
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	t, ok, err := ts.MergeTrainRunning(rctx, repo)
	cancel()
	if err != nil || !ok || t.Number != n {
		return mergequeue.Running{}, false
	}
	return runningOf(t), true
}

// trainBuildHalf builds the next half of a split, saved as run (building,
// its halves still to test): the first half's pull requests merged into
// run's branch from the base branch's head now. A half whose every pull
// request now conflicts is skipped. It ends the train when nothing is left
// to test, or when the half can't be built or saved (the pull requests
// waiting are checked again then).
func (s *Server) trainBuildHalf(ctx context.Context, repo string, run mergequeue.Running) {
	ts, h, ops := s.trainStore(), s.trainHost(), s.train().opsFor(s)
	stop := func(why string, left []mergequeue.TrainPull) {
		s.trainEnd(ctx, repo, run, why)
		s.trainRequeue(repo, left)
	}
	if ts == nil || h == nil {
		stop("not_built", run.AllPulls())
		return
	}
	info, err := h.Repo(ctx, repo)
	if err != nil || info.ID == "" {
		s.Log.Warn("merge train: couldn't read the repository on the code host, so the split stops", "repo", repo, "train", run.Number, "err", err)
		stop("unread", run.AllPulls())
		return
	}
	halves, retry, tries := run.Halves, run.RetryCheck, 1
	for len(halves) > 0 {
		group, rest := halves[0], halves[1:]
		t := s.trainFix(repo, group, "")
		base, err := ops.baseHead(ctx, repo, run.BaseBranch)
		if err != nil {
			s.Log.Warn("merge train: couldn't read the base branch, so the split stops", "repo", repo, "train", run.Number, "err", err)
			stop("unread", slices.Concat(halves...))
			return
		}
		built, err := t.BuildHalf(ctx, info.ID, run.Number, base, group)
		if err != nil {
			s.Log.Warn("merge train: couldn't build the next half, so the split stops", "repo", repo, "train", run.Number, "err", err)
			stop("not_built", slices.Concat(halves...))
			return
		}
		if built.Branch == "" {
			halves, retry = rest, "" // every one conflicts now: each left with its fix start
			continue
		}
		half := built.Half(run.BaseBranch, s.Now(), rest, retry, run)
		saved := savedOf(half, store.MergeTrainTesting)
		// Only while the train is still building with the halves it was
		// saved with: a pull request that left a half meanwhile is never
		// built at its old head (#5981).
		saved.If = &store.MergeTrainIf{State: store.MergeTrainBuilding, Halves: savedHalves(run.Halves)}
		err = ts.SaveMergeTrain(ctx, repo, saved, s.Now())
		if errors.Is(err, store.ErrMergeTrainMoved) && tries < trainMovedTries {
			// Build again from the halves as saved now.
			t.End(ctx, info.ID, built.Branch)
			fresh, ok := s.trainReread(ctx, repo, run.Number)
			if !ok {
				return // another copy ended it, or moved it on
			}
			run.Halves = fresh.Halves
			halves, retry, tries = run.Halves, run.RetryCheck, tries+1
			continue
		}
		if err != nil {
			s.Log.Warn("merge train: couldn't save the next half, so the split stops", "repo", repo, "train", run.Number, "err", err)
			t.End(ctx, info.ID, built.Branch)
			mergequeue.StopEndedCI(ctx, s.trainHost(), repo, half, s.goBackground, s.Log)
			stop("unsaved", slices.Concat(halves...))
			return
		}
		s.forgetTrainKnown(repo)
		for _, p := range half.Pulls {
			s.holdMerge(mergeAnswer{Repo: repo, PR: p.Number, Head: p.Head}, inTrainWhy(half), time.Time{})
		}
		s.Log.Info("merge train: testing a half of a red train", "repo", repo, "train", half.Number, "split_of", half.SplitOf, "prs", half.Numbers(), "retry", half.RetryCheck != "", "waiting", len(half.Halves))
		return
	}
	s.trainEnd(ctx, repo, run, "done")
}

// trainOutOfSplit takes pull request pr out of repo's split run (a new
// push, changes asked, a lost approval, closed): waiting in a later half, it
// is dropped from it; in the half testing now, that half's run no longer
// counts, so the split moves on without it (the rest of that half first).
// It says whether pr was in the split.
func (s *Server) trainOutOfSplit(ctx context.Context, repo string, run mergequeue.Running, state string, pr int, why string) bool {
	ts := s.trainStore()
	if ts == nil {
		return false
	}
	for try := 1; ; try++ {
		if _, waiting := run.Waiting(pr); !waiting {
			break
		}
		// Saved only while the train is still in the state and with the
		// halves read here: another copy building the next half or moving
		// the split on works from its own read, and must not write pr back.
		saved := savedOf(withHalves(run, mergequeue.Without(run.Halves, pr)), state)
		saved.If = &store.MergeTrainIf{State: state, Halves: savedHalves(run.Halves)}
		err := ts.SaveMergeTrain(ctx, repo, saved, s.Now())
		if err == nil {
			s.forgetTrainKnown(repo)
			s.trainUnready(repo, pr)
			s.Log.Info("merge train: a pull request left a half still to test", "repo", repo, "train", run.Number, "pr", pr, "why", why)
			return true
		}
		if !errors.Is(err, store.ErrMergeTrainMoved) || try >= trainMovedTries {
			return false // ended, or can't be saved: landing decides each pull request again anyway
		}
		// Changed meanwhile: read it again, pr may be building or testing now.
		s.forgetTrainKnown(repo)
		var running bool
		run, state, running, err = s.trainRunning(ctx, repo)
		if err != nil || !running || !splitting(run) {
			return false
		}
	}
	if _, in := run.Pull(pr); !in || state != store.MergeTrainTesting {
		return false
	}
	ok, err := ts.MoveMergeTrain(ctx, repo, run.Number, store.MergeTrainTesting, store.MergeTrainLanding, s.Now())
	if err != nil || !ok {
		return false
	}
	s.trainUnready(repo, pr)
	s.Log.Info("merge train: a pull request left the half testing now, so the split goes on without it", "repo", repo, "train", run.Number, "pr", pr, "why", why)
	rest := mergequeue.Without([][]mergequeue.TrainPull{run.Pulls}, pr)
	s.trainNext(ctx, repo, run, "out", func(r mergequeue.Running) mergequeue.Next {
		return mergequeue.Next{Halves: append(slices.Clone(rest), r.Halves...)}
	})
	return true
}

// splitting says whether run is a half of a red train's split, or has
// halves still to test.
func splitting(run mergequeue.Running) bool {
	return run.SplitOf > 0 || len(run.Halves) > 0
}

// trainHas says whether pull request pr is in run, testing now or waiting
// in a half still to test, and at which head.
func trainHas(run mergequeue.Running, pr int) (mergequeue.TrainPull, bool) {
	if p, ok := run.Pull(pr); ok {
		return p, true
	}
	return run.Waiting(pr)
}

// trainDropBranch deletes a train's branch: its train ended or moved on.
func (s *Server) trainDropBranch(ctx context.Context, repo, branch string) {
	h := s.trainHost()
	if h == nil || branch == "" {
		return
	}
	if info, err := h.Repo(ctx, repo); err == nil && info.ID != "" {
		mergequeue.Train{Host: h}.End(ctx, info.ID, branch)
	}
}

// withHalves is run with halves still to test.
func withHalves(run mergequeue.Running, halves [][]mergequeue.TrainPull) mergequeue.Running {
	run.Halves = halves
	return run
}

// savedHalves are halves as saved.
func savedHalves(halves [][]mergequeue.TrainPull) [][]store.MergeTrainPull {
	var out [][]store.MergeTrainPull
	for _, h := range halves {
		out = append(out, savedPulls(h))
	}
	return out
}

// savedPulls are pulls as saved.
func savedPulls(ps []mergequeue.TrainPull) []store.MergeTrainPull {
	return mapPulls(ps, func(p mergequeue.TrainPull) store.MergeTrainPull {
		return store.MergeTrainPull{PR: p.Number, Head: p.Head, After: p.After}
	})
}

// trainPulls are saved pull requests as the train kind reads them.
func trainPulls(ps []store.MergeTrainPull) []mergequeue.TrainPull {
	return mapPulls(ps, trainPull)
}

// trainPull is saved pull request p as the train kind reads it.
func trainPull(p store.MergeTrainPull) mergequeue.TrainPull {
	return mergequeue.TrainPull{Number: p.PR, Head: p.Head, After: p.After}
}

// mapPulls is ps, each turned by f: a train's pull requests between their
// saved and their running forms.
func mapPulls[P, Q any](ps []P, f func(P) Q) []Q {
	out := make([]Q, len(ps))
	for i, p := range ps {
		out[i] = f(p)
	}
	return out
}

// The words for a pull request waiting in a half still to test.
func halfWaitsWhy(r mergequeue.Running) string {
	return fmt.Sprintf("In a red merge train's split: Mergepace tests it in a later half, after merge train #%d (%s).", r.Number, trainRefs(r.Numbers()))
}

// trainFailureReads is the most failed jobs whose tests are read for one
// red train, and trainRerunMost the most failed runs it runs again, so a
// red train makes few calls to the code host.
const (
	trainFailureReads = 5
	trainRerunMost    = 10
)

// failures reads what failed on train commit sha (trainRedFailures), with
// the jobs and tests flaky on main lately as the known flaky ones.
func (o serverTrainOps) failures(ctx context.Context, repo, sha string) []mergequeue.Failure {
	if o.s.Router == nil {
		return nil
	}
	var known []dispatch.FlakyKnown
	if o.s.Events != nil {
		known = flakyKnown(o.s.Events.Recent(repo, events.KeepPerRepo), o.s.Now())
	}
	return trainRedFailures(integration.WithCaller(ctx, "merge train"), o.s.Router.SrcOf(repo), repo, sha, known)
}

// rerun runs sha's failed jobs again (trainRerunFailed).
func (o serverTrainOps) rerun(ctx context.Context, repo, sha string) bool {
	if o.s.Router == nil {
		return false
	}
	return trainRerunFailed(integration.WithCaller(ctx, "merge train"), o.s.Router.SrcOf(repo), repo, sha)
}

// trainRedFailures are the failures on commit sha of repo, as src (the
// repository's code host) tells them: each job whose newest attempt failed,
// once for each test it names, with the test's file when the host says it
// (outside text: only a plain repository path is kept, and only to match
// changed files). A test is KnownFlaky when known names the same job and
// test; a job that named no test is MachineLost when the host says its
// runner was lost. Mergepace's own check doesn't count. nil when src can't
// list job attempts, the read fails or a job hasn't finished; a job past
// trainFailureReads, or whose tests can't be read, is a failure with
// nothing known.
func trainRedFailures(ctx context.Context, src any, repo, sha string, known []dispatch.FlakyKnown) []mergequeue.Failure {
	ja, ok := src.(route.JobAttempts)
	if !ok {
		return nil
	}
	owner, name, _ := strings.Cut(repo, "/")
	attempts, err := ja.JobAttempts(ctx, owner, name, sha)
	if err != nil {
		return nil
	}
	newest := map[string]codehost.JobAttempt{}
	var jobs []string
	for _, a := range attempts {
		if a.Job == "" || a.Job == route.OwnCheck {
			continue
		}
		n, seen := newest[a.Job]
		if !seen {
			jobs = append(jobs, a.Job)
		}
		if !seen || a.Started.After(n.Started) || (a.Started.Equal(n.Started) && a.ID > n.ID) {
			newest[a.Job] = a
		}
	}
	var out []mergequeue.Failure
	reads := 0
	for _, job := range jobs {
		a := newest[job]
		switch {
		case a.Status != codehost.RunFinished:
			return nil
		case a.Result == codehost.RunPassed, a.Skipped:
			continue
		case reads == trainFailureReads:
			out = append(out, mergequeue.Failure{Job: job})
			continue
		}
		reads++
		out = append(out, trainJobFailures(ctx, src, owner, name, a, known)...)
	}
	return out
}

// trainJobFailures are failed job attempt a's failures (trainRedFailures).
func trainJobFailures(ctx context.Context, src any, owner, name string, a codehost.JobAttempt, known []dispatch.FlakyKnown) []mergequeue.Failure {
	var tests []events.FailedTest
	var err error
	lost := false
	switch f := src.(type) {
	case route.JobAttemptRunner:
		tests, lost, err = f.FailedAttempt(ctx, owner, name, a.ID)
	case route.JobAttemptFiles:
		tests, err = f.FailedTestFiles(ctx, owner, name, a.ID)
	default:
		var names []string
		names, err = src.(route.JobAttempts).FailedTests(ctx, owner, name, a.ID)
		for _, n := range names {
			tests = append(tests, events.FailedTest{Name: n})
		}
	}
	if err != nil {
		return []mergequeue.Failure{{Job: a.Job}}
	}
	if len(tests) == 0 {
		return []mergequeue.Failure{{Job: a.Job, MachineLost: lost}}
	}
	out := make([]mergequeue.Failure, 0, len(tests))
	for _, t := range tests {
		test := route.FlakyUnitName(t.Name)
		if test == "" {
			test = t.Name
		}
		out = append(out, mergequeue.Failure{Job: a.Job, Test: test, File: events.SafeRepoFile(t.Path), KnownFlaky: knownFlaky(known, a.Job, test)})
	}
	return out
}

// knownFlaky says whether known names test of job as flaky lately: the
// same job, with the test named (a job known flaky without its tests
// doesn't make every test in it flaky).
func knownFlaky(known []dispatch.FlakyKnown, job, test string) bool {
	return slices.ContainsFunc(known, func(k dispatch.FlakyKnown) bool {
		return k.Job == job && slices.Contains(k.Tests, test)
	})
}

// trainRunLister is the optional part of a code host that lists one
// commit's CI runs (github.Client.CICommitRuns).
type trainRunLister interface {
	CICommitRuns(ctx context.Context, owner, name, sha string, n int) ([]codehost.Run, error)
}

// trainRerunFailed asks src (repo's code host) to run the failed jobs of
// commit sha's finished CI runs again, and says whether it started any. A
// host that can't list a commit's runs or run jobs again, a run already on
// its second attempt (run again before, by anyone), a read that fails or a
// refusal says no.
func trainRerunFailed(ctx context.Context, src any, repo, sha string) bool {
	rr, ok := src.(route.MainRerunner)
	lr, ok2 := src.(trainRunLister)
	if !ok || !ok2 {
		return false
	}
	owner, name, _ := strings.Cut(repo, "/")
	runs, err := lr.CICommitRuns(ctx, owner, name, sha, 100)
	if err != nil {
		return false
	}
	var failed []string
	for _, r := range runs {
		if !r.IsCI() || r.ID == "" || !strings.EqualFold(r.SHA, sha) || r.Status != codehost.RunFinished || !r.Failing() {
			continue
		}
		if r.Attempt >= 2 {
			return false
		}
		if len(failed) < trainRerunMost {
			failed = append(failed, r.ID)
		}
	}
	started := false
	for _, id := range failed {
		res, err := rr.RerunCI(ctx, repo, id)
		if res == codehost.RerunNotAllowed {
			break // the others would be refused too
		}
		started = started || (res == codehost.RerunStarted && err == nil)
	}
	return started
}
