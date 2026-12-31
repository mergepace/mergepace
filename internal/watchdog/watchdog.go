// Package watchdog holds the no-stall rules: the checks that notice when a
// repository's team has stopped moving without saying why, and the
// self-heal to try for each (#3938).
//
// Check decides from facts only. It is given what Mergepace already knows
// about one repository (Facts) and the time; it reads no code host, CI or
// database, calls no AI and has no clock of its own, so the same facts and
// time always give the same findings. Acting on a finding (starting a
// builder, checking a merge again, ending a merge stop, naming a clash,
// adding a stuck item) is the caller's job.
//
// Each invariant protects one way a team stalls silently:
//
//  1. Idle team (IdleTeam): ready tasks wait, no agent works and nothing
//     started for IdleAfter. It protects against a dispatcher that holds
//     every start back (for example with its per-head try counts used up)
//     while work waits. Self-heal: start one builder outside the per-head
//     try counts, at most one per repository per WatchdogStartEvery.
//  2. Unnamed hold (UnnamedHold): the last dispatcher run started nothing
//     while work waited and named no reason. It protects the promise that
//     every "no start" says why. Self-heal: log it; Needs you at once.
//  3. Approved, not merged (ApprovedNotMerged): a pull request's head is
//     green and approved and hasn't merged for MergeAfter. It protects
//     against a missed merge event. Self-heal: check the merge again for
//     that head.
//  4. Stale merge stop (MergeStopStale): merging is stopped while main has
//     passed for MergeStopAfter. It protects against a stop that outlives
//     its cause. Self-heal: end the stop.
//  5. Starts found nothing (StartsFoundNothing): the last NoTaskStarts
//     starts in a row found no task. It protects against starts spent on
//     work another agent holds. Self-heal: name the clash (task, file,
//     holder) in held.
//  6. Failing, no fixer (FailingNoFixer): tests fail on an agent's pull
//     request and no fixer is coming. It protects against a red pull
//     request nobody will touch. Self-heal: a stuck item.
//
// A finding whose self-heal was already tried for the same condition
// (Facts.Tried, Facts.LastWatchdogStart) carries a NeedsYou line: the
// self-heal didn't help, so a person is asked.
//
// Bounded: at most one finding per invariant per thing (the repository or
// a pull request), and at most MaxFindings per call.
package watchdog

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/wording"
)

// Invariant names one no-stall rule.
type Invariant string

// The six invariants, in the order Check reports them.
const (
	IdleTeam           Invariant = "idle_team"
	UnnamedHold        Invariant = "unnamed_hold"
	ApprovedNotMerged  Invariant = "approved_not_merged"
	MergeStopStale     Invariant = "merge_stop_stale"
	StartsFoundNothing Invariant = "starts_found_nothing"
	FailingNoFixer     Invariant = "failing_no_fixer"
)

// Heal is the self-heal a finding asks the caller to try.
type Heal string

const (
	// HealNone: nothing to try now (the self-heal was tried and its limit
	// isn't over yet); the finding's NeedsYou line says what to show.
	HealNone Heal = ""
	// HealStartBuilder: start one builder outside the per-head try counts,
	// and record that the watchdog started it (Facts.LastWatchdogStart).
	HealStartBuilder Heal = "start_builder"
	// HealLog: log the finding as a bug.
	HealLog Heal = "log"
	// HealRecheckMerge: run the merge check again for Finding.Head.
	HealRecheckMerge Heal = "recheck_merge"
	// HealEndMergeStop: end the merge stop.
	HealEndMergeStop Heal = "end_merge_stop"
	// HealNameClash: name Finding.Clash in held.
	HealNameClash Heal = "name_clash"
	// HealStuckItem: add a stuck item for Finding.PR.
	HealStuckItem Heal = "stuck_item"
)

// Time limits and bounds.
const (
	// IdleAfter: how long ready tasks may wait with no agent working and
	// no start before the team counts as idle.
	IdleAfter = 10 * time.Minute
	// WatchdogStartEvery: the watchdog asks for at most one builder start
	// per repository in this long.
	WatchdogStartEvery = 30 * time.Minute
	// MergeAfter: how long a green, approved head may wait unmerged.
	MergeAfter = 20 * time.Minute
	// MergeStopAfter: how long main may be green with merging stopped.
	MergeStopAfter = 30 * time.Minute
	// NoTaskStarts: this many starts in a row that found no task make a
	// finding.
	NoTaskStarts = 3
	// MaxFindings: Check returns at most this many findings.
	MaxFindings = 50
)

