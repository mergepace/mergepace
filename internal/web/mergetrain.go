package web

// Mergepace's own merge train, the green path (#5870; docs/design/launch,
// "Merge train when the code host has no queue"). With merge.train on and
// the code host's queue off (TrainAllowed), an agent's pull request that
// the merge rules allow but the fresh-base rule holds (its base branch moved
// under it: freshbase.go) doesn't wait for a branch update of its own: it
// joins the repository's train (mergeAllowed, after every hold Mergepace's
// own merge has). Once two or more are ready, Mergepace builds a train
// branch from the base branch's head with their exact heads merged in
// (mergequeue.Train.Build), and CI tests them together in one run. Which
// pull requests are held and ready is saved (train marks:
// mergetrain_marks.go, #6452), so checks on different server copies, or
// before a restart, still meet in one train; while two or more are ready,
// none is brought up to date on its own (mayCatchUp).
//
// Everything after that acts on events, and on the checks of the pull
// requests in the train (a missed event, or an empty check suite no event
// ends, #410), never on a timer of its own:
//   - CI finishing on the train's branch (noteTrainEvent): a green train
//     merges its pull requests one by one, in train order, each decided
//     again and through the same holds (mergeOwn, mergeInTrain), then
//     checks that the base branch holds the train's files after each
//     (mergequeue.Train.Land). If the base branch moved by anything else,
//     the train stops and the pull requests left go into a new one. A red
//     train merges nothing: it splits in halves, each tested as its own
//     train, to find the pull request that breaks it (mergetrain_split.go).
//     One on which a required check never ran ends, and trains pause
//     (trainMissing, mergequeue.Pause).
//   - A new push, changes asked, a lost approval or a close on a pull
//     request in the train takes it out: the train ends and the rest build
//     a new one (trainOut).
//
// The running train is saved (MergeTrainStore: its number, branch, commits
// and pull requests with their heads), so a restart or another server copy
// lands or ends it without building it again; only one train runs per
// repository on its base branch (others may test on top of it: the end of
// this file), and only one copy lands it (the saved state moves from
// testing to landing once). A train's branch is deleted when it ends, and
// the CI still running on it is stopped when it ends without landing
// (mergequeue.StopEndedCI).
// Pull requests in a train get no branch updates (mayCatchUp).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/checkmsg"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
)

// MergeTrainStore keeps each repository's running merge train (store.DB's,
// #5870). The MergeHolds store keeps it when it has these methods, as the
// database's does (cmd/mergepace); without them no train runs: a train
// that only one copy's memory knows could be landed twice, or never ended.
type MergeTrainStore interface {
	StartMergeTrain(ctx context.Context, repo string, at, staleBefore time.Time) (n int, ok bool, err error)
	SaveMergeTrain(ctx context.Context, repo string, t store.MergeTrain, at time.Time) error
	MergeTrainRunning(ctx context.Context, repo string) (store.MergeTrain, bool, error)
	MoveMergeTrain(ctx context.Context, repo string, n int, from, to string, at time.Time) (bool, error)
	EndMergeTrain(ctx context.Context, repo string, n int, why string, at time.Time) error
	NextMergeTrain(ctx context.Context, repo string, n int, why string, next store.MergeTrain, at time.Time) (int, error)
	MergeTrainFailed(ctx context.Context, repo string, pr int, head string) (bool, error)
	// The pull requests a train left out, with why, so their builder
	// starts after a restart too (#5975: mergetrain_fixstart.go).
	SaveMergeTrainLeft(ctx context.Context, repo string, l store.MergeTrainLeft, staleBefore time.Time) error
	MergeTrainLeftOut(ctx context.Context, repo string, since time.Time) ([]store.MergeTrainLeft, error)
}

const (
	// trainReadyFor is how long a pull request that joined counts as ready
	// for the next train without word from a new check: its next check
	// marks it again.
	trainReadyFor = 30 * time.Minute
	// trainStaleFor is how long a running train may go unsaved before the
	// next start ends it (CI that never reported): longer than a train's
	// CI takes.
	trainStaleFor = 6 * time.Hour
	// trainCIDelay gathers a burst of CI events on a train's branch (each
	// job finishing) into one read of its CI.
	trainCIDelay = 15 * time.Second
	// trainWorkFor bounds building or landing one train.
	trainWorkFor = 5 * time.Minute
	// trainAbandonedFor is how long a train may stay building or landing
	// unsaved before it ends: twice what that work may take, so the copy
	// that did it has stopped (a deploy stops one: #599).
	trainAbandonedFor = 2 * trainWorkFor
	// trainBuildingWait is when a pull request that waits for a train being
	// built is checked again: building takes seconds, and no event says
	// that it failed.
	trainBuildingWait = time.Minute
	// trainSavedFor bounds one read or save of the running train.
	trainSavedFor = 5 * time.Second
	// trainKnownFor is how long this copy reuses what it read of a
	// repository's running train for words and branch updates (never to
	// merge: landing reads it again).
	trainKnownFor = 30 * time.Second
	// trainMarksMax and trainMarksPerRepo bound the pull requests this copy
	// remembers for trains when marks aren't saved (memTrainMarks).
	trainMarksMax     = 20000
	trainMarksPerRepo = 500
)

// trainMark is what this copy knows of one pull request for trains, on one
// head (a new head starts a new mark), when marks aren't saved
// (memTrainMarks; saved, it is a store.TrainMark: mergetrain_marks.go).
type trainMark struct {
	head string
	// held is the fresh-base hold's title on head (freshHold): only a pull
	// request held by it may join a train.
	held string
	// ready is when it passed every hold and joined; zero when it hasn't.
	ready time.Time
	// left: a train left it out, or its train failed, on this head: it
	// merges on its own, as before trains, and doesn't join again.
	left bool
	// first is when it was first ready, on any head (store.TrainMark's
	// First).
	first time.Time
}

// trainKnown is a repository's running train as this copy last read it.
type trainKnown struct {
	run     mergequeue.Running
	state   string
	running bool
	at      time.Time
	// above are the trains on top of run (#1170), the one on run first.
	above []trainStacked
}

// trainOps are the reads and the merge a train makes outside the code host
// adapter: the server's own (serverTrainOps), or a test's.
type trainOps interface {
	// allowed says whether a train may run for repo now.
	allowed(ctx context.Context, repo string) bool
	// baseHead reads branch's head in repo.
	baseHead(ctx context.Context, repo, branch string) (string, error)
	// ci is CI's state on the train's head sha (github.ChecksPassing …),
	// as a merge into base reads it, and the name of a check that failed
	// ("" when none is named).
	ci(ctx context.Context, repo, base, sha string) (state, failed string, err error)
	// halted says whether repo's merges are held now (brakeHolds): main's
	// tests failing or unread, the stop after a bad merge, or the hourly
	// cap reached. A split stops then.
	halted(ctx context.Context, repo string) bool
	// land merges p as part of a green train: decided again, through every
	// hold, at exactly p.Head.
	land(ctx context.Context, repo string, p mergequeue.TrainPull) error
	// size is merge.train_size in force for repo.
	size(repo string) int
}

// trainState is one server's trains: what it knows of pull requests and
// running trains, and which repositories it is building or landing for.
type trainState struct {
	mu      sync.Mutex
	marks   *listcache.LRU[string, trainMark]  // "repo#pr" → mark
	known   *listcache.LRU[string, trainKnown] // lower-case repo → running train
	files   *listcache.LRU[string, []string]   // "repo#pr@head" → changed paths (mergetrain_files.go)
	busy    map[string]bool                    // lower-case repo → building or landing here
	landing map[string]mergequeue.TrainPull    // lower-case repo → the train's pull request this copy merges now
	ciWait  map[string]bool                    // lower-case repo → a CI read is coming
	dropped map[string]bool                    // lower-case repo → an ended train's branch couldn't be deleted yet (trainSweepBranches)
	lifted  map[string]int                     // lower-case repo → the train whose pause a merge decision found lifted (trainPaused)
	gathers mergequeue.Gathers                 // the first train after merging starts again (trainGatherChecked)
	ciDelay time.Duration
	// Set by tests; nil is the server's own.
	ops       trainOps
	store     MergeTrainStore
	markStore TrainMarkStore
	host      codehost.Host
	line      func(ctx context.Context, repo string) lineFacts // the merge line's facts (mergetrain_priority.go)
}

func (s *Server) train() *trainState {
	return s.per.train.get(func() *trainState {
		return &trainState{
			marks:   listcache.NewLRU[string, trainMark](trainMarksMax, trainMarksPerRepo, trainMarkRepo),
			known:   listcache.NewLRU[string, trainKnown](trainMarksMax, 1, func(k string) string { return k }),
			files:   listcache.NewLRU[string, []string](trainFilesMax, trainFilesPerRepo, trainMarkRepo),
			busy:    map[string]bool{},
			landing: map[string]mergequeue.TrainPull{},
			ciWait:  map[string]bool{},
			dropped: map[string]bool{},
			lifted:  map[string]int{},
			ciDelay: trainCIDelay,
		}
	})
}

// trainMarkRepo is the repository of a mark's key ("repo#pr").
func trainMarkRepo(k string) string {
	repo, _, _ := strings.Cut(k, "#")
	return repo
}

func (st *trainState) opsFor(s *Server) trainOps {
	if st.ops != nil {
		return st.ops
	}
	return serverTrainOps{s}
}

// trainStore is where trains are saved; nil when nowhere (no train runs).
func (s *Server) trainStore() MergeTrainStore {
	st := s.train()
	if st.store != nil {
		return st.store
	}
	ts, _ := s.MergeHolds.(MergeTrainStore)
	return ts
}

// trainHost is the code host adapter a train's branch calls go through.
func (s *Server) trainHost() codehost.Host {
	if h := s.train().host; h != nil {
		return h
	}
	return s.revertHost()
}

// serverTrainOps are the server's own train reads and merge.
type serverTrainOps struct{ s *Server }

func (o serverTrainOps) allowed(ctx context.Context, repo string) bool {
	return o.s.TrainAllowed(ctx, repo)
}

func (o serverTrainOps) baseHead(ctx context.Context, repo, branch string) (string, error) {
	if o.s.GitHub == nil {
		return "", errors.New("no code host")
	}
	owner, name, _ := strings.Cut(repo, "/")
	return o.s.GitHub.BranchHead(integration.WithCaller(ctx, "merge train"), owner, name, branch)
}

// ci reads CI on a train's head as a merge into base does (every check
// required on base must be there and green), as main's CI is read: the
// train's commits are Mergepace's own merges. CI that only didn't finish (a
// lost runner, a job stopped or out of time: DidNotFinish) reads as stopped,
// not failing, so it blames no pull request (#744); when that can't be read
// it stays failing.
func (o serverTrainOps) ci(ctx context.Context, repo, base, sha string) (string, string, error) {
	if o.s.GitHub == nil {
		return "", "", errors.New("no code host")
	}
	owner, name, _ := strings.Cut(repo, "/")
	ctx = integration.WithCaller(ctx, "merge train")
	ci, err := o.s.GitHub.CommitCIFor(ctx, owner, name, sha, CheckName, o.s.appID(), base, nil, nil)
	failed := ""
	if len(ci.Failed) > 0 {
		failed = ci.Failed[0].Name
	}
	if err == nil && ci.State == github.ChecksFailing {
		if runs, rerr := o.s.GitHub.HeadRuns(ctx, owner, name, sha); rerr == nil {
			if stopped, derr := o.s.GitHub.DidNotFinish(ctx, owner, name, ci, runs); derr == nil && stopped {
				return github.ChecksStopped, "", nil
			}
		}
	}
	return ci.State, failed, err
}

