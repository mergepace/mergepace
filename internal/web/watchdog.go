package web

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/savedfacts"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/watchdog"
	"github.com/mergepace/mergepace/internal/whoseturn"
)

// The watchdog in the server (#3938, #3950): the no-stall rules of
// internal/watchdog, run on each dispatcher run and acted on.
//
// It runs inside the dispatcher's own read of a repository (RepoFacts), so
// it runs after each claim, release, merge, CI result and agent start (each
// runs the dispatcher) and at the repository's own pace in between (the
// dispatcher's backstop: every 10 minutes while busy, slower as it goes
// quiet; AGENTS.md "Events first, not timers"). It reads no code host: its
// facts are what that run already read, the saved starts (the database)
// and the merge stop as the merge decisions keep it.
//
// Self-heals:
//   - idle team: one builder for the free tasks (dispatch.RepoFacts.
//     WatchdogStart), its reason carrying dispatch.WatchdogMark; at most one
//     per repository per watchdog.WatchdogStartEvery, read from the saved
//     starts, so a restart or another server copy doesn't start a second;
//   - green and approved, not merged: the merge check again for that head,
//     once;
//   - a stop after a bad merge that should have ended (main green for 30
//     minutes, with "until main is green"): brought up to date, once, which
//     ends it. A stop a person must end isn't touched;
//   - starts that found no task: the clash they met is named in held.
//
// A finding still there after its self-heal puts its Needs-you line in
// held (dispatch.HeldWatchdog), where repo_status shows it and Stuck now's
// held item (Today's Needs you) lists it.
//
// What it tried, and since when a head has been green and approved, are
// kept in memory: after a restart a self-heal may be tried once more (a
// merge check, or bringing the stop up to date: neither loosens a rule)
// and a head counts as green from the first run that sees it (later, never
// sooner).

const (
	// watchdogStarts is how many of a repository's newest starts the
	// watchdog reads.
	watchdogStarts = 50
	// watchdogRepos bounds the repositories the watchdog remembers.
	watchdogRepos = 5000
	// watchdogTried bounds the self-heals remembered per repository, and
	// watchdogTriedFor how long each is.
	watchdogTried    = 100
	watchdogTriedFor = 24 * time.Hour
	// watchdogFixerGrace is how long a failing head may wait for the
	// dispatcher's builder before no fixer counts as coming (Stuck now's
	// stuck.FailingNotFixedAfter).
	watchdogFixerGrace = 20 * time.Minute
	// watchdogPulls bounds the pull requests remembered per repository.
	watchdogPulls = 200
)

// watchdogState is what the watchdog remembers, per repository (lower
// case). Safe for concurrent use.
type watchdogState struct {
	mu    sync.Mutex
	repos *listcache.LRU[string, *repoWatch]
}

// repoWatch is one repository's watchdog memory.
type repoWatch struct {
	// green is, per pull request, the head that is green and approved and
	// since when (the first run that saw it so).
	green map[int]greenSeen
	// failing is, per agent pull request with failing tests, its head and
	// since when (the first run that saw it so), for invariant 6.
	failing map[int]greenSeen
	// tried are the self-heals tried, oldest first.
	tried []watchdog.Tried
	// asked: the last run asked for a watchdog start, so a held one is
	// logged once, not every run.
	asked bool
}

type greenSeen struct {
	head  string
	since time.Time
}

// watchdogPull is what the dispatcher's read saw of one open agent pull
// request: its head, whether that head is green and approved for an agent
// or Mergepace to merge, and the merge decision in words.
type watchdogPull struct {
	pr     int
	head   string
	ready  bool
	answer string
}

// lastStartsReader is a LauncherStore that reads a repository's newest
// starts (store.DB.LastRepoStarts).
type lastStartsReader interface {
	LastRepoStarts(ctx context.Context, repo string, n int) ([]launcher.Start, error)
}