// UnnamedHoldLine is the Needs-you line for an unnamed hold, word for word
// from #3938.
const UnnamedHoldLine = "Mergepace couldn't say why no agent started"

// Facts is what Mergepace already knows about one repository. The zero
// value of a time means not known (or never); a fact that isn't known
// never makes Check act (it fails closed: no start, no merge stop ended).
type Facts struct {
	// ReadyTasks: tasks ready to hand out.
	ReadyTasks int
	// AgentsWorking: agents working in the repository now (holding a
	// claim or running).
	AgentsWorking int
	// LastStart is when the last agent was started for the repository,
	// for any reason, and LastStartReason why (the start rule).
	LastStart       time.Time
	LastStartReason string
	// LastWatchdogStart is when the watchdog last asked for a builder
	// start for this repository (its HealStartBuilder).
	LastWatchdogStart time.Time
	// Starts are the recent starts, oldest first.
	Starts []Start
	// EmptyWhy is what the last starts in a row that found no task were
	// answered most (EmptySince), in plain words; "" when not known.
	// EmptyNoPlace: they were only told to wait for a free place, which
	// ends by itself.
	EmptyWhy     string
	EmptyNoPlace bool
	// LastRun is the last dispatcher run.
	LastRun Run
	// Pulls are the open pull requests.
	Pulls []Pull
	// MergeStop is the merge stop's state.
	MergeStop MergeStop
	// Tried are the self-heals already tried, so a finding still there
	// after its self-heal carries a NeedsYou line.
	Tried []Tried
}

// Start is one agent start.
type Start struct {
	At time.Time
	// FoundTask: the started agent got a task (or the pull request it was
	// started for).
	FoundTask bool
	// Skips are why next_task passed over tasks for it, when it found
	// none.
	Skips []Skip
}

// Skip is one task next_task passed over: its files are held (File, by
// Holder) or it waits for another task.
type Skip struct {
	Task   string
	File   string
	Holder string
}

// Run is one dispatcher run.
type Run struct {
	At time.Time
	// Waiting: work the run found that wanted an agent (ready tasks, pull
	// requests to review or fix).
	Waiting int
	// Started: agents the run started.
	Started int
	// Held: why work was held back (the run's held reasons).
	Held []Hold
}

// Hold is one held reason of a dispatcher run.
type Hold struct {
	Code string
	Why  string
}

// Named reports whether the hold says why: a code or a reason in words.
func (h Hold) Named() bool {
	return strings.TrimSpace(h.Code) != "" || strings.TrimSpace(h.Why) != ""
}

// CI states of a pull request's head. Anything else (empty included) is
// not known.
const (
	CIPassed  = "passed"
	CIFailing = "failing"
)

// Pull is one open pull request.
type Pull struct {
	Number int
	Head   string
	// Agent: an agent opened it.
	Agent bool
	// CI is its head's CI state (CIPassed, CIFailing, else not known).
	CI string
	// Approved: its head has the approvals the merge rules ask for.
	Approved bool
	// GreenApprovedSince: since when its head has been both green and
	// approved (zero: not known).
	GreenApprovedSince time.Time
	// MergeAnswer: the last merge check's answer for its head, in words.
	MergeAnswer string
	// FailingSince: since when tests have failed on its head (zero: not
	// known).
	FailingSince time.Time
	// FixerComing: an agent holds its task, runs for it, or a start for
	// it is on its way.
	FixerComing bool
}

// MergeStop is whether merging is stopped and since when main has been
// green.
type MergeStop struct {
	On bool
	// MainGreenSince: since when main's CI has passed (zero: main isn't
	// green, or not known).
	MainGreenSince time.Time
}

// Tried is one self-heal already tried.
type Tried struct {
	Invariant Invariant
	// PR is the pull request it was for (0: the repository).
	PR int
	At time.Time
}

// Clash is a task whose files another agent holds.
type Clash struct {
	Task   string
	File   string
	Holder string
}

// Finding is one broken invariant.
type Finding struct {
	Invariant Invariant
	// PR is the pull request it is about (0: the repository), Head its
	// head when that matters.
	PR   int
	Head string
	// Since is when the condition began, when known.
	Since time.Time
	// Heal is the self-heal to try now.
	Heal Heal
	// Clash is what HealNameClash names (nil otherwise).
	Clash *Clash
	// Why says in plain words what is wrong.
	Why string
	// NeedsYou is the Needs-you line to show: set when the self-heal was
	// already tried for this condition and the finding is still there
	// (and at once for an unnamed hold).
	NeedsYou string
}

