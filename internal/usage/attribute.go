package usage

// Runs from starts, visits and reports (docs/design/usage/README.md, "Not
// known is never zero", build step U7): which runs reported their usage,
// how much they used, why they ended and how their time went.

import (
	"sort"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
)

// Run limits, the stats design's ("Runs"): internal/stats uses the same
// numbers, so both count runs the same way (a test checks they agree).
const (
	// RunLimit is how long after a start its agent's calls count for the
	// run.
	RunLimit = 3 * time.Hour
	// VisitGap is the least gap between two calls that starts a new visit.
	VisitGap = 30 * time.Minute
	// CallInWithin is how soon a started run has to call Mergepace, or it
	// never checked in.
	CallInWithin = 10 * time.Minute
)

// Run statuses: how much of a run's usage is known. A run that is not
// known has no usage, never 0.
const (
	StatusReported = "reported"  // a final report came
	StatusPartial  = "partial"   // snapshots only
	StatusNotKnown = "not_known" // no report
)

// Run roles, as the stats design gives them.
const (
	RoleBuilder  = "builder"
	RoleReviewer = "reviewer"
)

// phaseTests is the pr_phase of a pull request waiting for its tests
// (stats.PhaseTests).
const phaseTests = "tests"

// Start is one launcher start, as stored. It holds no launcher types: the
// caller fills it.
type Start struct {
	ID   string // the start ID, e.g. s-7f3c01a9b2
	Repo string
	Role string // RoleBuilder or RoleReviewer; "" when not known
	// PR and Task are what the start was made for (0 and "" for none).
	PR   int
	Task string
	// Started is when it was made; CalledIn when its run first called
	// Mergepace with its start ID (zero: never); Ended when its run sent
	// its final report (zero: not known).
	Started, CalledIn, Ended time.Time
	// Fire is the launcher's answer: "sent", "pending", "limited" (429)
	// or "failed" (launcher.Result).
	Fire string
}

// StoredReport is a usage report as stored, with when it came and whether
// someone ignored it ("Ignore this report"; ignored reports count nowhere).
type StoredReport struct {
	Report
	ReceivedAt time.Time
	Ignored    bool
}

// Run is one agent run, with what is known of its usage. A run is a start
// (its agent's calls within RunLimit of it) or a visit (calls of an agent
// Mergepace didn't start, with no gap of VisitGap or more), as the stats
// design counts them.
type Run struct {
	Repo string
	// ID is the start ID for a start; for a visit, the agent's name (lower
	// case) and when the visit started, as "name@2026-11-14T09:00:00Z".
	ID string
	// Agent is the stable agent name; "" for a start that never called in.
	Agent string
	Role  string // RoleBuilder or RoleReviewer
	Start bool   // a launcher start, not a visit
	// Started is the start's time, or the visit's first call. Ended is the
	// run's last call, or when its final report came if that is later;
	// zero when neither is known.
	Started, Ended time.Time
	// Fire is the start's launcher answer ("" for a visit).
	Fire string
	// Silent: a start whose run didn't call in within CallInWithin.
	Silent bool
	// DidSomething: a builder took a task; a reviewer approved or asked a
	// merge question, or (a start made for one pull request) that pull
	// request got a review within RunLimit.
	DidSomething bool

	// Status is StatusReported, StatusPartial or StatusNotKnown. Only
	// reports with the run's start ID count (never matched by name or
	// time), so a visit is always not known.
	Status string
	// Reports counts the reports that counted: repeats (same report_id)
	// once, ignored ones not at all.
	Reports int
	// Tokens, Models, Cost, Steps and Source are the largest report's
	// (snapshots are totals so far, so the largest one, or the final, is
	// the run's usage). All empty when Status is StatusNotKnown.
	Tokens Tokens
	Models []ModelTokens
	Cost   *Cost
	Steps  *int64
	Source string

	// End is why the run ended: the report's end when one gave it,
	// otherwise inferred from facts (EndInferred), one of Ends. "" while
	// the run may still be going, or when nothing says (a start that never
	// called in).
	End         string
	EndInferred bool

	// Setup is from the start to its first call (0 for a visit, or a run
	// that never called in). Working is from each task taken to its pull
	// request (or to the claim's end, without one). Tests is the time the
	// run's pull requests waited for tests (pr_phase "tests") while the run
	// went on. All from events only.
	Setup, Working, Tests time.Duration
	// Tasks are the tasks the run took, PRs the pull requests it opened,
	// reviewed or asked about, each in order of first seen.
	Tasks []string
	PRs   []int
}