// watch is repo's memory, made when missing (under w.mu).
func (w *watchdogState) watch(repo string) *repoWatch {
	key := strings.ToLower(repo)
	if w.repos == nil {
		w.repos = listcache.NewLRU[string, *repoWatch](watchdogRepos, watchdogRepos, seenOwner)
	}
	r, ok := w.repos.Get(key)
	if !ok {
		r = &repoWatch{green: map[int]greenSeen{}, failing: map[int]greenSeen{}}
		w.repos.Put(key, r)
	}
	return r
}

// watchdogRun runs the watchdog for repo on the dispatcher's facts f (as
// RepoFacts read them, with pulls its agent pull requests) and applies its
// self-heals: f gets the watchdog's start and held lines. queue is the
// task queue the run read, for the clash a start would meet, and stuckOf
// gives Stuck now's items (stuckLists.Full), for recovery.
func (s *Server) watchdogRun(ctx context.Context, repo string, f *dispatch.RepoFacts, pulls []watchdogPull, queue route.Queue, stuckOf func() []stuck.Item) {
	now := s.Now()
	s.holdForMain(repo, f)
	starts, startsOK := s.watchdogStarts(ctx, repo)
	wf := s.watchdogFacts(ctx, repo, *f, starts, startsOK, pulls, queueClash(queue), now)
	findings := watchdog.Check(wf, now)
	recheck, endStop, update := s.watchdogHeal(repo, f, findings, now)
	// An operator's fixes, before recovery, so a fixer one asked for is
	// in this run's decision (docs/design/operator).
	var refs savedfacts.Refs
	fixes := operatorFixesIn{Fixes: s.Recovery.Fixes, Now: s.Now, Log: s.Log, Event: s.Events.Add,
		Facts: func(now time.Time) (recovery.Facts, bool) {
			facts := stuckFacts(repo, *f, findings, stuckOf, now, s.mainRedSince)
			var held []dispatch.HeldReason
			if s.Launch.Held != nil {
				held = s.Launch.Held(repo)
			}
			var read bool
			refs, read = s.recoveryRefsFor(ctx, repo, &facts, held, findings, pulls, starts, now)
			return facts, read && startsOK
		},
		Mode: func(ctx context.Context) (recovery.Mode, int, error) {
			if s.Settings != nil {
				s.Settings.ReadFresh(repo) // another copy may have changed it since the press
			}
			cfg, err := s.repoConfigSaved(ctx, repo)
			return recovery.ParseMode(cfg.RecoveryMode()), cfg.RecoveryActionsADay(), err
		},
		Act: func(ctx context.Context, c recovery.Candidate, key, who string, perDay int) (string, bool) {
			acts, _ := s.Recovery.Store.(RecoveryActions)
			if acts == nil {
				return "didn't " + c.String() + ": its try couldn't be saved", false
			}
			return s.recoveryAct(ctx, acts, repo, c, key, who, perDay, refs, s.recoveryStillFn(repo, findings))
		}}
	if s.Router != nil {
		fixes.Config = s.Router.ConfigOf
	}
	noteOperatorFixes(ctx, fixes, repo)
	s.recoveryNote(ctx, repo, f, findings, pulls, starts, stuckOf) // after the rules: recovery (docs/design/recovery)
	// Operator cases, with recovery on or off (docs/design/operator).
	cases := stuckCasesIn{Cases: s.Recovery.Cases, Now: s.Now, Log: s.Log, DueAt: s.recoveryDueAt}
	if s.Router != nil {
		cases.Config = s.Router.ConfigOf
	}
	noteStuckCases(ctx, cases, repo, func(now time.Time) recovery.Facts {
		return stuckFacts(repo, *f, findings, stuckOf, now, s.mainRedSince)
	})
	if line := s.slotStallLine(repo, pulls); line != "" {
		f.WatchdogHolds = append(f.WatchdogHolds, line)
	}
	// Acted on once the memory is let go: both may read and save.
	for _, pr := range recheck {
		s.queueCheck(repo, pr)
	}
	if endStop {
		s.endStaleStop(ctx, repo)
	}
	s.updateNoFixer(ctx, repo, update)
}