// Check returns the invariants f breaks at now, in invariant order and,
// within one, by pull request number.
func Check(f Facts, now time.Time) []Finding {
	var out []Finding
	add := func(x Finding) bool {
		if len(out) >= MaxFindings {
			return false
		}
		out = append(out, x)
		return true
	}
	if x, ok := idleTeam(f, now); ok {
		add(x)
	}
	if x, ok := unnamedHold(f); ok {
		add(x)
	}
	pulls := uniquePulls(f.Pulls)
	for _, p := range pulls {
		if x, ok := approvedNotMerged(f, p, now); ok && !add(x) {
			return out
		}
	}
	if x, ok := mergeStopStale(f, now); ok {
		add(x)
	}
	if x, ok := startsFoundNothing(f); ok {
		add(x)
	}
	for _, p := range pulls {
		if x, ok := failingNoFixer(f, p); ok && !add(x) {
			return out
		}
	}
	return out
}

// uniquePulls is pulls by number, one per number (the first given), with
// no number below 1.
func uniquePulls(pulls []Pull) []Pull {
	seen := make(map[int]bool, len(pulls))
	out := make([]Pull, 0, len(pulls))
	for _, p := range pulls {
		if p.Number < 1 || seen[p.Number] {
			continue
		}
		seen[p.Number] = true
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b Pull) int { return a.Number - b.Number })
	return out
}

// tried reports whether inv's self-heal was tried for pr at or after since
// (any time when since is zero).
func tried(f Facts, inv Invariant, pr int, since time.Time) bool {
	for _, t := range f.Tried {
		if t.Invariant == inv && t.PR == pr && !t.At.IsZero() && !t.At.Before(since) {
			return true
		}
	}
	return false
}

func idleTeam(f Facts, now time.Time) (Finding, bool) {
	if f.ReadyTasks < 1 || f.AgentsWorking > 0 {
		return Finding{}, false
	}
	// A start in the last IdleAfter (or one in the future: a clock that
	// moved) means the team isn't idle yet.
	if !f.LastStart.IsZero() && now.Sub(f.LastStart) < IdleAfter {
		return Finding{}, false
	}
	x := Finding{
		Invariant: IdleTeam,
		Since:     f.LastStart,
		Why:       fmt.Sprintf("%s ready and no agent working, %s", wording.Count(f.ReadyTasks, "task", "tasks"), sinceStart(f, now)),
	}
	w := f.LastWatchdogStart
	recent := !w.IsZero() && now.Sub(w) < WatchdogStartEvery
	if !recent {
		x.Heal = HealStartBuilder
	}
	// The watchdog's own start was the last one and the team is still
	// idle: the self-heal didn't help.
	if !w.IsZero() && !w.Before(f.LastStart) {
		x.NeedsYou = fmt.Sprintf("%s ready and no agent working: Mergepace started a builder at %s and none is working. Open Agents › Connections and press Test.",
			wording.Count(f.ReadyTasks, "task", "tasks"), w.UTC().Format("15:04 UTC"))
	}
	return x, true
}

func sinceStart(f Facts, now time.Time) string {
	if f.LastStart.IsZero() {
		return "and no agent started yet"
	}
	s := "no start for " + now.Sub(f.LastStart).Truncate(time.Minute).String()
	if r := strings.TrimSpace(f.LastStartReason); r != "" {
		s += " (last: " + r + ")"
	}
	return s
}

func unnamedHold(f Facts) (Finding, bool) {
	r := f.LastRun
	if r.At.IsZero() || r.Started > 0 || r.Waiting < 1 {
		return Finding{}, false
	}
	if slices.ContainsFunc(r.Held, Hold.Named) {
		return Finding{}, false
	}
	return Finding{
		Invariant: UnnamedHold,
		Since:     r.At,
		Heal:      HealLog,
		Why:       fmt.Sprintf("a dispatcher run started nothing for %s waiting and named no reason", wording.Count(r.Waiting, "thing", "things")),
		NeedsYou:  UnnamedHoldLine,
	}, true
}