// Usage is the run's one usage number with w, and whether it is known: a
// run that is not known has no usage (never 0).
func (r Run) Usage(w Weights) (float64, bool) {
	if r.Status == StatusNotKnown || r.Status == "" {
		return 0, false
	}
	return Usage(Report{Tokens: r.Tokens}, w), true
}

// lower is s trimmed and in lower case.
func lower(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// RunCall says whether e is an agent's call to Mergepace that makes or
// extends a run, here and in the stats. Mergepace's own release of a
// silent start's claim isn't.
func RunCall(e events.Event) bool {
	switch e.Kind {
	case events.TaskAsked, events.CanMerge, events.ClaimGranted:
	case events.ClaimReleased:
		if strings.TrimSpace(e.Detail) == "start_silent" {
			return false
		}
	default:
		if !events.IsApproval(e.Kind) {
			return false
		}
	}
	return strings.TrimSpace(e.Agent) != ""
}

// tally is a run being built.
type tally struct {
	run      Run
	start    Start
	calls    []events.Event
	calledIn time.Time
}

func (t *tally) add(e events.Event) {
	if t.run.Agent == "" {
		t.run.Agent = agentname.Stable(e.Agent)
	}
	if t.calledIn.IsZero() || e.At.Before(t.calledIn) {
		t.calledIn = e.At
	}
	if e.At.After(t.run.Ended) {
		t.run.Ended = e.At
	}
	t.calls = append(t.calls, e)
}

type startKey struct{ repo, id string }

// Attribute makes the runs of the repositories in starts and evs as of now,
// with their usage from reports (design, "Not known is never zero"):
//   - runs and visits as the stats design counts them (stats.Runs): a start
//     is a run with every call whose agent name ends with its start ID
//     within RunLimit; other calls are visits per agent name, split by a
//     gap of VisitGap or more;
//   - a report counts for the start it names (same repository, ignoring
//     case); reports without a start ID, for a start not given, ignored or
//     received after now count for no run here; a repeated report_id
//     counts once;
//   - status reported with a final report, partial with snapshots only,
//     not_known without any; usage is the largest counted report's (by
//     DefaultWeights; a final wins a tie);
//   - the end reason is a report's end when one gave it; otherwise, once
//     the run is over, it is inferred (inferEnd);
//   - setup, working and tests come from events only.
//
// Events and starts after now are ignored. The result is sorted by
// repository (ignoring case), start time, then ID.
func Attribute(starts []Start, evs []events.Event, reports []StoredReport, now time.Time) []Run {
	list := make([]events.Event, 0, len(evs))
	for _, e := range evs {
		if !e.At.After(now) {
			list = append(list, e)
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].At.Before(list[j].At) })

	byStart := map[startKey]*tally{}
	var tallies []*tally
	for _, s := range starts {
		id := lower(s.ID)
		if id == "" || s.Started.After(now) {
			continue
		}
		k := startKey{lower(s.Repo), id}
		if _, dup := byStart[k]; dup {
			continue
		}
		t := &tally{run: Run{Repo: s.Repo, ID: s.ID, Role: s.Role, Start: true, Started: s.Started, Fire: s.Fire}, start: s}
		t.calledIn = s.CalledIn
		byStart[k] = t
		tallies = append(tallies, t)
	}
	tookTask, approved := map[string]bool{}, map[string]bool{}
	visits := map[string]*tally{}
	for _, e := range list {
		if !RunCall(e) {
			continue
		}
		stable := agentname.Stable(e.Agent)
		if e.Kind == events.ClaimGranted {
			tookTask[stable] = true
		} else if events.IsApproval(e.Kind) {
			approved[stable] = true
		}
		repo := lower(e.Repo)
		if _, id, ok := launcher.StartIDFromAgent(strings.TrimSpace(e.Agent)); ok {
			if t, known := byStart[startKey{repo, id}]; known {
				if !e.At.Before(t.run.Started) && !e.At.After(t.run.Started.Add(RunLimit)) {
					t.add(e)
				}
				continue
			}
		}
		name := lower(e.Agent)
		vk := repo + "\x00" + name
		t := visits[vk]
		if t == nil || e.At.Sub(t.run.Ended) >= VisitGap {
			t = &tally{run: Run{Repo: e.Repo, ID: name + "@" + e.At.UTC().Format(time.RFC3339), Started: e.At}}
			visits[vk] = t
			tallies = append(tallies, t)
		}
		t.add(e)
	}

	f := indexFacts(list)
	byReport := reportsByStart(reports, now)
	out := make([]Run, 0, len(tallies))
	for _, t := range tallies {
		r := t.run
		if r.Role != RoleBuilder && r.Role != RoleReviewer {
			r.Role = RoleBuilder
			if approved[r.Agent] && !tookTask[r.Agent] {
				r.Role = RoleReviewer
			}
		}
		if r.Start {
			if e := t.start.Ended; !e.IsZero() && !e.After(now) && e.After(r.Ended) && !e.After(r.Started.Add(RunLimit)) {
				r.Ended = e
			}
			if !t.calledIn.IsZero() && t.calledIn.After(r.Started) {
				r.Setup = t.calledIn.Sub(r.Started)
			}
			if !now.Before(r.Started.Add(CallInWithin)) {
				r.Silent = t.calledIn.IsZero() || t.calledIn.After(r.Started.Add(CallInWithin))
			}
		}
		c := f.callsOf(t, &r)
		if r.Role == RoleReviewer {
			r.DidSomething = c.approved || c.asked
			if pr := t.start.PR; r.Start && pr != 0 && !r.DidSomething {
				r.DidSomething = f.reviewed(r.Repo, pr, r.Started)
			}
		} else {
			r.DidSomething = len(c.claims) > 0
		}
		r.Working = c.working
		r.Tests = f.testsWait(r.Repo, r.PRs, r.Started, r.Ended)
		if r.Start {
			r.applyReports(byReport[startKey{lower(r.Repo), lower(r.ID)}])
		}
		if r.Status == "" {
			r.Status = StatusNotKnown
		}
		if r.End == "" && r.over(t.start, now) {
			r.End = inferEnd(r, c)
			r.EndInferred = r.End != ""
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if x, y := lower(a.Repo), lower(b.Repo); x != y {
			return x < y
		}
		if !a.Started.Equal(b.Started) {
			return a.Started.Before(b.Started)
		}
		return a.ID < b.ID
	})
	return out
}