func (o serverTrainOps) halted(ctx context.Context, repo string) bool {
	return o.s.brakeHolds(ctx, repo)
}

func (o serverTrainOps) land(ctx context.Context, repo string, p mergequeue.TrainPull) error {
	return o.s.landPull(ctx, repo, p)
}

func (o serverTrainOps) size(repo string) int {
	if cfg, ok := o.s.plannerSettingOf(repo); ok {
		return cfg.TrainSize()
	}
	return 0 // unknown: Build refuses it
}

// trainOn says whether a train may run for repo now: merge.train is on,
// the host's queue off, CI runs on train branches and branches needn't be
// up to date (TrainAllowed), trains can be saved, and the code host can
// build a train's branch. Anything not known says no.
func (s *Server) trainOn(ctx context.Context, repo string) bool {
	if s.trainStore() == nil || sourceElsewhere(s.Router, repo) != nil { // the train's branch is made on the main host
		return false
	}
	h := s.trainHost()
	if h == nil || !h.Caps().Has(codehost.CapTrain) {
		return false
	}
	return s.train().opsFor(s).allowed(ctx, repo)
}

// trainNoteHeld remembers that the fresh-base rule held pull request pr on
// head with title (freshHold), so the merge that follows may join a train
// (trainCandidate); title "" forgets it (let through, or held for something
// a train can't settle).
//
// The mark is saved (trainMarkStore), so the copy whose check joins it to a
// train needn't be the one whose check held it. Nothing is noted where no
// train can be saved, or the repository's trains are off (merge.train off,
// or the code host's queue on): no train runs there, and a later check
// notes it again once one may.
func (s *Server) trainNoteHeld(repo string, pr int, head, title string) {
	if repo == "" || pr <= 0 || head == "" || s.trainStore() == nil {
		return
	}
	if possible, known := s.trainPossible(repo); known && !possible {
		return
	}
	_, _, err := s.trainMarkEdit(context.Background(), repo, pr, func(m store.TrainMark, ok bool) (store.TrainMark, store.TrainMarkEdit) {
		if !ok || m.Head != head {
			if title == "" {
				return m, store.TrainMarkSame
			}
			m = store.TrainMark{Head: head, First: m.First} // a new head keeps its place in line
		} else if m.Held == title {
			return m, store.TrainMarkSame
		}
		m.Held = title
		return m, store.TrainMarkSave
	})
	if err != nil {
		// Not noted: it doesn't join a train with this check (fail closed),
		// and is brought up to date as without trains.
		s.trainMarksWarn(repo, "merge train: couldn't save that the fresh-base rule held a pull request; it doesn't join a train until it can", err)
	}
}

// trainCandidate says whether ans, held only by the fresh-base rule on its
// head (and allowed by the merge rules before it), may join a train
// instead of waiting for a branch update: not one a train left out on this
// head, and only while a train may run.
func (s *Server) trainCandidate(ctx context.Context, ans mergeAnswer) bool {
	if ans.Allowed || !ans.wasAllowed || ans.Head == "" || ans.brake == "" || ans.fixMain || ans.sharedHeld {
		return false
	}
	if s.trainStore() == nil {
		return false
	}
	m, ok, err := s.trainMarkOf(ctx, ans.Repo, ans.PR)
	if err != nil {
		s.trainMarksWarn(ans.Repo, "merge train: couldn't read a pull request's train mark; it doesn't join a train now", err)
		return false
	}
	if !ok || m.Head != ans.Head || m.Held != ans.brake || m.Left {
		return false
	}
	if !s.trainOn(ctx, ans.Repo) {
		// It could have joined one: why none runs is a flow fact
		// (flowfacts.go, #6464).
		if code := s.trainOffCode(ctx, ans.Repo); code != "" {
			s.noteTrainSkipped(ans.Repo, code)
		}
		return false
	}
	return !s.trainPauseHolds(ctx, ans) // a required check never ran on the last one
}

// waitsForTrain says whether ans, which could merge by itself, waits for
// repo's running train instead (mergequeue.Running.HoldsSolo), or for the
// train being gathered after merging started again (trainGatherChecked),
// and when it is checked again at the latest: before its ready mark runs
// out. The fix for a red base branch never waits, nor does one whose commit
// failed in a train: it merges by itself. When something can't be read it
// merges, as without trains. Every check that may merge asks it first, so it
// also tells the gather that ans's check finished (trainGatherChecked).
func waitsForTrain(ctx context.Context, s *Server, ans mergeAnswer) (time.Time, bool) {
	until, waits := waitsForTrainNow(ctx, s, ans)
	trainGatherChecked(ctx, s, ans, waits)
	return until, waits
}