func approvedNotMerged(f Facts, p Pull, now time.Time) (Finding, bool) {
	since := p.GreenApprovedSince
	if p.CI != CIPassed || !p.Approved || since.IsZero() || now.Sub(since) < MergeAfter {
		return Finding{}, false
	}
	x := Finding{
		Invariant: ApprovedNotMerged,
		PR:        p.Number,
		Head:      p.Head,
		Since:     since,
		Heal:      HealRecheckMerge,
		Why:       fmt.Sprintf("pull request #%d is green and approved and not merged for %s", p.Number, now.Sub(since).Truncate(time.Minute)),
	}
	if tried(f, ApprovedNotMerged, p.Number, since) {
		answer := strings.TrimSpace(p.MergeAnswer)
		if answer == "" {
			answer = "Mergepace has no merge answer for it"
		}
		x.NeedsYou = fmt.Sprintf("Pull request #%d is green and approved but didn't merge: %s", p.Number, answer)
	}
	return x, true
}

func mergeStopStale(f Facts, now time.Time) (Finding, bool) {
	s := f.MergeStop
	if !s.On || s.MainGreenSince.IsZero() || now.Sub(s.MainGreenSince) < MergeStopAfter {
		return Finding{}, false
	}
	x := Finding{
		Invariant: MergeStopStale,
		Since:     s.MainGreenSince,
		Heal:      HealEndMergeStop,
		Why:       fmt.Sprintf("merging is stopped while main has passed for %s", now.Sub(s.MainGreenSince).Truncate(time.Minute)),
	}
	if tried(f, MergeStopStale, 0, s.MainGreenSince) {
		x.NeedsYou = "Merging is still stopped though main's tests pass. Check the merge stop on the repository page."
	}
	return x, true
}

// EmptySince is when the last NoTaskStarts starts began, when none of them
// found a task (ok).
func EmptySince(starts []Start) (since time.Time, ok bool) {
	if len(starts) < NoTaskStarts {
		return time.Time{}, false
	}
	last := starts[len(starts)-NoTaskStarts:]
	for _, s := range last {
		if s.FoundTask {
			return time.Time{}, false
		}
	}
	return last[0].At, true
}

func startsFoundNothing(f Facts) (Finding, bool) {
	since, ok := EmptySince(f.Starts)
	if !ok {
		return Finding{}, false
	}
	last := f.Starts[len(f.Starts)-NoTaskStarts:]
	x := Finding{
		Invariant: StartsFoundNothing,
		Since:     since,
		Why:       fmt.Sprintf("the last %d starts found no task", NoTaskStarts),
	}
	// The clash the newest start met, else an older one's.
	for i := len(last) - 1; i >= 0 && x.Clash == nil; i-- {
		for _, k := range last[i].Skips {
			if strings.TrimSpace(k.Task) != "" && strings.TrimSpace(k.File) != "" && strings.TrimSpace(k.Holder) != "" {
				x.Clash = &Clash{Task: k.Task, File: k.File, Holder: k.Holder}
				break
			}
		}
	}
	if x.Clash == nil && f.EmptyNoPlace {
		return Finding{}, false // nothing to fix: they start once a place is free
	}
	if x.Clash == nil && f.EmptyWhy != "" {
		x.NeedsYou = fmt.Sprintf("The last %d agents started found no task: %s", NoTaskStarts, f.EmptyWhy)
		return x, true
	}
	if x.Clash == nil {
		x.NeedsYou = fmt.Sprintf("The last %d agents started found no task and Mergepace couldn't say why", NoTaskStarts)
		return x, true
	}
	x.Heal = HealNameClash
	if tried(f, StartsFoundNothing, 0, since) {
		x.NeedsYou = fmt.Sprintf("The last %d agents started found no task: %s waits for %s, held by %s", NoTaskStarts, x.Clash.Task, x.Clash.File, x.Clash.Holder)
	}
	return x, true
}

func failingNoFixer(f Facts, p Pull) (Finding, bool) {
	if !p.Agent || p.CI != CIFailing || p.FixerComing {
		return Finding{}, false
	}
	x := Finding{
		Invariant: FailingNoFixer,
		PR:        p.Number,
		Head:      p.Head,
		Since:     p.FailingSince,
		Heal:      HealStuckItem,
		Why:       fmt.Sprintf("tests fail on pull request #%d and no agent is coming to fix them", p.Number),
	}
	if tried(f, FailingNoFixer, p.Number, p.FailingSince) {
		x.NeedsYou = fmt.Sprintf("Tests fail on pull request #%d and no agent is coming to fix them", p.Number)
	}
	return x, true
}