// watchdogHeal applies findings to f (the watchdog's start and held lines)
// and notes the self-heals tried, and returns the pull requests whose merge
// to check again and whether to bring the merge stop up to date: each
// self-heal once per condition.
func (s *Server) watchdogHeal(repo string, f *dispatch.RepoFacts, findings []watchdog.Finding, now time.Time) (recheck []int, endStop bool, update []watchdogPull) {
	s.watchdogMem.mu.Lock()
	defer s.watchdogMem.mu.Unlock()
	rw := s.watchdogMem.watch(repo)
	asked := false
	for _, x := range findings {
		switch x.Heal {
		case watchdog.HealStartBuilder:
			f.WatchdogStart, asked = true, true
			if !rw.asked {
				s.Log.Info("watchdog: starting a builder: "+dispatch.WatchdogMark, "repo", repo, "why", x.Why)
				// One per WatchdogStartEvery, as the starts themselves are.
				s.noteHealed(repo, x, now, now.Truncate(watchdog.WatchdogStartEvery).Unix())
			}
		case watchdog.HealRecheckMerge:
			if !rw.triedSince(x.Invariant, x.PR, x.Since) {
				rw.try(x.Invariant, x.PR, now)
				s.Log.Info("watchdog: checking the merge again", "repo", repo, "pr", x.PR, "why", x.Why)
				recheck = append(recheck, x.PR)
				s.noteHealed(repo, x, now, x.Since.Unix())
			}
		case watchdog.HealEndMergeStop:
			if !rw.triedSince(x.Invariant, 0, x.Since) {
				rw.try(x.Invariant, 0, now)
				s.Log.Info("watchdog: bringing the merge stop up to date", "repo", repo, "why", x.Why)
				endStop = true
				s.noteHealed(repo, x, now, x.Since.Unix())
			}
		case watchdog.HealStuckItem:
			// Stuck now's held item says it (Needs you). Its head is
			// brought up to date with the base branch once (updateNoFixer):
			// a fresh run settles a flaky or slow-runner failure, or one a
			// file clash kept builders from fixing, that cleared since.
			f.WatchdogHolds = append(f.WatchdogHolds, noFixerLine(x.PR))
			if x.Head != "" {
				update = append(update, watchdogPull{pr: x.PR, head: x.Head})
			}
		case watchdog.HealNameClash:
			if x.Clash != nil && x.NeedsYou == "" {
				f.WatchdogHolds = append(f.WatchdogHolds, clashLine(*x.Clash))
			}
			if !rw.triedSince(x.Invariant, 0, x.Since) {
				rw.try(x.Invariant, 0, now)
			}
		}
		if x.NeedsYou != "" {
			f.WatchdogHolds = append(f.WatchdogHolds, x.NeedsYou)
		}
	}
	rw.asked = asked
	return recheck, endStop, update
}

// slotStallLine is the held line for a "next to merge" slot (#5117) whose
// holder can't merge soon (no review counted, or tests failing: it isn't
// among pulls, the green and approved ones) while approved pull requests
// wait behind it (#5515). Mergepace skips that holder for the slot at its
// next turn (pickNext), so this names it for a person; "" when nothing is
// stalled. Saved and kept facts only.
func (s *Server) slotStallLine(repo string, pulls []watchdogPull) string {
	holder := s.nextToMergeSeen(repo)
	if holder <= 0 {
		return ""
	}
	waiting := false
	for _, p := range pulls {
		if p.pr == holder && p.ready {
			return ""
		}
		waiting = waiting || (p.ready && p.pr != holder)
	}
	if !waiting {
		return ""
	}
	waits := s.nextHolderWaits(repo, holder)
	if waits == "" {
		return ""
	}
	return fmt.Sprintf("#%d is next to merge but waits for %s, and approved pull requests wait behind it: Mergepace skips it and brings the approved ones up to date. #%d needs %s.", holder, waits, holder, waits)
}

// noFixerLine is the held line for a failing agent pull request nobody is
// coming to fix (invariant 6, #3952).
func noFixerLine(pr int) string {
	return fmt.Sprintf("#%d can't merge yet: its tests fail. %s", pr, whoseturn.NobodyOnIt)
}