// waitsForTrainNow is waitsForTrain without telling the gather.
func waitsForTrainNow(ctx context.Context, s *Server, ans mergeAnswer) (time.Time, bool) {
	ts := s.trainStore()
	if !ans.Allowed || ans.fixMain || ans.Draft || ans.sharedHeld || ans.Head == "" || ans.base == "" || ts == nil || !s.trainOn(ctx, ans.Repo) {
		return time.Time{}, false
	}
	run, state, running, err := s.trainRunning(ctx, ans.Repo)
	if err != nil {
		return time.Time{}, false
	}
	now := s.Now()
	var until time.Time
	var holds bool
	if running {
		// A train still being built has no base branch saved yet, so it
		// holds for any: a merge now would be missing from what it tests.
		building := state == store.MergeTrainBuilding && run.BaseBranch == ""
		if run.BaseBranch != ans.base && !building {
			return time.Time{}, false
		}
		until, holds = run.HoldsSolo(now)
		if soon := now.Add(trainBuildingWait); holds && building && soon.Before(until) {
			until = soon
		}
	} else if g, ok := s.train().gathers.Get(ans.Repo); ok && now.Before(g.Until) {
		// The train gathered after a stop (trainGatherChecked): a merge of
		// its own now would move the base branch under it. It joins it.
		until, holds = g.Until, true
	}
	if !holds {
		return time.Time{}, false
	}
	if m, ok, err := s.trainMarkOf(ctx, ans.Repo, ans.PR); err != nil || (ok && m.Head == ans.Head && m.Left) {
		return time.Time{}, false
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	defer cancel()
	if failed, err := ts.MergeTrainFailed(rctx, ans.Repo, ans.PR, ans.Head); err != nil || failed {
		return time.Time{}, false
	}
	if soon := now.Add(trainReadyFor); soon.Before(until) {
		until = soon
	}
	return until, true
}

// trainWake checks again the pull requests that waited for repo's train run:
// it ended, and its split, if it had one. Each merges by itself or joins the
// next train. The train's own are left to whatever ended it.
func trainWake(s *Server, repo string, run mergequeue.Running) {
	for _, p := range s.trainReady(repo, s.Now()) {
		if _, in := trainHas(run, p.Number); !in {
			s.queueCheck(repo, p.Number)
		}
	}
}

// trainRunning reads repo's running train from the store (never from this
// copy's memory) and keeps it for trainKnown. A train nobody saved for
// trainStaleFor (its CI never reported), or for trainAbandonedFor while
// building or landing (the copy doing it stopped), ends here, unmerged, and
// its pull requests are checked again: a lost event or a restart never
// keeps trains off.
func (s *Server) trainRunning(ctx context.Context, repo string) (mergequeue.Running, string, bool, error) {
	ts := s.trainStore()
	if ts == nil {
		return mergequeue.Running{}, "", false, errors.New("trains aren't saved here")
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	t, ok, err := ts.MergeTrainRunning(rctx, repo)
	cancel()
	if err != nil {
		return mergequeue.Running{}, "", false, err
	}
	run := runningOf(t)
	quietFor := trainStaleFor
	if t.State != store.MergeTrainTesting {
		quietFor = trainAbandonedFor
	}
	if ok && s.Now().Sub(t.Updated) >= quietFor {
		s.Log.Info("merge train: nothing heard from it for too long, so it ends unmerged", "repo", repo, "train", t.Number, "state", t.State, "after", quietFor.String())
		if run.Branch == "" { // stopped before it was saved with its branch
			run.Branch = mergequeue.TrainPrefix + strconv.Itoa(t.Number)
		}
		s.trainEnd(ctx, repo, run, "stale")
		s.trainRequeue(repo, run.AllPulls())
		return mergequeue.Running{}, "", false, nil
	}
	var above []trainStacked
	if ok {
		above = trainAboveOf(ctx, s, repo, t.Number)
	}
	st := s.train()
	st.mu.Lock()
	st.known.Put(strings.ToLower(repo), trainKnown{run: run, state: t.State, running: ok, at: s.Now(), above: above})
	st.mu.Unlock()
	return run, t.State, ok, nil
}

// trainKnownOf is repo's running train as this copy read it in the last
// trainKnownFor, else as read now; ok is false when none runs, or it can't
// be read. Only for words and branch updates: landing reads it again.
func (s *Server) trainKnownOf(repo string) (mergequeue.Running, bool) {
	if !s.trainOn(context.Background(), repo) {
		return mergequeue.Running{}, false // no train runs: nothing read
	}
	run, ok, _ := trainSavedOf(s, repo)
	return run, ok
}

// trainSavedOf is trainKnownOf while trains are possible by repo's saved
// settings alone (trainPossible), with no fact read from the code host, so
// it answers while the code host can't be read (#1999: a close then ended
// nothing). err is the store's, when the train couldn't be read.
func trainSavedOf(s *Server, repo string) (mergequeue.Running, bool, error) {
	if possible, known := s.trainPossible(repo); (known && !possible) || s.trainStore() == nil {
		return mergequeue.Running{}, false, nil // no train runs: nothing read
	}
	st := s.train()
	st.mu.Lock()
	k, found := st.known.Get(strings.ToLower(repo))
	st.mu.Unlock()
	if found && s.Now().Sub(k.at) < trainKnownFor {
		return k.run, k.running, nil
	}
	run, _, ok, err := s.trainRunning(context.Background(), repo)
	return run, ok && err == nil, err
}

// forgetTrainKnown drops what this copy read of repo's running train: it
// just changed it.
func (s *Server) forgetTrainKnown(repo string) {
	st := s.train()
	st.mu.Lock()
	st.known.Delete(strings.ToLower(repo))
	st.mu.Unlock()
}

// runningOf is a saved train as the train kind reads it.
func runningOf(t store.MergeTrain) mergequeue.Running {
	r := mergequeue.Running{Number: t.Number, Branch: t.Branch, BaseBranch: t.BaseBranch, Base: t.Base, Head: t.Head, Started: t.Started,
		RetryCheck: t.RetryCheck, RetryBase: t.RetryBase, RetryHead: t.RetryHead, SplitOf: t.SplitOf, SplitStarted: t.SplitStarted}
	r.RanAgain, r.On = t.RanAgain, t.On
	if len(t.Pulls) > 0 {
		r.Pulls = trainPulls(t.Pulls)
	}
	for _, h := range t.Halves {
		if len(h) > 0 {
			r.Halves = append(r.Halves, trainPulls(h))
		}
	}
	for _, b := range t.Blamed {
		r.Blamed = append(r.Blamed, mergequeue.Blamed{TrainPull: mergequeue.TrainPull{Number: b.PR, Head: b.Head}, Check: b.Check})
	}
	return r
}

// savedOf is a train to save, in state.
func savedOf(r mergequeue.Running, state string) store.MergeTrain {
	t := store.MergeTrain{Number: r.Number, State: state, Branch: r.Branch, BaseBranch: r.BaseBranch, Base: r.Base, Head: r.Head, Started: r.Started,
		RetryCheck: r.RetryCheck, RetryBase: r.RetryBase, RetryHead: r.RetryHead, SplitOf: r.SplitOf, RanAgain: r.RanAgain}
	if len(r.Pulls) > 0 {
		t.Pulls = savedPulls(r.Pulls)
	}
	t.Halves = savedHalves(r.Halves)
	for _, b := range r.Blamed {
		t.Blamed = append(t.Blamed, store.MergeTrainBlamed{PR: b.Number, Head: b.Head, Check: b.Check})
	}
	return t
}

// trainRefs writes a train's pull requests, e.g. "#1, #2 and #3".
func trainRefs(prs []int) string {
	return issueRefs(prs)
}

// The words a train puts on its pull requests (repo_status's held lines).
func inTrainWhy(r mergequeue.Running) string {
	if r.SplitOf > 0 {
		return fmt.Sprintf("Being tested again in a smaller group (%s), because the bigger group failed its tests: Mergepace merges them once their tests pass on %s.", trainRefs(r.Numbers()), r.Branch)
	}
	return fmt.Sprintf("Being tested together (%s): Mergepace merges them once their tests pass together on %s.", trainRefs(r.Numbers()), r.Branch)
}

func waitsTrainWhy(r mergequeue.Running) string {
	return fmt.Sprintf("Waits for the tests of %s to finish: it is tested with the next group.", trainRefs(r.Numbers()))
}

// trainMoves says whether run takes ans's pull request further: it is in
// the train, or was told to wait for it.
func trainMoves(run mergequeue.Running, ans mergeAnswer) bool {
	_, in := trainHas(run, ans.PR)
	return in || ans.mergeHeld == waitsTrainWhy(run)
}

func readyTrainWhy() string {
	return "Ready to be tested together: Mergepace tests it with the next pull request that is ready to merge, or brings it up to date on its own."
}

func trainFailedWhy(n int) string {
	if n <= 0 {
		return "The group this pull request was tested in failed its tests, so it is merged on its own."
	}
	return fmt.Sprintf("The group this pull request was tested in failed its tests (group #%d), so it is merged on its own again.", n)
}

func trainLeftWhy(why string) string {
	return fmt.Sprintf("Left out of the group tested together: it %s. It merges on its own once that is fixed.", why)
}

// trainJoin adds ans's pull request, which passed every hold of
// Mergepace's own merge, to repo's train: it is marked ready on its head,
// and with no train running and two or more ready, a train is built. With
// a train running it waits for the next one, unless it is in it already;
// in it at another head (a new push), it takes it out first.
func (s *Server) trainJoin(ctx context.Context, ans mergeAnswer) {
	now := s.Now()
	// A train that failed with this head (saved, so a restart knows it):
	// it merges on its own, as before trains. One that can't be read
	// doesn't join either (fail closed): it is brought up to date as
	// without trains.
	if ts := s.trainStore(); ts != nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
		failed, err := ts.MergeTrainFailed(rctx, ans.Repo, ans.PR, ans.Head)
		cancel()
		if err != nil {
			s.Log.Warn("merge train: couldn't read whether a train failed with this commit, so it doesn't join one now", "repo", ans.Repo, "pr", ans.PR, "err", err)
			return
		}
		if failed {
			if _, _, err := s.trainMarkEdit(ctx, ans.Repo, ans.PR, func(store.TrainMark, bool) (store.TrainMark, store.TrainMarkEdit) {
				// No First, on purpose: a train failed with this commit, so
				// its own tests failed and its waiting time starts again
				// (#1166), as trainRestartWait does.
				return store.TrainMark{Head: ans.Head, Held: ans.brake, Left: true}, store.TrainMarkSave
			}); err != nil {
				s.trainMarksWarn(ans.Repo, "merge train: couldn't save that a pull request merges on its own", err)
			}
			s.holdMerge(ans, trainFailedWhy(0), time.Time{})
			return
		}
	}
	// Ready on its head, saved, so a check on any copy builds the train
	// once two or more are ready.
	if _, _, err := s.trainMarkEdit(ctx, ans.Repo, ans.PR, func(m store.TrainMark, ok bool) (store.TrainMark, store.TrainMarkEdit) {
		if !ok || m.Head != ans.Head {
			// A new head keeps its place in line (First).
			m = store.TrainMark{Head: ans.Head, Held: ans.brake, First: m.First}
		}
		save := !ok || m.First.IsZero()
		if m.First.IsZero() {
			m.First = now // first ready: its waiting time starts
		}
		if m.Ready.IsZero() || now.Sub(m.Ready) >= trainReadyFor {
			m.Ready, save = now, true
		}
		if !save {
			return m, store.TrainMarkSame
		}
		return m, store.TrainMarkSave
	}); err != nil {
		s.trainMarksWarn(ans.Repo, "merge train: couldn't save that a pull request is ready for a train; trying again with the next check", err)
		s.holdMergeSoon(ans, "Mergepace couldn't save that this pull request is ready to be tested together, so it doesn't merge until it can.")
		return
	}

	run, state, running, err := s.trainRunning(ctx, ans.Repo)
	if err != nil {
		s.Log.Warn("merge train: couldn't read the running train; trying again with the next check", "repo", ans.Repo, "pr", ans.PR, "err", err)
		s.holdMergeSoon(ans, "Mergepace couldn't read which pull requests are tested together here, so it doesn't merge until it can.")
		return
	}
	if running {
		p, in := trainHas(run, ans.PR)
		var again time.Time // when no event may come: the copy building or landing it can stop
		if state != store.MergeTrainTesting {
			again = now.Add(trainAbandonedFor)
		}
		_, now := run.Pull(ans.PR)
		switch {
		case in && p.Head == ans.Head && now:
			s.holdMerge(ans, inTrainWhy(run), again)
			if state == store.MergeTrainTesting {
				// Its last CI event may have come too soon, or not at all.
				s.trainCISoon(ans.Repo)
			}
			return
		case in && p.Head == ans.Head:
			s.holdMerge(ans, halfWaitsWhy(run), again)
			return
		case !in:
			trainJoinAbove(ctx, s, ans, run, again)
			return
		}
		// In the train at an older head: it moved on, so the train ends
		// and a new one is built with this head.
		if !s.trainOut(ctx, ans.Repo, ans.PR, "it moved on to a new commit") {
			s.holdMerge(ans, waitsTrainWhy(run), again)
			return
		}
	}
	if s.trainBuild(ctx, ans.Repo, ans.base) {
		trainStack(ctx, s, ans.Repo) // the ready ones it had no room for
		return
	}
	// After a stop, the train waits for the pull requests still being
	// checked again (trainGatherChecked). The first one held is checked
	// again at the gather's limit, so a check that never finishes doesn't
	// hold the train longer.
	if g, again, on := s.train().gathers.Hold(ans.Repo, s.Now()); on {
		s.holdMerge(ans, g.Why(), again)
		return
	}
	s.holdMerge(ans, readyTrainWhy(), time.Time{})
}

// trainJoinAbove holds ans's pull request, ready but not in repo's running
// train run: in a train on top of run on its head, it waits for that one;
// in one at an older head (a new push), that train ends first. Otherwise it
// waits for the next train, and one more may start on top of run now
// (trainStack), with it.
func trainJoinAbove(ctx context.Context, s *Server, ans mergeAnswer, run mergequeue.Running, again time.Time) {
	if t, p, in := trainInAbove(trainKnownAbove(s, ans.Repo), ans.PR); in {
		if p.Head == ans.Head {
			s.holdMerge(ans, stackedTrainWhy(t.run), again)
			return
		}
		trainOutAbove(ctx, s, ans.Repo, ans.PR, "it moved on to a new commit", func(p mergequeue.TrainPull) bool { return p.Head != ans.Head })
	}
	s.holdMerge(ans, waitsTrainWhy(run), again)
	trainStack(ctx, s, ans.Repo)
}

// The first merge train after merging starts again (#932): when a stop ends
// (by itself, Resume merging, or another hold the brake's recheck lifts),
// the pull requests it held are checked again one second apart
// (brakeRecheckHeld). Without a gather the first two checked would leave in
// a train at once and the rest would wait for it to land. With one
// (mergequeue.Gathers), no train is built in that repository until each was
// checked or merge.train_size are ready, whichever comes first; the last
// check to finish builds it, an event and not a timer of its own. The limit
// (mergequeue.GatherLimit after the last planned check) builds it with what
// is ready if a check never finishes.
//
// The gather lives in this copy's memory only: a restart or a check on
// another copy that doesn't know it builds a train as before, with the first
// two ready, so a lost gather never holds merging longer and never loosens a
// rule (a train still holds only what the rules allow on its exact head).
// Saving it would only keep a wait of about a minute across a restart.

// trainGatherStart starts repo's gather for prs, whose last check is planned
// at last, when a train may run there.
func trainGatherStart(ctx context.Context, s *Server, repo string, prs []int, last time.Time) {
	if len(prs) >= 2 && s.trainOn(ctx, repo) {
		s.train().gathers.Start(repo, prs, last, s.Now())
	}
}

// trainGatherChecked notes that ans's check finished, ready or not (every
// check that may merge passes here: mergeAllowed asks waitsForTrain first);
// joins says ans waits for a train, and so joins it. When that ends repo's
// gather (every planned check ran, or its limit passed) and ans doesn't join
// the train itself, the train is built now with those ready: no check is
// left to build it. When none is built, the pull request ready, if any, is
// checked again at once: it merges on its own, as without a gather.
func trainGatherChecked(ctx context.Context, s *Server, ans mergeAnswer, joins bool) {
	gs, now := &s.train().gathers, s.Now()
	g, ok := gs.Checked(ans.Repo, ans.PR)
	if !ok || g.On(now) {
		return
	}
	// It joins itself: its own trainJoin builds the train, with it.
	if joins || !ans.Allowed && s.trainCandidate(ctx, ans) {
		return
	}
	gs.End(ans.Repo)
	if ans.base == "" || s.trainBuild(ctx, ans.Repo, ans.base) {
		return
	}
	for _, r := range s.trainReady(ans.Repo, now) {
		s.queueCheck(ans.Repo, r.Number)
	}
}

// trainReady is repo's pull requests ready for a train now: joined on
// their head in the last trainReadyFor, and not left out on it.
// They are read from the saved marks (readyMarks), so pull requests whose
// checks ran on other copies count too; none when they can't be read.
func (s *Server) trainReady(repo string, now time.Time) []mergequeue.Ready {
	out, err := s.readyMarks(context.Background(), repo, now)
	if err != nil {
		s.trainMarksWarn(repo, "merge train: couldn't read which pull requests are ready; no train now", err)
		return nil
	}
	return out
}

// trainBusy marks repo as building or landing on this copy; false when it
// already is.
func (s *Server) trainBusy(repo string) bool {
	st := s.train()
	k := strings.ToLower(repo)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.busy[k] {
		return false
	}
	st.busy[k] = true
	return true
}

func (s *Server) trainDone(repo string) {
	st := s.train()
	st.mu.Lock()
	delete(st.busy, strings.ToLower(repo))
	st.mu.Unlock()
}

// trainBuild builds repo's next train from the pull requests ready now,
// on baseBranch's head, when two or more are ready and no train runs (the
// saved number is taken first, so no other copy builds one meanwhile). It
// says whether a train runs now with them.
func (s *Server) trainBuild(ctx context.Context, repo, baseBranch string) bool {
	now := s.Now()
	ready := s.trainReady(repo, now)
	if len(ready) < 2 || baseBranch == "" || s.train().gathers.Holds(repo, len(ready), s.train().opsFor(s).size(repo), now) || !s.trainBusy(repo) {
		return false
	}
	defer s.trainDone(repo)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainWorkFor)
	defer cancel()
	ts, h, ops := s.trainStore(), s.trainHost(), s.train().opsFor(s)
	if ts == nil || h == nil {
		return false
	}
	if _, paused := s.trainPaused(ctx, repo); paused {
		return false // another copy just ended one a required check never ran on
	}
	n, ok, err := ts.StartMergeTrain(ctx, repo, now, now.Add(-trainStaleFor))
	if err != nil || !ok {
		if err != nil {
			s.Log.Warn("merge train: couldn't take the next train's number; the next check tries again", "repo", repo, "err", err)
		}
		return false
	}
	end := func(why string) bool {
		s.noteTrainSkipped(repo, why) // why is a skip code: unread, not_built or unsaved
		if err := ts.EndMergeTrain(ctx, repo, n, why, s.Now()); err != nil {
			s.Log.Warn("merge train: couldn't save that a train ended; the next train ends it once it is stale", "repo", repo, "train", n, "err", err)
		}
		s.forgetTrainKnown(repo)
		return false
	}
	base, err := ops.baseHead(ctx, repo, baseBranch)
	if err != nil {
		s.Log.Warn("merge train: couldn't read the base branch; no train now", "repo", repo, "err", err)
		return end("unread")
	}
	info, err := h.Repo(ctx, repo)
	if err != nil || info.ID == "" {
		s.Log.Warn("merge train: couldn't read the repository on the code host; no train now", "repo", repo, "err", err)
		return end("unread")
	}
	s.trainFillFiles(ctx, h, repo, info.ID, ready)
	s.trainFillLine(ctx, repo, ready)
	t := s.trainFix(repo, readyPulls(ready), "")
	t.Order = mergequeue.LineOrder(now, s.mergeWait(repo))
	built, err := t.Build(ctx, info.ID, n, base, ops.size(repo), ready)
	if err != nil || built.Branch == "" {
		if err != nil {
			s.Log.Warn("merge train: couldn't build the train", "repo", repo, "train", n, "err", err)
		}
		return end("not_built")
	}
	run := built.Running(baseBranch, now)
	if err := ts.SaveMergeTrain(ctx, repo, savedOf(run, store.MergeTrainTesting), s.Now()); err != nil {
		s.Log.Warn("merge train: couldn't save the train, so it ends", "repo", repo, "train", n, "err", err)
		t.End(ctx, info.ID, built.Branch)
		mergequeue.StopEndedCI(ctx, s.trainHost(), repo, run, s.goBackground, s.Log)
		return end("unsaved")
	}
	s.forgetTrainKnown(repo)
	if trainOutrun(ctx, s, repo, run) {
		return false
	}
	s.noteTrainFormed(repo, n, len(run.Pulls))
	// Ends by itself if nothing is heard of it, with no event to ask.
	trainReadAt(ctx, s, repo, s.Now().Add(trainStaleFor))
	for _, p := range run.Pulls {
		s.holdMerge(mergeAnswer{Repo: repo, PR: p.Number, Head: p.Head}, inTrainWhy(run), time.Time{})
	}
	s.Log.Info("merge train: built; its CI tests the pull requests together", "repo", repo, "train", n, "branch", run.Branch, "prs", run.Numbers())
	return true
}