// over says whether the run has ended as of now: its fire was refused, it
// sent a final report, its RunLimit passed, or (a visit) VisitGap passed
// since its last call.
func (r Run) over(s Start, now time.Time) bool {
	if !r.Start {
		return now.Sub(r.Ended) >= VisitGap
	}
	return fireRefused(r.Fire) || r.Status == StatusReported || !s.Ended.IsZero() || !now.Before(r.Started.Add(RunLimit))
}

func fireRefused(fire string) bool {
	return fire == string(launcher.ResultFailed) || fire == string(launcher.ResultLimited)
}

// Answer codes of next_task (task_asked) that say why a run had to stop.
var stopAnswers = map[string]string{
	"run_limit":    "run_limit",
	"plan_limit":   "plan_limit",
	"budget":       "budget",
	"usage_budget": "budget",
	"usage_pace":   "budget",
}

// inferEnd is why a run ended, from facts, when no report said (design,
// "Run end reason": report, else inferred):
//   - error: the launcher refused the start (failed or 429), or the run's
//     only claims ran out without being given back or done;
//   - run_limit, plan_limit or budget: the run's last next_task answer
//     said so;
//   - done: a builder whose claims it gave back or that ended done; a
//     reviewer that approved or asked a merge question;
//   - no_work: the run called Mergepace but took nothing;
//   - "" (not known): a start that never called in.
func inferEnd(r Run, c runCalls) string {
	switch {
	case fireRefused(r.Fire):
		return "error"
	case stopAnswers[c.lastAnswer] != "":
		return stopAnswers[c.lastAnswer]
	case r.DidSomething && r.Role == RoleBuilder && c.ended > 0 && c.ended == c.expired:
		return "error"
	case r.DidSomething:
		return "done"
	case r.Agent != "":
		return "no_work"
	}
	return ""
}