// noteHealed saves that the watchdog fixed x by itself, for the Report
// (events.WatchdogHealed, stats only). once makes it one per condition (the
// time the condition began, or the start window) across restarts and
// server copies that share the log's keys.
func (s *Server) noteHealed(repo string, x watchdog.Finding, now time.Time, once int64) {
	s.Events.AddOnce(events.Event{Repo: repo, Kind: events.WatchdogHealed, PR: x.PR, Detail: string(x.Invariant), At: now},
		fmt.Sprintf("watchdog_healed|%s|%d|%d", x.Invariant, x.PR, once), now.Add(-watchdogTriedFor))
}

// clashLine is the held line naming the clash the last starts met.
func clashLine(c watchdog.Clash) string {
	return fmt.Sprintf("The last %d agents started found no task: %s waits for %s, held by %s.", watchdog.NoTaskStarts, c.Task, c.File, c.Holder)
}

// try notes inv's self-heal for pr at now, keeping at most watchdogTried of
// the last watchdogTriedFor.
func (r *repoWatch) try(inv watchdog.Invariant, pr int, now time.Time) {
	r.tried = slices.DeleteFunc(r.tried, func(t watchdog.Tried) bool { return now.Sub(t.At) > watchdogTriedFor })
	if len(r.tried) >= watchdogTried {
		r.tried = r.tried[len(r.tried)-watchdogTried+1:]
	}
	r.tried = append(r.tried, watchdog.Tried{Invariant: inv, PR: pr, At: now})
}

// triedSince reports whether inv's self-heal was tried for pr at or after
// since (any time when since is zero).
func (r *repoWatch) triedSince(inv watchdog.Invariant, pr int, since time.Time) bool {
	return slices.ContainsFunc(r.tried, func(t watchdog.Tried) bool {
		return t.Invariant == inv && t.PR == pr && !t.At.Before(since)
	})
}

// watchdogFacts builds the watchdog's facts for repo from the dispatcher's
// facts f, its agent pull requests pulls, the saved starts and the merge
// stop. Nothing is read from the code host. When the starts can't be read,
// no ready task is counted, so no builder is asked for (fail closed).
func (s *Server) watchdogFacts(ctx context.Context, repo string, f dispatch.RepoFacts, starts []launcher.Start, startsOK bool, pulls []watchdogPull, clash *watchdog.Skip, now time.Time) watchdog.Facts {
	var wf watchdog.Facts
	if startsOK {
		wf.ReadyTasks = max(f.FreeTasks, 0)
		if f.FreeTask {
			wf.ReadyTasks = max(wf.ReadyTasks, 1)
		}
		wf.AgentsWorking = max(f.ActiveAgents, 0)
		s.startFacts(repo, starts, now, &wf)
		if n := len(wf.Starts); n > 0 && clash != nil && len(wf.Starts[n-1].Skips) == 0 {
			// What the newest start met is what the queue shows now.
			wf.Starts[n-1].Skips = []watchdog.Skip{*clash}
		}
		if wf.ReadyTasks == 0 {
			// Starts that found no task matter only while a task waits:
			// with none, there was nothing to find.
			wf.Starts = nil
		}
		if since, empty := watchdog.EmptySince(wf.Starts); empty {
			why := emptyRunWhy(ctx, s.Usage, repo, since, now)
			wf.EmptyWhy, wf.EmptyNoPlace = emptyWhyWords(why), route.NoPlace(why)
		}
	}
	s.watchdogMem.mu.Lock()
	rw := s.watchdogMem.watch(repo)
	wf.Pulls = append(rw.notePulls(pulls, now), rw.noteFailing(f.CIFailing, now)...)
	wf.Tried = slices.Clone(rw.tried)
	s.watchdogMem.mu.Unlock()
	wf.MergeStop = s.staleStopFacts(ctx, repo)
	return wf
}

// watchdogStarts is repo's newest starts, newest first; ok is false when
// they can't be read (or this server keeps none).
func (s *Server) watchdogStarts(ctx context.Context, repo string) ([]launcher.Start, bool) {
	rd, ok := s.Launch.Store.(lastStartsReader)
	if !ok || s.Launch.Store == nil {
		return nil, false
	}
	starts, err := rd.LastRepoStarts(ctx, repo, watchdogStarts)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("watchdog: couldn't read the starts; no builder is asked for this run", "repo", repo, "err", err)
		}
		return nil, false
	}
	return starts, true
}