// trainOutrun ends run, just built and saved, when its base branch moved
// while it was built, and says whether it did: a merge already on its way
// when the build began landed, maybe of a pull request the train holds, so
// its tests would count for nothing. Its pull requests are checked again
// and build a new train. A base branch that can't be read ends nothing:
// landing reads it again.
func trainOutrun(ctx context.Context, s *Server, repo string, run mergequeue.Running) bool {
	head, err := s.train().opsFor(s).baseHead(ctx, repo, run.BaseBranch)
	if err != nil || head == "" || head == run.Base {
		return false
	}
	s.Log.Info("merge train: the base branch moved while it was built, so it ends and a new one is built", "repo", repo, "train", run.Number, "prs", run.Numbers())
	s.trainEnd(ctx, repo, run, string(mergequeue.StopMoved))
	s.trainRequeue(repo, run.Pulls)
	return true
}

// trainLeftOut marks pull request pr of repo as left out of trains on head
// (the one it was in the train with; "" for the one it joined with), with
// why on it: it merges on its own, and a builder is started to fix it
// (trainSaveLeft), for check when it failed alone ("" for a conflict).
func (s *Server) trainLeftOut(ctx context.Context, repo string, pr int, head, check, why string) {
	marked := head
	if _, _, err := s.trainMarkEdit(ctx, repo, pr, func(m store.TrainMark, ok bool) (store.TrainMark, store.TrainMarkEdit) {
		switch {
		case head == "" && ok:
			marked = m.Head
		case head != "" && (!ok || m.Head != head):
			m, ok = store.TrainMark{Head: head, First: m.First}, true
		}
		if !ok {
			return m, store.TrainMarkSame
		}
		m.Left, m.Ready = true, time.Time{}
		return m, store.TrainMarkSave
	}); err != nil {
		s.trainMarksWarn(repo, "merge train: couldn't save that a train left a pull request out", err)
	}
	head = marked
	if head == "" {
		return
	}
	s.holdMerge(mergeAnswer{Repo: repo, PR: pr, Head: head}, trainLeftWhy(why), time.Time{})
	s.trainSaveLeft(ctx, repo, pr, head, check, why)
}

// trainOut takes pull request pr out of repo's running train, for why
// (a new push, changes asked, a lost approval, closed): the train ends, its
// branch is deleted, and the others are checked again, so they build a new
// train. It says whether the train ended (false: pr isn't in a train that
// is still testing; a train landing decides each one again anyway).
func (s *Server) trainOut(ctx context.Context, repo string, pr int, why string) bool {
	run, state, running, err := s.trainRunning(ctx, repo)
	if err != nil || !running {
		return false
	}
	if splitting(run) {
		return s.trainOutOfSplit(ctx, repo, run, state, pr, why)
	}
	if state != store.MergeTrainTesting {
		return false
	}
	if _, in := run.Pull(pr); !in {
		return false
	}
	s.trainEnd(ctx, repo, run, "out")
	s.trainUnready(repo, pr)
	s.Log.Info("merge train: a pull request left it, so it ends and the rest build a new one", "repo", repo, "train", run.Number, "pr", pr, "why", why)
	for _, n := range run.Numbers() {
		if n != pr {
			s.queueCheck(repo, n)
		}
	}
	return true
}

// trainEnd ends train run of repo (saved, why), deletes its branch and
// stops its CI (mergequeue.StopEndedCI; a landed train's branch is "":
// left alone).
func (s *Server) trainEnd(ctx context.Context, repo string, run mergequeue.Running, why string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainWorkFor)
	defer cancel()
	if ts := s.trainStore(); ts != nil {
		if err := ts.EndMergeTrain(ctx, repo, run.Number, why, s.Now()); err != nil {
			s.Log.Warn("merge train: couldn't save that a train ended; the next train ends it once it is stale", "repo", repo, "train", run.Number, "err", err)
		}
	}
	s.forgetTrainKnown(repo)
	trainDropBranchKept(ctx, s, repo, run.Branch)
	mergequeue.StopEndedCI(ctx, s.trainHost(), repo, run, s.goBackground, s.Log)
	trainAfterEnd(ctx, s, repo, run.Number, why)
	trainWake(s, repo, run)
}

// trainAfterEnd acts on the trains on top of repo's train n, which just
// ended with why: unless it landed in full (then the one on it waits on the
// base branch now: trainLand reads its CI), they ended with it
// (trainStopAbove).
func trainAfterEnd(ctx context.Context, s *Server, repo string, n int, why string) {
	if why != store.MergeTrainLanded {
		trainStopAbove(ctx, s, repo, n)
	}
}

// trainUnready forgets that pull request pr joined: it joins again with
// its next check, if it is still ready.
func (s *Server) trainUnready(repo string, pr int) {
	s.trainUnreadyUnless(repo, pr, "")
}

// trainUnreadyUnless is trainUnready, unless the pull request joined on
// head (a push's event names the head it moved to: one that joined on
// another head joins again with its next check).
func (s *Server) trainUnreadyUnless(repo string, pr int, head string) {
	if _, _, err := s.trainMarkEdit(context.Background(), repo, pr, func(m store.TrainMark, ok bool) (store.TrainMark, store.TrainMarkEdit) {
		if !ok || m.Ready.IsZero() || (head != "" && m.Head == head) {
			return m, store.TrainMarkSame
		}
		m.Ready = time.Time{}
		return m, store.TrainMarkSave
	}); err != nil {
		s.trainMarksWarn(repo, "merge train: couldn't save that a pull request is no longer ready", err)
	}
}

// ownTestsFailed says whether a finished CI run's conclusion is a failure
// of the tests themselves.
func ownTestsFailed(conclusion string) bool {
	return conclusion == "failure" || conclusion == "timed_out"
}

// fromApp says whether CI event ev comes from app (Mergepace's own), as
// webhook_ci.go skips those.
func fromApp(ev *checkEvent, app *ghapp.App) bool {
	return ev.App != nil && app != nil && ev.App.ID == app.ID
}

// trainRestartWait forgets pull request pr's waiting time in the merge line
// (the mark's First, #1166): changes were asked on it, or its own tests
// failed. It is first ready again with its next join. The mark itself
// stays.
func (s *Server) trainRestartWait(ctx context.Context, repo string, pr int) {
	if pr <= 0 || s.trainStore() == nil {
		return
	}
	if possible, known := s.trainPossible(repo); known && !possible {
		return // no train runs here: nothing is marked
	}
	if _, _, err := s.trainMarkEdit(ctx, repo, pr, func(m store.TrainMark, ok bool) (store.TrainMark, store.TrainMarkEdit) {
		if !ok || m.First.IsZero() {
			return m, store.TrainMarkSame
		}
		m.First = time.Time{}
		return m, store.TrainMarkSave
	}); err != nil {
		s.trainMarksWarn(repo, "merge train: couldn't save that a pull request's waiting time starts again", err)
	}
}