// applyReports sets r's status and usage from its start's reports (already
// without repeats, ignored ones and those after now).
func (r *Run) applyReports(list []StoredReport) {
	if len(list) == 0 {
		return
	}
	r.Status = StatusPartial
	var best *StoredReport
	var bestUse float64
	var endAt time.Time
	w := DefaultWeights()
	for i := range list {
		p := &list[i]
		final := p.Kind == "final"
		if final {
			r.Status = StatusReported
		}
		if p.End != "" && !p.ReceivedAt.Before(endAt) {
			r.End, endAt = p.End, p.ReceivedAt
		}
		u := Usage(p.Report, w)
		if best == nil || u > bestUse || u == bestUse && (final && best.Kind != "final" || final == (best.Kind == "final") && p.ReceivedAt.After(best.ReceivedAt)) {
			best, bestUse = p, u
		}
	}
	r.Reports = len(list)
	r.Tokens, r.Models, r.Cost, r.Steps, r.Source = best.Tokens, best.Models, best.Cost, best.Steps, best.Source
}

// reportsByStart groups the reports that count by repository and start ID:
// not ignored, received by now, with a start ID; a repeated report_id
// (ignoring case, in its repository) counts once, the first received.
func reportsByStart(reports []StoredReport, now time.Time) map[startKey][]StoredReport {
	list := make([]StoredReport, 0, len(reports))
	for _, p := range reports {
		if !p.Ignored && lower(p.StartID) != "" && !p.ReceivedAt.After(now) {
			list = append(list, p)
		}
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].ReceivedAt.Before(list[j].ReceivedAt) })
	seen := map[[2]string]bool{}
	out := map[startKey][]StoredReport{}
	for _, p := range list {
		id := [2]string{lower(p.Repo), lower(p.ReportID)}
		if seen[id] {
			continue
		}
		seen[id] = true
		k := startKey{lower(p.Repo), lower(p.StartID)}
		out[k] = append(out[k], p)
	}
	return out
}

// pullKey is a pull request in a repository (lower case).
type pullKey struct {
	repo string
	pr   int
}

// facts are the events Attribute reads besides the runs' own calls.
type facts struct {
	// byTask: each task's claim, pull request and phase events, in order.
	byTask map[[2]string][]events.Event
	// reviews: code host reviews by pull request.
	reviews map[pullKey][]time.Time
	// phases: each pull request's pr_phase events, and its end (merged or
	// closed) events, in order.
	phases map[pullKey][]events.Event
}

func indexFacts(list []events.Event) facts {
	f := facts{byTask: map[[2]string][]events.Event{}, reviews: map[pullKey][]time.Time{}, phases: map[pullKey][]events.Event{}}
	for _, e := range list {
		k := pullKey{lower(e.Repo), e.PR}
		switch e.Kind {
		case events.ClaimGranted, events.ClaimReleased, events.ClaimExpired, events.ClaimDone, events.PROpened:
			if t := lower(e.Task); t != "" {
				tk := [2]string{lower(e.Repo), t}
				f.byTask[tk] = append(f.byTask[tk], e)
			}
		case events.Review:
			if e.PR != 0 {
				f.reviews[k] = append(f.reviews[k], e.At)
			}
		}
		switch e.Kind {
		case events.PRPhase, events.PRMerged, events.PRClosed, events.PRReopened:
			if e.PR != 0 {
				f.phases[k] = append(f.phases[k], e)
			}
		}
	}
	return f
}