// emptyRunWhy is the reason next_task gave most often, since since, to
// starts for new work that found no task (the saved start_empty events),
// as its code; "" when none is saved or they can't be read.
func emptyRunWhy(ctx context.Context, usage any, repo string, since, now time.Time) string {
	c, _ := usage.(PreventedCounter)
	if c == nil {
		return ""
	}
	groups, err := c.PreventedCounts(ctx, repo, since, now.Add(time.Minute))
	if err != nil {
		return ""
	}
	return stats.EmptyStartsOf(groups).TopWhy
}

// startFacts fills wf's start facts from starts (newest first): the agents
// still running, the last start that got to run, the watchdog's last start
// and the finished builders for new work, oldest first, each with whether
// its run took a claim (the saved start, the claims held now or the recent
// events).
func (s *Server) startFacts(repo string, starts []launcher.Start, now time.Time, wf *watchdog.Facts) {
	var done []watchdog.Start
	claimed := s.claimedStarts(repo, now)
	for _, st := range starts {
		if wf.LastWatchdogStart.IsZero() && st.Rule == string(dispatch.RuleNewWork) && strings.Contains(st.Reason, dispatch.WatchdogMark) {
			wf.LastWatchdogStart = st.At
		}
		if st.Result == launcher.ResultFailed || st.Result == launcher.ResultLimited {
			continue // it never ran
		}
		if wf.LastStart.IsZero() {
			wf.LastStart, wf.LastStartReason = st.At, st.Rule
		}
		seen := st.CalledIn
		if at, ok := s.StartLastSeen(repo, st.ID); ok && at.After(seen) {
			seen = at
		}
		running := dispatch.StartRunning(dispatch.Start{At: st.At, CalledIn: !st.CalledIn.IsZero(), LastSeen: seen, Ended: !st.Ended.IsZero()}, now)
		if running {
			wf.AgentsWorking++
			continue
		}
		if st.Role != launcher.RoleBuilder || st.Rule != string(dispatch.RuleNewWork) {
			continue
		}
		w := watchdog.Start{At: st.At, FoundTask: st.ClaimGranted || claimed[strings.ToLower(st.ID)]}
		if st.HeldBy > 0 && strings.TrimSpace(st.HeldFile) != "" {
			w.Skips = []watchdog.Skip{{Task: cmp.Or(strings.TrimSpace(st.Task), "the next task"), File: st.HeldFile, Holder: fmt.Sprintf("#%d", st.HeldBy)}}
		}
		done = append(done, w)
	}
	slices.Reverse(done)
	wf.Starts = done
}

// claimedStarts is the start IDs (lower case) whose runs took a claim in
// repo: by the claims held now and the recent claim_granted events, both
// kept in memory.
func (s *Server) claimedStarts(repo string, now time.Time) map[string]bool {
	out := map[string]bool{}
	note := func(agent string) {
		if _, id, ok := launcher.StartIDFromAgent(strings.TrimSpace(agent)); ok {
			out[strings.ToLower(id)] = true
		}
	}
	if s.Router != nil {
		for _, l := range s.Router.Leases.Active(repo, now) {
			note(l.Agent)
		}
	}
	for _, e := range s.Events.Recent(repo, events.KeepPerRepo) {
		if e.Kind == events.ClaimGranted {
			note(e.Agent)
		}
	}
	return out
}

// queueClash is the clash a start meets now in queue: the claim or pull
// request holding the files the most tasks wait for only, its Paths entry
// that clashes, and the first such task in hand-out order; nil when no task
// waits only for files.
func queueClash(queue route.Queue) *watchdog.Skip {
	for _, fw := range queue.FileWaits {
		holder := strings.TrimSpace(fw.Holder)
		if holder == "" || strings.TrimSpace(fw.Entry) == "" {
			continue
		}
		num := holder[strings.LastIndexByte(holder, ' ')+1:]
		for _, q := range queue.Tasks {
			if q.Ref != "" && q.WaitsFor != "" && (q.WaitsFor == holder || strings.HasSuffix(q.WaitsFor, " "+num) || q.WaitsFor == num) {
				return &watchdog.Skip{Task: q.Ref, File: fw.Entry, Holder: holder}
			}
		}
	}
	return nil
}