// trainNotWaiting takes pull request pr off the ones ready for a train, on
// any copy, whether it is in the running train or waits for the next one
// (#426: a merged pull request went into the next train). One that is still
// ready joins again with its next check; a closed one is forgotten.
func (s *Server) trainNotWaiting(ctx context.Context, repo string, pr int, closed bool) {
	if s.trainStore() == nil {
		return
	}
	if possible, known := s.trainPossible(repo); known && !possible {
		return // no train runs here: nothing is marked
	}
	if !closed {
		s.trainUnready(repo, pr)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	defer cancel()
	if err := s.trainMarkStore().DropTrainMarks(ctx, repo, []int{pr}); err != nil {
		s.trainMarksWarn(repo, "merge train: couldn't forget a closed pull request; the next train may still hold it", err)
	}
}

// noteTrainEvent acts on a delivery about a train: CI finishing on a train
// branch (read once the burst settles: trainCISoon), and a pull request in
// the running train, or waiting for the next one, that moved on, closed, or
// lost its approval (trainOut, trainNotWaiting).
func (s *Server) noteTrainEvent(ctx context.Context, event string, p *webhookPayload) {
	repo := repoName(p.Repository)
	if !validRepo(repo) {
		return
	}
	switch event {
	case "check_suite", "workflow_run":
		ev := p.CheckSuite
		if event == "workflow_run" {
			ev = p.WorkflowRun
		}
		if p.Action == "completed" && ev != nil && strings.HasPrefix(ev.HeadBranch, mergequeue.TrainPrefix) && mergequeue.FullSHA(ev.HeadSHA) {
			s.trainCISoon(repo)
		} else if p.Action == "completed" && ev != nil && ownTestsFailed(ev.Conclusion) && !fromApp(ev, s.App) {
			// Its own tests failed: its waiting time starts again. Not
			// Mergepace's own merge rules check: it is red whenever the
			// rules hold the head, which mustn't cost a place in line.
			for _, pr := range ev.prNumbers(repo) {
				s.trainRestartWait(ctx, repo, pr)
			}
		}
	case "pull_request":
		pr := p.PullRequest
		if pr == nil || pr.Number <= 0 {
			return
		}
		switch p.Action {
		case "synchronize":
			if run, ok := s.trainKnownOf(repo); ok && run.Moved(pr.Number, pr.Head.SHA) {
				s.trainOut(ctx, repo, pr.Number, "it moved on to a new commit")
			} else if ok && pr.Head.SHA != "" {
				trainOutAbove(ctx, s, repo, pr.Number, "it moved on to a new commit", func(p mergequeue.TrainPull) bool { return p.Head != pr.Head.SHA })
			}
			// Ready on its old head: not any more, on any copy. It joins
			// again with the new head's check.
			if pr.Head.SHA != "" && s.trainStore() != nil {
				if possible, _ := s.trainPossible(repo); possible {
					s.trainUnreadyUnless(repo, pr.Number, pr.Head.SHA)
				}
			}
		case "closed", "converted_to_draft":
			s.trainNotWaiting(ctx, repo, pr.Number, p.Action == "closed")
			// Read as saved, even while the code host can't be read: a train
			// whose pull requests closed then would test on for nothing.
			run, ok, err := trainSavedOf(s, repo)
			if err != nil {
				// The train couldn't be read: read again by itself, and its
				// landing decides each pull request again.
				trainReadLater(ctx, s, repo, err)
			}
			if ok {
				why := "it was " + strings.ReplaceAll(p.Action, "_", " ")
				if _, in := trainHas(run, pr.Number); in {
					s.trainOut(ctx, repo, pr.Number, why)
				} else {
					trainOutAbove(ctx, s, repo, pr.Number, why, func(mergequeue.TrainPull) bool { return true })
				}
			}
		}
	case "pull_request_review":
		pr, rv := p.PullRequest, p.Review
		if pr == nil || rv == nil {
			return
		}
		asked := p.Action == "submitted" && strings.EqualFold(rv.State, "changes_requested")
		if asked {
			s.trainRestartWait(ctx, repo, pr.Number) // changes asked: its waiting time starts again
		}
		if asked || p.Action == "dismissed" {
			s.trainNotWaiting(ctx, repo, pr.Number, false)
			if run, ok := s.trainKnownOf(repo); ok {
				const why = "a review asked for changes or was dismissed"
				if _, in := trainHas(run, pr.Number); in {
					s.trainOut(ctx, repo, pr.Number, why)
				} else {
					trainOutAbove(ctx, s, repo, pr.Number, why, func(mergequeue.TrainPull) bool { return true })
				}
			}
		}
	}
}

// trainCISoon reads CI on repo's running train once the current burst of
// CI events settles (trainCIDelay): events meanwhile join that read, and an
// event after it began asks for another, so none is lost.
func (s *Server) trainCISoon(repo string) {
	st := s.train()
	k := strings.ToLower(repo)
	st.mu.Lock()
	if st.ciWait[k] {
		st.mu.Unlock()
		return
	}
	st.ciWait[k] = true
	delay := st.ciDelay
	st.mu.Unlock()
	run := func() {
		st.mu.Lock()
		delete(st.ciWait, k)
		st.mu.Unlock()
		s.trainCIDone(context.Background(), repo)
	}
	if delay <= 0 {
		run()
		return
	}
	time.AfterFunc(delay, run)
}

// trainCIDone acts on CI on repo's running train, as read now
// (trainCIRead). A read that fails is tried again by itself
// (trainReadLater): once the tests are done no CI event comes again, so
// waiting for the next one could keep the train testing for good (#1999).
func (s *Server) trainCIDone(ctx context.Context, repo string) {
	if err := trainCIRead(ctx, s, repo); err != nil {
		s.Log.Warn("merge train: couldn't read the running train or its CI; Mergepace reads it again by itself", "repo", repo, "err", err)
		trainReadLater(ctx, s, repo, err)
	}
}

// trainCIRead is trainCIDone's work: green lands the train (once, by one
// copy), red ends it and its pull requests merge on their own again,
// anything else (still running) waits for the next event, or for the next
// check of one of its pull requests (trainJoin). It returns the error of a
// read that failed, so nothing was decided.
func trainCIRead(ctx context.Context, s *Server, repo string) error {
	ctx, cancel := context.WithTimeout(ctx, trainWorkFor)
	defer cancel()
	run, state, running, err := s.trainRunning(ctx, repo)
	if err != nil {
		return err
	}
	if !running || state != store.MergeTrainTesting || run.Head == "" {
		return nil
	}
	if possible, known := s.trainPossible(repo); known && !possible {
		// Trains were turned off (or the host's queue on) in the settings
		// meanwhile: nothing merges from it, and its pull requests go on
		// as before. A fact that only can't be read now (CI on train
		// branches, the up-to-date rule) ends nothing: the passing run is
		// kept and CI is read below.
		s.trainEnd(ctx, repo, run, "off")
		s.trainRequeue(repo, run.AllPulls())
		return nil
	}
	ops := s.train().opsFor(s)
	ci, failed, err := ops.ci(ctx, repo, run.BaseBranch, run.Head)
	if err != nil {
		return fmt.Errorf("reading CI on train %d: %w", run.Number, err)
	}
	switch ci {
	case github.ChecksPassing:
		s.trainLand(ctx, repo, run)
	case github.ChecksFailing:
		run.RetryCheck = trainRetryCheck(run) // a stopped first try isn't a failed one
		s.trainRed(ctx, repo, run, failed)
	case github.ChecksStopped:
		s.trainStopped(ctx, repo, run)
	case github.ChecksPending:
		// Only an app's empty check suite left: no event says when it stops
		// counting (#410), so the first pull request is checked again then
		// (suiteWaitWake), which reads CI here again (trainJoin).
		if prs := run.Numbers(); len(prs) > 0 {
			s.suiteWaitWake(ctx, repo, prs[0], run.Head)
		}
		// Only required checks that never ran there left (#418).
		s.trainMissing(ctx, repo, run)
		// Some of its jobs finished: test machines may be free for one more
		// train on top of it.
		trainStack(ctx, s, repo)
	}
	return nil
}

// trainLand merges a green train (mergequeue.Train.Land), once: only the
// copy that moves the saved train from testing to landing does it. The
// train ends whatever happens; the pull requests left are checked again,
// so they build a new train.
func (s *Server) trainLand(ctx context.Context, repo string, run mergequeue.Running) {
	ts, h := s.trainStore(), s.trainHost()
	if ts == nil || h == nil || !s.trainBusy(repo) {
		return
	}
	// A train on top of this one (#1170) takes its place once it landed in
	// full: its CI is read then, once this landing is done (it may be green
	// already, and no event comes for it again).
	above := false
	defer func() {
		s.trainDone(repo)
		if above {
			s.trainCISoon(repo)
		}
	}()
	ok, err := ts.MoveMergeTrain(ctx, repo, run.Number, store.MergeTrainTesting, store.MergeTrainLanding, s.Now())
	if err != nil || !ok {
		return // another copy lands it, or it ended
	}
	info, err := h.Repo(ctx, repo)
	if err != nil || info.ID == "" {
		s.Log.Warn("merge train: couldn't read the repository on the code host, so the train ends unmerged", "repo", repo, "train", run.Number, "err", err)
		s.trainEnd(ctx, repo, run, "unread")
		s.trainRequeue(repo, run.Pulls)
		return
	}
	ctx = s.withLead(ctx, repo) // asked again before each of its merges (mergeOwn)
	landed := mergequeue.Train{Host: h}.Land(ctx, info.ID, run, true, trainLander{s: s, repo: repo, base: run.BaseBranch})
	if len(landed.Merged) > 0 {
		merged := make([]int, 0, len(landed.Merged))
		for _, p := range landed.Merged {
			merged = append(merged, p.Number)
		}
		dctx, dcancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
		if err := s.trainMarkStore().DropTrainMarks(dctx, repo, merged); err != nil {
			s.trainMarksWarn(repo, "merge train: couldn't forget the marks of merged pull requests; they go when the pull requests close", err)
		}
		dcancel()
	}
	if landed.Stop == mergequeue.StopNone {
		// Every one merged: a split goes on with its next half.
		s.Log.Info("merge train: landed", "repo", repo, "train", run.Number, "merged", len(landed.Merged), "halves", len(run.Halves))
		if next := run.Green(); next.Flaky != nil && trainRetryCheck(run) != "" {
			s.trainFlaky(repo, run, *next.Flaky)
		}
		// Land deleted its branch already (its deferred End): no second
		// read of the repository and DELETE for it (#5981).
		landedRun := run
		landedRun.Branch = ""
		above = len(run.Halves) == 0 && len(trainAboveOf(ctx, s, repo, run.Number)) > 0
		s.trainNext(ctx, repo, landedRun, "landed", mergequeue.Running.Green)
		return
	}
	why := string(landed.Stop)
	if err := ts.EndMergeTrain(ctx, repo, run.Number, why, s.Now()); err != nil {
		s.Log.Warn("merge train: couldn't save that a train ended; the next train ends it once it is stale", "repo", repo, "train", run.Number, "err", err)
	}
	s.forgetTrainKnown(repo)
	trainStopAbove(ctx, s, repo, run.Number) // it landed in part: the ones on it can't merge
	s.Log.Info("merge train: landed", "repo", repo, "train", run.Number, "merged", len(landed.Merged), "left", len(landed.Left), "stop", why, "err", landed.Err)
	// A split stops too: the halves still waiting go back as well.
	s.trainRequeue(repo, slices.Concat(append([][]mergequeue.TrainPull{landed.Left}, run.Halves...)...))
	trainWake(s, repo, run)
}

// trainRequeue checks again the pull requests a train left, so the ones
// still ready build a new train.
func (s *Server) trainRequeue(repo string, left []mergequeue.TrainPull) {
	for _, p := range left {
		s.trainUnready(repo, p.Number)
		s.queueCheck(repo, p.Number)
	}
}

// trainLander lands a train's pull requests on the base branch.
type trainLander struct {
	s    *Server
	repo string
	base string
}

func (l trainLander) BaseHead(ctx context.Context) (string, error) {
	return l.s.train().opsFor(l.s).baseHead(ctx, l.repo, l.base)
}

// Merge merges p. While it does, p's merge rules check may pass on
// exactly p.Head (trainLandingPull), so a required check doesn't refuse
// the merge; only p's, and only until this merge is done: the pull
// requests after it stay held until their turn, and the ones a stopped
// train leaves are checked again, held as before.
func (l trainLander) Merge(ctx context.Context, p mergequeue.TrainPull) error {
	l.s.trainLandingSet(l.repo, &p)
	defer l.s.trainLandingSet(l.repo, nil)
	return l.s.train().opsFor(l.s).land(ctx, l.repo, p)
}

// Why a pull request in a green train didn't merge.
var (
	errTrainMoved   = errors.New("it moved on since it joined the group")
	errTrainRules   = errors.New("the merge rules don't allow it now")
	errTrainMainRed = errors.New("the base branch's tests are failing")
	errTrainQueueOn = errors.New("the code host's merge queue is on now")
	errTrainCheck   = errors.New("its merge rules check didn't pass on its head")
)

// landPull merges pull request p of repo as part of a green train: decided
// again now, on exactly p.Head, with main's state (tests failing on main
// stop the train) and every hold of Mergepace's own merge (the stop after
// a bad merge, a pause, the mode, changes asked, claims, the hourly cap).
// Only the fresh-base rule isn't asked: the train's CI tested it on the
// base branch (freshHold lets a landing train's heads through).
//
// Its merge rules check is posted first, through the same check as every
// other (postCheck: the principles, main, the mode), and it merges only
// once that check passed on exactly p.Head: a repository that requires
// the check would refuse the merge while it still says "in merge train".
func (s *Server) landPull(ctx context.Context, repo string, p mergequeue.TrainPull) error {
	s.postCheck(ctx, repo, p.Number, 0, false)
	ans, err := s.decideMerge(ctx, repo, p.Number)
	if err != nil {
		return err
	}
	if ans.Head != p.Head {
		return errTrainMoved
	}
	if s.mainHold(ctx, &ans) {
		return errTrainMainRed
	}
	if !ans.Allowed {
		return errTrainRules
	}
	if !s.postedPass(ctx, repo, p.Number, p.Head) {
		return errTrainCheck
	}
	return s.mergeOwn(ctx, ans, mergeInTrain)
}

// trainLandingSet records the pull request of a green train this copy is
// merging in repo now (trainLander.Merge), or that it is done when p is
// nil.
func (s *Server) trainLandingSet(repo string, p *mergequeue.TrainPull) {
	st := s.train()
	k := strings.ToLower(repo)
	st.mu.Lock()
	defer st.mu.Unlock()
	if p == nil {
		delete(st.landing, k)
		return
	}
	st.landing[k] = *p
}

// trainLandingPull says whether pull request pr of repo is the one of a
// green train this copy is merging now, on exactly head. Only then does
// the fresh-base rule let it through (freshHold): the train's CI tested
// that head on the base branch, and landing checked that the base branch
// holds the train's files just before. Only the copy that lands knows it,
// so a train another copy lands, or one that ended, never loosens it.
func (s *Server) trainLandingPull(repo string, pr int, head string) bool {
	st := s.train()
	st.mu.Lock()
	defer st.mu.Unlock()
	p, ok := st.landing[strings.ToLower(repo)]
	return ok && head != "" && p.Number == pr && p.Head == head
}

// trainHeldPull says whether pull request pr of repo is in its running
// train, as this copy knows it (trainKnownOf): it gets no branch update
// then (#5116's catch-up applies only outside a train), and n is the
// train's number.
func (s *Server) trainHeldPull(repo string, pr int) (n int, in bool) {
	run, ok := s.trainKnownOf(repo)
	if !ok {
		return 0, false
	}
	if _, in = trainHas(run, pr); in {
		return run.Number, true
	}
	if t, _, in := trainInAbove(trainKnownAbove(s, repo), pr); in {
		return t.run.Number, true
	}
	return 0, false
}

// trainHoldWords are the fresh-base hold's words for ans (title, why,
// needs), or the train's when ans's pull request is in the running train
// on its head: then moved is false, so it gets no branch update and no
// builder is started to update it.
func (s *Server) trainHoldWords(ans *mergeAnswer, title, why, needs string) (string, string, string, bool) {
	run, ok := s.trainKnownOf(ans.Repo)
	if !ok {
		return title, why, needs, true
	}
	p, in := trainHas(run, ans.PR)
	if !in {
		if t, p, in := trainInAbove(trainKnownAbove(s, ans.Repo), ans.PR); in && p.Head == ans.Head {
			// On top of the running train: it waits for that one first.
			ans.hold = checkmsg.Train(len(t.run.Numbers())-1, t.run.Branch, true)
			return "Waiting: " + ans.hold.What, stackedTrainWhy(t.run),
				"Nothing to do: Mergepace merges it once the group under it merged and this group's tests pass.", false
		}
	}
	if !in || p.Head != ans.Head {
		return title, why, needs, true
	}
	words := inTrainWhy(run)
	_, now := run.Pull(ans.PR)
	ans.hold = checkmsg.Train(len(run.Numbers())-1, run.Branch, now)
	if !now {
		words = halfWaitsWhy(run)
	}
	return "Waiting: " + ans.hold.What, words,
		"Nothing to do: Mergepace merges it once the group's tests pass.", false
}

// TrainPauseStore keeps why a repository's trains are paused (store.DB's,
// #418).
type TrainPauseStore interface {
	EndMergeTrainMissing(ctx context.Context, repo string, n int, checks []string, at time.Time) (ok bool, err error)
	MergeTrainPaused(ctx context.Context, repo string) (p store.MergeTrainPause, ok bool, err error)
	MoveMergeTrainPause(ctx context.Context, repo, before, after string) error
}

// TrainPauser is a MergeTrainStore that also keeps pauses, as the
// database's does; err while it isn't connected. Without it a train a
// required check never ran on still ends, but the next one is built as
// before.
type TrainPauser interface {
	TrainPauses() (TrainPauseStore, error)
}

// trainPauses is where pauses are saved; nil when nowhere.
func (s *Server) trainPauses() (TrainPauseStore, error) {
	if p, ok := s.trainStore().(TrainPauser); ok {
		return p.TrainPauses()
	}
	return nil, nil
}

// trainMissing ends repo's testing train run when all its CI still waits
// for is required checks that never reported on it (HeadSuite.Missing, from
// the read trainCIDone just made): nothing merges from it, trains pause,
// and every pull request in it or waiting for the next one is checked
// again, to merge by itself. A check may come late, so the train first gets
// github.SuiteWait from when it was built, as an app with an empty check
// suite does; its first pull request is checked again then, which reads its
// CI again (trainJoin).
func (s *Server) trainMissing(ctx context.Context, repo string, run mergequeue.Running) {
	if s.GitHub == nil {
		return
	}
	owner, name, _ := strings.Cut(repo, "/")
	hs, ok := s.GitHub.HeadSuites(owner, name, run.Head)
	if !ok || len(hs.Missing) == 0 {
		return
	}
	if until := run.Started.Add(github.SuiteWait); s.Now().Before(until) {
		if prs := run.Numbers(); len(prs) > 0 && s.checksOn() {
			s.scheduleRetry(checkJob{repo: repo, pr: prs[0], at: until})
		}
		return
	}
	ps, err := s.trainPauses()
	if ps != nil || err != nil {
		ended := false
		if err == nil {
			ended, err = ps.EndMergeTrainMissing(ctx, repo, run.Number, hs.Missing, s.Now())
		}
		if err != nil {
			s.Log.Warn("merge train: couldn't save that a required check never ran on it; the next check tries again", "repo", repo, "train", run.Number, "err", err)
			return
		}
		if !ended {
			return // another copy ended it, or lands it
		}
	}
	s.Log.Info("merge train: a required check never ran on it, so it ends and its pull requests merge one by one", "repo", repo, "train", run.Number, "checks", hs.Missing)
	// Not ready any more: two that are ready wait for each other instead of
	// being brought up to date (mayCatchUp).
	waiting := s.trainReady(repo, s.Now())
	for _, p := range waiting {
		s.trainUnready(repo, p.Number)
	}
	s.trainEnd(ctx, repo, run, store.MergeTrainMissingCheck)
	s.trainRequeue(repo, run.AllPulls())
	for _, p := range waiting {
		s.queueCheck(repo, p.Number)
	}
}

// trainPaused says whether repo's trains are paused because required checks
// never ran on the last one, and in which words, until mergequeue.Pause
// lifts it. A pause that can't be read counts as one (fail closed), with no
// words. It is for merge decisions, which read what the base branch requires
// anyway; what it finds is noted for trainPauseShown.
func (s *Server) trainPaused(ctx context.Context, repo string) (why string, paused bool) {
	saved, why, paused := s.trainPause(ctx, repo, func(saved store.MergeTrainPause) (bool, error) {
		owner, name, _ := strings.Cut(repo, "/")
		return s.GitHub.StillRequired(integration.WithCaller(ctx, "merge train"), owner, name, saved.BaseBranch, saved.Checks)
	})
	st := s.train()
	st.mu.Lock()
	defer st.mu.Unlock()
	if key := strings.ToLower(repo); saved.Number != 0 && !paused {
		st.lifted[key] = saved.Number
	} else {
		delete(st.lifted, key)
	}
	return why, paused
}

// trainPauseShown is why repo's trains are paused, in words for the places
// that describe trains (repo_status, Setup, Rules), or "". It reads only
// what is saved, never the code host: that the checks aren't required any
// more shows once a merge decision here has seen it (trainPaused).
func (s *Server) trainPauseShown(ctx context.Context, repo string) string {
	saved, why, _ := s.trainPause(ctx, repo, nil)
	st := s.train()
	st.mu.Lock()
	defer st.mu.Unlock()
	if saved.Number != 0 && st.lifted[strings.ToLower(repo)] == saved.Number {
		return ""
	}
	return why
}

// trainPause reads repo's saved pause (zero when none is, or it can't be
// read) and whether it holds; still, when given, asks the code host whether
// the pause's checks are required still.
func (s *Server) trainPause(ctx context.Context, repo string, still func(store.MergeTrainPause) (bool, error)) (saved store.MergeTrainPause, why string, paused bool) {
	ps, err := s.trainPauses()
	if ps == nil && err == nil {
		return saved, "", false
	}
	ok := false
	if err == nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
		saved, ok, err = ps.MergeTrainPaused(rctx, repo)
		cancel()
	}
	if err != nil {
		s.trainMarksWarn(repo, "merge train: couldn't read whether trains are paused; no train now", err)
		return store.MergeTrainPause{}, "", true
	}
	if !ok {
		return store.MergeTrainPause{}, "", false
	}
	ciAt := ""
	if ci, ok := s.Setup.(SetupTrainCI); ok {
		ciAt = ci.CICommit(ctx, repo, mergequeue.TrainCIEvent)
	}
	var ask func() (bool, error)
	if still != nil && s.GitHub != nil {
		ask = func() (bool, error) { return still(saved) }
	}
	p := mergequeue.Pause{Train: saved.Number, Checks: saved.Checks, Base: saved.Base}
	if p.Lifted(ciAt, ask) {
		return saved, "", false
	}
	return saved, p.Why(), true
}