// reviewed says whether pull request pr got a code host review within
// RunLimit from from.
func (f facts) reviewed(repo string, pr int, from time.Time) bool {
	for _, at := range f.reviews[pullKey{lower(repo), pr}] {
		if !at.Before(from) && !at.After(from.Add(RunLimit)) {
			return true
		}
	}
	return false
}

// runCalls is what a run's own calls say.
type runCalls struct {
	claims          []events.Event // its claim_granted events
	approved, asked bool
	lastAnswer      string // the code of its last task_asked answer
	// ended counts its claims that ended, expired those that ran out.
	ended, expired int
	working        time.Duration
}

// callsOf reads t's calls, sets r's Tasks and PRs, and works out how long
// each task took to its pull request.
func (f facts) callsOf(t *tally, r *Run) runCalls {
	var c runCalls
	seenTask, seenPR := map[string]bool{}, map[int]bool{}
	addPR := func(pr int) {
		if pr != 0 && !seenPR[pr] {
			seenPR[pr] = true
			r.PRs = append(r.PRs, pr)
		}
	}
	if t.start.PR != 0 && r.Role == RoleReviewer {
		addPR(t.start.PR)
	}
	for _, e := range t.calls {
		switch e.Kind {
		case events.ClaimGranted:
			c.claims = append(c.claims, e)
			if task := strings.TrimSpace(e.Task); task != "" && !seenTask[lower(task)] {
				seenTask[lower(task)] = true
				r.Tasks = append(r.Tasks, task)
			}
		case events.CanMerge:
			c.asked = true
			addPR(e.PR)
		case events.TaskAsked:
			c.lastAnswer, _, _ = strings.Cut(strings.TrimSpace(e.Detail), " ")
		default:
			if events.IsApproval(e.Kind) {
				c.approved = true
				addPR(e.PR)
			}
		}
	}
	for _, g := range c.claims {
		task := lower(g.Task)
		if task == "" {
			continue
		}
		var to time.Time
		var endKind string
		var pr int
		for _, e := range f.byTask[[2]string{lower(g.Repo), task}] {
			if !e.At.After(g.At) {
				continue
			}
			if e.Kind == events.PROpened {
				if pr == 0 {
					pr = e.PR
					if to.IsZero() {
						to = e.At
					}
				}
				continue
			}
			if e.Kind == events.ClaimGranted {
				break // taken again: this claim ended without an event
			}
			endKind = e.Kind
			if to.IsZero() {
				to = e.At
			}
			break
		}
		addPR(pr)
		if endKind != "" {
			c.ended++
			if endKind == events.ClaimExpired && pr == 0 {
				c.expired++
			}
		}
		if to.IsZero() {
			to = r.Ended
		}
		if to.After(g.At) {
			c.working += to.Sub(g.At)
		}
	}
	return c
}

// testsWait is how long prs waited for tests (pr_phase "tests") between
// from and to: each phase lasts until the pull request's next pr_phase,
// merge or close.
func (f facts) testsWait(repo string, prs []int, from, to time.Time) time.Duration {
	var d time.Duration
	for _, pr := range prs {
		list := f.phases[pullKey{lower(repo), pr}]
		for i, e := range list {
			if e.Kind != events.PRPhase {
				continue
			}
			if phase, _, _ := strings.Cut(strings.TrimSpace(e.Detail), " "); phase != phaseTests {
				continue
			}
			end := to
			if i+1 < len(list) && list[i+1].At.Before(end) {
				end = list[i+1].At
			}
			start := e.At
			if start.Before(from) {
				start = from
			}
			if end.After(start) {
				d += end.Sub(start)
			}
		}
	}
	return d
}