// notePulls keeps, for each of pulls that is green and approved, since when
// its head has been, forgets the others, and returns them as the
// watchdog's pull requests.
func (r *repoWatch) notePulls(pulls []watchdogPull, now time.Time) []watchdog.Pull {
	var out []watchdog.Pull
	keep := map[int]bool{}
	for _, p := range pulls {
		if !p.ready || p.pr <= 0 || len(keep) >= watchdogPulls {
			continue
		}
		g, ok := r.green[p.pr]
		if !ok || g.head != p.head {
			g = greenSeen{head: p.head, since: now}
			r.green[p.pr] = g
		}
		keep[p.pr] = true
		out = append(out, watchdog.Pull{Number: p.pr, Head: p.head, Agent: true, CI: watchdog.CIPassed, Approved: true,
			GreenApprovedSince: g.since, MergeAnswer: p.answer})
	}
	for pr := range r.green {
		if !keep[pr] {
			delete(r.green, pr)
		}
	}
	return out
}

// noteFailing is the agent pull requests whose tests fail (the dispatcher's
// CIFailing: only agents' pull requests a builder could fix are in it) for
// invariant 6. A fixer is coming while an agent holds the task, and for
// watchdogFixerGrace after the run first saw the head fail, the time the
// dispatcher's own start needs (as Stuck now's failing item waits).
func (r *repoWatch) noteFailing(failing []dispatch.CIFailure, now time.Time) []watchdog.Pull {
	var out []watchdog.Pull
	keep := map[int]bool{}
	for _, c := range failing {
		if c.PR <= 0 || len(keep) >= watchdogPulls {
			continue
		}
		g, ok := r.failing[c.PR]
		if !ok || g.head != c.Head {
			g = greenSeen{head: c.Head, since: now}
			r.failing[c.PR] = g
		}
		keep[c.PR] = true
		out = append(out, watchdog.Pull{Number: c.PR, Head: c.Head, Agent: true, CI: watchdog.CIFailing,
			FailingSince: g.since, FixerComing: c.TaskHeld || now.Sub(g.since) < watchdogFixerGrace})
	}
	for pr := range r.failing {
		if !keep[pr] {
			delete(r.failing, pr)
		}
	}
	return out
}

// staleStopFacts is repo's stop after a bad merge for the watchdog: on only
// while it is saved as on and ends by itself once main is green for 30
// minutes ("until main is green"), with since when main has been green as
// the stop reads it. A stop a person ends, or settings that can't be read,
// give none (the watchdog never ends those).
func (s *Server) staleStopFacts(ctx context.Context, repo string) watchdog.MergeStop {
	policy, err := s.policyChecked(ctx, repo)
	if settingsStop(err) || policy.StopAfter() != mergerule.StopUntilGreen {
		return watchdog.MergeStop{}
	}
	if s.Settings != nil && !s.settingsReady() {
		return watchdog.MergeStop{}
	}
	saved := s.savedStop(repo)
	if !saved.On() {
		return watchdog.MergeStop{}
	}
	c := s.stopNow(repo, policy, saved, true)
	if c == nil {
		return watchdog.MergeStop{}
	}
	return watchdog.MergeStop{On: true, MainGreenSince: c.GreenSince}
}

// endStaleStop brings repo's stop after a bad merge up to date and saves
// it, as a merge decision does: with main green long enough it ends, and
// the pull requests it held are checked again.
func (s *Server) endStaleStop(ctx context.Context, repo string) {
	policy, err := s.policyChecked(ctx, repo)
	if settingsStop(err) {
		return
	}
	if stop, known := s.mergeStop(repo, policy); known && stop == nil {
		s.afterBrake(repo)
	}
}