// trainPauseHolds says whether ans's pull request can't join a train because
// trains are paused, and says so on it.
func (s *Server) trainPauseHolds(ctx context.Context, ans mergeAnswer) bool {
	why, paused := s.trainPaused(ctx, ans.Repo)
	if paused {
		s.noteTrainSkipped(ans.Repo, events.TrainSkipCI)
		if why != "" {
			s.holdMerge(ans, why, time.Time{})
		}
	}
	return paused
}

// trainPauseCarried takes repo's pause along a push from before to after
// that changed no CI file.
func (s *Server) trainPauseCarried(ctx context.Context, repo, before, after string) {
	ps, err := s.trainPauses()
	if ps == nil && err == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	defer cancel()
	if err == nil {
		err = ps.MoveMergeTrainPause(ctx, repo, before, after)
	}
	if err != nil {
		// Left behind, the pause lifts: the next train ends the same way.
		s.Log.Warn("merge train: couldn't take the pause along a push; one more train may be tried", "repo", repo, "err", err)
	}
}

// A second merge train on top of the first (#1170; mergequeue/stack.go):
// built on the running train's head while that one is tested, when
// mergequeue.MayStack allows it. Only the train on the base branch is ever
// landed (trainCIDone reads it alone); once it lands in full the store hands
// its place to the train on top (store.DB.EndMergeTrain), whose CI is then
// read. When it ends in any other way the store ends the trains on top of
// it too, and trainStopAbove stops their CI and checks their pull requests
// again, which keep their place in line.

// MergeTrainStacker is the part of a MergeTrainStore that keeps trains on
// top of the running one (store.DB's); without it one train runs at a time.
type MergeTrainStacker interface {
	StartMergeTrainOn(ctx context.Context, repo string, on int, at time.Time) (n int, ok bool, err error)
	MergeTrainsOn(ctx context.Context, repo string, n int) ([]store.MergeTrain, error)
	MergeTrainsEndedOn(ctx context.Context, repo string, n int) ([]store.MergeTrain, error)
}

// trainStacked is a running train on top of another, with its saved state.
type trainStacked struct {
	run   mergequeue.Running
	state string
}

// trainStacker is where trains on top of the running one are saved; nil
// when nowhere (one train at a time).
func trainStacker(s *Server) MergeTrainStacker {
	ts, _ := s.trainStore().(MergeTrainStacker)
	return ts
}

// trainAboveOf reads the running trains on top of train n of repo, the one
// on n first; none when they can't be read (nothing then counts as held by
// them: landing decides each pull request again on its exact head anyway).
func trainAboveOf(ctx context.Context, s *Server, repo string, n int) []trainStacked {
	ts := trainStacker(s)
	if ts == nil || n <= 0 {
		return nil
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	defer cancel()
	saved, err := ts.MergeTrainsOn(rctx, repo, n)
	if err != nil {
		s.Log.Warn("merge train: couldn't read the trains on top of the running one", "repo", repo, "train", n, "err", err)
		return nil
	}
	out := make([]trainStacked, 0, len(saved))
	for _, t := range saved {
		out = append(out, trainStacked{run: runningOf(t), state: t.State})
	}
	return out
}

// trainKnownAbove is the trains on top of repo's running one as this copy
// last read them (trainRunning), for words and branch updates only.
func trainKnownAbove(s *Server, repo string) []trainStacked {
	if _, ok := s.trainKnownOf(repo); !ok {
		return nil
	}
	st := s.train()
	st.mu.Lock()
	defer st.mu.Unlock()
	k, _ := st.known.Get(strings.ToLower(repo))
	return k.above
}

// trainInAbove is the train on top of the running one that holds pull
// request pr, and pr in it; ok is false when none does.
func trainInAbove(above []trainStacked, pr int) (t trainStacked, p mergequeue.TrainPull, ok bool) {
	for _, t := range above {
		if p, in := trainHas(t.run, pr); in {
			return t, p, true
		}
	}
	return trainStacked{}, mergequeue.TrainPull{}, false
}

// stackedTrainWhy is the words a train on top of another puts on its pull
// requests.
func stackedTrainWhy(r mergequeue.Running) string {
	return fmt.Sprintf("Being tested together (%s), on top of the group being tested now: Mergepace merges them once that group merged and their tests pass on %s.", trainRefs(r.Numbers()), r.Branch)
}

// trainsAtOnce is merge.trains_at_once in force for repo; 1 when it can't
// be read (one train at a time, as before #1170).
func trainsAtOnce(s *Server, repo string) int {
	if cfg, ok := s.plannerSettingOf(repo); ok {
		return cfg.TrainsAtOnce()
	}
	return 1
}

// trainStackFacts are the facts mergequeue.MayStack decides on for a train
// on top of bottom and above (repo's running trains), with ready the pull
// requests waiting outside them, and repo's ID on h. The code host is read
// last (the repository, then its queue of test jobs), only when everything
// else allows a train, so a refusal costs no read.
func trainStackFacts(ctx context.Context, s *Server, h codehost.Host, repo string, bottom mergequeue.Running, above []trainStacked, ready int) (mergequeue.StackFacts, string) {
	f := mergequeue.StackFacts{Trains: 1 + len(above), Most: trainsAtOnce(s, repo), Ready: ready, Splitting: splitting(bottom)}
	probe := f
	probe.QueueKnown = true
	if !mergequeue.MayStack(probe) {
		return f, "" // no: nothing is read
	}
	info, err := h.Repo(ctx, repo)
	if err != nil || info.ID == "" {
		return f, ""
	}
	n, err := h.QueuedRuns(integration.WithCaller(ctx, "merge train"), info.ID)
	if err != nil {
		s.Log.Debug("merge train: couldn't read the queued test jobs, so no train starts on top of the running one", "repo", repo, "err", err)
		return f, info.ID
	}
	f.JobsQueued, f.QueueKnown = n, true
	return f, info.ID
}

// trainStack starts one more train on repo's running ones when
// mergequeue.MayStack allows it: built on the top train's head from the
// pull requests ready outside every running train, saved before its pull
// requests are held. It says whether one started. The top train must be
// testing with its head saved: a train still being built has nothing to
// build on yet.
func trainStack(ctx context.Context, s *Server, repo string) bool {
	ts, stk, h, ops := s.trainStore(), trainStacker(s), s.trainHost(), s.train().opsFor(s)
	if ts == nil || stk == nil || h == nil || !s.trainOn(ctx, repo) || trainsAtOnce(s, repo) < 2 {
		return false
	}
	bottom, state, running, err := s.trainRunning(ctx, repo)
	if err != nil || !running {
		return false
	}
	above := trainAboveOf(ctx, s, repo, bottom.Number)
	top, topState := bottom, state
	if len(above) > 0 {
		top, topState = above[len(above)-1].run, above[len(above)-1].state
	}
	if topState != store.MergeTrainTesting || !mergequeue.FullSHA(top.Head) {
		return false
	}
	now := s.Now()
	runs := []mergequeue.Running{bottom}
	for _, a := range above {
		runs = append(runs, a.run)
	}
	ready := mergequeue.OutsideTrains(s.trainReady(repo, now), runs...)
	if len(ready) < 2 || !s.trainBusy(repo) {
		return false
	}
	defer s.trainDone(repo)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainWorkFor)
	defer cancel()
	facts, repoID := trainStackFacts(ctx, s, h, repo, bottom, above, len(ready))
	if !mergequeue.MayStack(facts) {
		return false
	}
	n, ok, err := stk.StartMergeTrainOn(ctx, repo, top.Number, now)
	if err != nil || !ok {
		if err != nil {
			s.Log.Warn("merge train: couldn't take the number of a train on top of the running one", "repo", repo, "err", err)
		}
		return false
	}
	end := func(why string) bool {
		if err := ts.EndMergeTrain(ctx, repo, n, why, s.Now()); err != nil {
			s.Log.Warn("merge train: couldn't save that a train ended; the next train ends it once it is stale", "repo", repo, "train", n, "err", err)
		}
		s.forgetTrainKnown(repo)
		return false
	}
	s.trainFillFiles(ctx, h, repo, repoID, ready)
	s.trainFillLine(ctx, repo, ready)
	t := s.trainFix(repo, readyPulls(ready), "")
	t.Order = mergequeue.LineOrder(now, s.mergeWait(repo))
	built, err := t.Build(ctx, repoID, n, top.Head, ops.size(repo), ready)
	if err != nil || built.Branch == "" {
		if err != nil {
			s.Log.Warn("merge train: couldn't build the train on top of the running one", "repo", repo, "train", n, "err", err)
		}
		return end("not_built")
	}
	run := built.Running(bottom.BaseBranch, now)
	run.On = top.Number
	if err := ts.SaveMergeTrain(ctx, repo, savedOf(run, store.MergeTrainTesting), s.Now()); err != nil {
		// The train under it ended meanwhile (and so ended this one), or
		// the save failed: nothing of it may merge.
		s.Log.Info("merge train: the train on top of the running one wasn't saved, so it ends", "repo", repo, "train", n, "err", err)
		t.End(ctx, repoID, built.Branch)
		mergequeue.StopEndedCI(ctx, h, repo, run, s.goBackground, s.Log)
		return end("unsaved")
	}
	s.forgetTrainKnown(repo)
	s.noteTrainFormed(repo, n, len(run.Pulls))
	for _, p := range run.Pulls {
		s.holdMerge(mergeAnswer{Repo: repo, PR: p.Number, Head: p.Head}, stackedTrainWhy(run), time.Time{})
	}
	s.Log.Info("merge train: built on top of the running one; its CI tests what the base branch will be", "repo", repo, "train", n, "on", top.Number, "branch", run.Branch, "prs", run.Numbers())
	return true
}

// trainStopAbove acts on the trains on top of repo's train n that ended
// with it (store.MergeTrainUnder: n ended without landing in full): their
// branches are deleted, their CI stopped, and their pull requests checked
// again; each keeps its place in line (its mark's first ready time).
func trainStopAbove(ctx context.Context, s *Server, repo string, n int) {
	stk := trainStacker(s)
	if stk == nil {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	ended, err := stk.MergeTrainsEndedOn(rctx, repo, n)
	cancel()
	if err != nil {
		s.Log.Warn("merge train: couldn't read the trains that ended with the one under them; their CI runs to its end", "repo", repo, "train", n, "err", err)
		return
	}
	for _, t := range ended {
		run := runningOf(t)
		s.Log.Info("merge train: the train under it ended, so it ends too and its pull requests keep their place", "repo", repo, "train", run.Number, "on", run.On, "prs", run.Numbers())
		s.trainDropBranch(ctx, repo, run.Branch)
		mergequeue.StopEndedCI(ctx, s.trainHost(), repo, run, s.goBackground, s.Log)
		s.trainRequeue(repo, run.Pulls)
	}
}

// trainOutAbove takes pull request pr out of the train on top of repo's
// running one that holds it, when moved says it left (a new push, changes
// asked, closed): that train ends, and so do those on it (trainStopAbove);
// the rest are checked again. It says whether one ended.
func trainOutAbove(ctx context.Context, s *Server, repo string, pr int, why string, moved func(mergequeue.TrainPull) bool) bool {
	bottom, running := s.trainKnownOf(repo)
	if !running {
		return false
	}
	t, p, in := trainInAbove(trainAboveOf(ctx, s, repo, bottom.Number), pr)
	if !in || !moved(p) {
		return false
	}
	s.Log.Info("merge train: a pull request left the train on top of the running one, so it ends and the rest wait for the next", "repo", repo, "train", t.run.Number, "pr", pr, "why", why)
	s.trainEnd(ctx, repo, t.run, "out")
	s.trainUnready(repo, pr)
	for _, n := range t.run.Numbers() {
		if n != pr {
			s.queueCheck(repo, n)
		}
	}
	return true
}

// A running train's tests read again after a read failed (#1999).
//
// CI finishing on a train's branch is an event (trainCISoon), and the read
// it makes lands or ends the train. When that read fails (the code host's
// limit ran out, the store couldn't be read) no later event comes for tests
// that are done, so the train would stay testing and hold every pull request
// ready to merge behind it. Instead the read is tried again by itself, once:
// at the limit's reset when the code host says when, otherwise after
// trainReadRetry, with the due-work scheduler's growing wait after each
// failure after that (duework: a rate limit waits for its reset and counts
// as no failure). The time is saved on the scheduler (Scheduler.WakeAt), so
// a restart or another server copy keeps it.
//
// It is no timer that reads the code host again and again: the job runs only
// when a read failed, once more when a train has gone unsaved for
// trainStaleFor (trainRunning then ends it, with no read of the code host),
// and once for each repository the scheduler first saves; a run that finds
// nothing testing reads nothing from the code host.

// trainReadJob names the due-work job and its saved rows: keep it.
const trainReadJob = "merge-train-read"

// trainReadRetry is the wait before the first try again when the failed
// read says no reset time (the scheduler's own first back-off).
const trainReadRetry = duework.DefaultBackoff

// trainReadJobOf is the due-work job over repos (CheckJobs' list). Loop:
// one copy at a time runs a pair, also in always mode.
func trainReadJobOf(s *Server, repos func(context.Context) ([]string, error)) duework.Job {
	return duework.Job{Name: trainReadJob, Repos: repos, Loop: true, Run: func(ctx context.Context, repo string, _ time.Time) (time.Time, error) {
		return runTrainRead(ctx, s, repo)
	}}
}

// runTrainRead is one run of the job for repo: it reads the running train
// and its CI again (trainCIRead), and is next due when the train, if it is
// still running, has gone unsaved for too long (trainReadStaleAt). A read
// that fails returns its error: the scheduler tries again after the
// limit's reset or its growing wait, for this repository only.
func runTrainRead(ctx context.Context, s *Server, repo string) (time.Time, error) {
	if trainDropPending(s, repo) {
		if err := trainSweepBranches(background(ctx, "merge train"), s, repo); err != nil {
			return time.Time{}, err
		}
		trainDropSet(s, repo, false)
	}
	if possible, known := s.trainPossible(repo); (known && !possible) || s.trainStore() == nil {
		return time.Time{}, nil // no train runs here: nothing to read
	}
	if err := trainCIRead(background(ctx, "merge train"), s, repo); err != nil {
		return time.Time{}, err
	}
	return trainReadStaleAt(ctx, s, repo), nil
}

// trainReadStaleAt is when repo's running train, as saved, has gone unsaved
// long enough that trainRunning ends it; zero when none runs or it can't be
// read (the next failed read or build saves a time again).
func trainReadStaleAt(ctx context.Context, s *Server, repo string) time.Time {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	defer cancel()
	t, ok, err := s.trainStore().MergeTrainRunning(rctx, repo)
	if err != nil || !ok {
		return time.Time{}
	}
	if t.State != store.MergeTrainTesting {
		return t.Updated.Add(trainAbandonedFor)
	}
	return t.Updated.Add(trainStaleFor)
}

// trainReadLater saves that repo's running train is read again, after a
// read that failed with err: at the limit's reset when err says when,
// otherwise after trainReadRetry.
func trainReadLater(ctx context.Context, s *Server, repo string, err error) {
	now := s.Now()
	at := now.Add(trainReadRetry)
	if l, ok := integration.AsLimit(err); ok && l.LimitedUntil().After(now) {
		at = l.LimitedUntil()
	}
	trainReadAt(ctx, s, repo, at)
}

// trainReadAt saves that repo's running train is read again at at (sooner
// if it is due sooner already). Nothing without a scheduler: then the next
// CI event or check of one of its pull requests reads it, as before.
func trainReadAt(ctx context.Context, s *Server, repo string, at time.Time) {
	if s.Due == nil || !validRepo(repo) {
		return
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	defer cancel()
	if err := s.Due.WakeAt(wctx, trainReadJob, strings.ToLower(repo), at); err != nil {
		s.Log.Warn("merge train: couldn't save when to read the train again; the next CI event or check reads it", "repo", repo, "err", err)
	}
}

// trainStuckItem is the Stuck row for repo's train that has been testing
// for much longer than its tests take (mergequeue.Running.StuckTesting, with
// the time trains that landed lately took), read only from what is saved.
// ok is false when there is none, or it can't be read.
func trainStuckItem(ctx context.Context, s *Server, repo string, now time.Time) (stuck.Item, bool) {
	ts := s.trainStore()
	if possible, known := s.trainPossible(repo); (known && !possible) || ts == nil {
		return stuck.Item{}, false
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	t, ok, err := ts.MergeTrainRunning(rctx, repo)
	cancel()
	if err != nil || !ok || t.State != store.MergeTrainTesting || now.Sub(t.Started) < mergequeue.StuckAfter {
		return stuck.Item{}, false
	}
	why, fix, held := runningOf(t).StuckTesting(trainTypical(ctx, s, repo, now), t.Updated.Add(trainStaleFor), now)
	if !held {
		return stuck.Item{}, false
	}
	return stuck.Item{Kind: stuck.Held, Ref: repo, Since: t.Started, Why: why, Fix: fix}, true
}

// trainDropBranchKept deletes an ended train's branch. When the code host
// can't be read or the delete fails, the branch would stay for good (nothing
// else asks for it again), so the same saved wait as a failed CI read is
// kept (trainReadLater): the train read job then runs trainSweepBranches
// again, on any server copy, until the branch is gone.
func trainDropBranchKept(ctx context.Context, s *Server, repo, branch string) {
	h := s.trainHost()
	if h == nil || branch == "" {
		return
	}
	err := func() error {
		info, err := h.Repo(ctx, repo)
		if err != nil {
			return err
		}
		if info.ID == "" {
			return errors.New("the code host didn't name the repository")
		}
		return h.DeleteBranch(ctx, info.ID, branch)
	}()
	if err != nil {
		s.Log.Warn("merge train: couldn't delete an ended train's branch; Mergepace tries again by itself", "repo", repo, "branch", branch, "err", err)
		trainDropSet(s, repo, true)
		trainReadLater(ctx, s, repo, err)
	}
}

// trainDropSet remembers (or forgets) that repo has an ended train's branch
// still to delete. Only this copy's memory: the wait itself is saved, and the
// branch is also found again by the next sweep, which lists the branches.
func trainDropSet(s *Server, repo string, pending bool) {
	st := s.train()
	st.mu.Lock()
	defer st.mu.Unlock()
	if pending {
		st.dropped[strings.ToLower(repo)] = true
	} else {
		delete(st.dropped, strings.ToLower(repo))
	}
}

func trainDropPending(s *Server, repo string) bool {
	st := s.train()
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.dropped[strings.ToLower(repo)]
}

// trainBranchesListed is how many of a repository's branches one sweep reads.
const trainBranchesListed = 500

// trainSweepBranches deletes the train branches of repo that no saved
// running train (or train on top of it) owns: what an ended train left when
// the code host couldn't be read (trainDropBranchKept). The branches are
// listed before the running trains are read, so a train another copy starts
// meanwhile (its number is saved before its branch is made) is never taken
// for a leftover. A host that can't list branches, or no train store, has
// nothing to sweep. It returns the first error, so the scheduler waits and
// runs it again.
func trainSweepBranches(ctx context.Context, s *Server, repo string) error {
	ts, h := s.trainStore(), s.trainHost()
	lister, ok := h.(codehost.BranchLister)
	if ts == nil || !ok {
		return nil
	}
	info, err := h.Repo(ctx, repo)
	if err != nil {
		return err
	}
	if info.ID == "" {
		return nil
	}
	list, _, err := lister.Branches(ctx, info.ID, trainBranchesListed)
	if err != nil {
		return err
	}
	var left []string
	for _, b := range list {
		if n, ok := strings.CutPrefix(b.Name, mergequeue.TrainPrefix); ok && n != "" {
			left = append(left, b.Name)
		}
	}
	if len(left) == 0 {
		return nil
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	defer cancel()
	keep := map[string]bool{}
	run, running, err := ts.MergeTrainRunning(rctx, repo)
	if err != nil {
		return err
	}
	if running {
		keep[mergequeue.TrainBranch(run.Number)] = true
		if st := trainStacker(s); st != nil {
			above, err := st.MergeTrainsOn(rctx, repo, run.Number)
			if err != nil {
				return err
			}
			for _, t := range above {
				keep[mergequeue.TrainBranch(t.Number)] = true
			}
		}
	}
	var first error
	for _, name := range left {
		if keep[name] {
			continue
		}
		if err := h.DeleteBranch(ctx, info.ID, name); err != nil && first == nil {
			first = err
		}
	}
	return first
}
