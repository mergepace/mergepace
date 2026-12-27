package stats

// Agent runs and visits, and the runs that did nothing. Design:
// docs/design/stats/README.md ("Wasted work", "Runs", "Per agent").

import (
	"sort"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
)

// Run limits (design, "Runs" and "Wasted work").
const (
	// RunLimit is how long after a start its agent's calls count for the
	// run (the builder loop's limit).
	RunLimit = 3 * time.Hour
	// VisitGap is the least gap between two calls that starts a new visit.
	VisitGap = 30 * time.Minute
	// CallInWithin is how soon a started run has to call Mergepace, or it
	// never checked in (runs_silent).
	CallInWithin = 10 * time.Minute
)

// Run roles.
const (
	RoleBuilder  = "builder"
	RoleReviewer = "reviewer"
)

// StartInfo is one launcher start, as the worker reads it from the stored
// starts. It holds no launcher types: the caller fills it.
type StartInfo struct {
	ID   string // the start ID, e.g. s-7f3c01a9b2
	Repo string
	Role string // RoleBuilder or RoleReviewer; "" when not known
	// PR is the pull request the start was made for (a review start), 0
	// for none; Task the task, "" for none.
	PR      int
	Task    string
	Started time.Time
	// CalledIn is when the run first called Mergepace with its start ID;
	// zero when it never did.
	CalledIn time.Time
}

// Run is one agent run: a launcher start with its agent's calls in the
// RunLimit after it, or a visit (calls of an agent Mergepace didn't start,
// with no gap of VisitGap or more). It is a stats_runs row.
type Run struct {
	Repo string
	// ID is the start ID for a start; for a visit, the agent's name (lower
	// case) and when the visit started, as "name@2026-11-14T09:00:00Z".
	ID string
	// Agent is the stable agent name (agentname.Stable); "" for a start
	// whose run never called in.
	Agent string
	Role  string // RoleBuilder or RoleReviewer
	// Start is true for a launcher start, false for a visit.
	Start bool
	// Started is the start's time, or the visit's first call. Ended is the
	// run's last call; zero when it made none.
	Started, Ended time.Time
	// Silent is a start with no call-in within CallInWithin (runs_silent).
	Silent bool
	// DidSomething: a builder took a task; a reviewer approved or asked a
	// merge question through Mergepace, or, for a start made for one pull
	// request, that pull request got a review on the code host within the
	// RunLimit.
	DidSomething bool
	// Answers counts the task_asked answers the run got, by code
	// ("assigned", "no_free_task" …).
	Answers map[string]int
}

// Idle says whether r called Mergepace but did nothing (runs_idle). A
// silent start isn't idle: it is counted as silent.
func (r Run) Idle() bool { return !r.Silent && !r.DidSomething }

// RunCounts are the runs numbers of a day, for the whole repository (Day)
// or one agent (AgentRunDay), counted on the day each run started.
type RunCounts struct {
	// Runs counts runs and visits; RunsIdle those that called Mergepace but
	// did nothing; RunsSilent the starts that never checked in.
	Runs, RunsIdle, RunsSilent int
	// ReviewerRuns counts reviewer runs; ReviewerGapSeconds sums the time
	// from the previous reviewer run's start to each one's (only when a
	// previous one is known), so the usual gap is it over the gaps counted.
	ReviewerRuns       int
	ReviewerGapSeconds float64
}

// AgentRunDay is one agent's runs numbers in one repository for one UTC
// day: the runs columns of its stats_daily row (agent set).
type AgentRunDay struct {
	Repo  string
	Agent string    // the stable agent name
	Date  time.Time // 00:00 UTC
	RunCounts
}

// runCall says whether e is an agent's call to Mergepace that makes or
// extends a run. Mergepace's own release of a silent start's claim isn't.
func runCall(e Event) bool {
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

// runTally is a run being built.
type runTally struct {
	run                      Run
	claimed, approved, asked bool
	calledIn                 time.Time
}

func (t *runTally) add(e Event) {
	if t.run.Agent == "" {
		t.run.Agent = agentname.Stable(e.Agent)
	}
	if t.calledIn.IsZero() || e.At.Before(t.calledIn) {
		t.calledIn = e.At
	}
	if e.At.After(t.run.Ended) {
		t.run.Ended = e.At
	}
	switch e.Kind {
	case events.ClaimGranted:
		t.claimed = true
	case events.CanMerge:
		t.asked = true
	case events.TaskAsked:
		if code, _, _ := strings.Cut(strings.TrimSpace(e.Detail), " "); code != "" {
			if t.run.Answers == nil {
				t.run.Answers = map[string]int{}
			}
			t.run.Answers[code]++
		}
	default:
		if events.IsApproval(e.Kind) {
			t.approved = true
		}
	}
}

// startKey is a start ID in a repository, both lower case.
type startKey struct{ repo, id string }

// Runs makes the runs of the repositories in evs as of now, from the
// launcher starts and the agents' calls (design, "Runs"):
//   - a start is a run with every call whose agent name ends with its start
//     ID within RunLimit of the start; later calls aren't counted anywhere;
//   - any other calls (task_asked, can_merge, approved, kind_approved,
//     claim_granted, claim_released) are visits per agent name, split by a gap of
//     VisitGap or more; a call whose agent name carries a start ID that
//     isn't loaded counts nowhere;
//   - a builder did something when it took a task; a reviewer when it
//     approved or asked can_merge, or, for a start made for one pull
//     request, a review of it on the code host came within RunLimit (code
//     host reviews never count for a visit);
//   - the role is the start's; otherwise reviewer when the agent approved
//     through Mergepace and never took a task, else builder;
//   - a start is silent when no call-in came within CallInWithin (the
//     start's CalledIn, or its first call); a start younger than that isn't
//     silent yet.
//
// Events and starts after now are ignored. Repositories are compared
// ignoring case. The result is sorted by repository, start time, then ID.
func Runs(starts []StartInfo, evs []Event, now time.Time) []Run {
	list := sortedUpTo(evs, now)
	byStart := map[startKey]*runTally{}
	var tallies []*runTally
	for _, s := range starts {
		id := strings.ToLower(strings.TrimSpace(s.ID))
		if id == "" || s.Started.After(now) {
			continue
		}
		k := startKey{strings.ToLower(strings.TrimSpace(s.Repo)), id}
		if _, dup := byStart[k]; dup {
			continue
		}
		t := &runTally{run: Run{Repo: s.Repo, ID: s.ID, Role: s.Role, Start: true, Started: s.Started}}
		t.calledIn = s.CalledIn
		byStart[k] = t
		tallies = append(tallies, t)
	}
	// What each agent did through Mergepace, for the role of a run whose
	// start gave none.
	tookTask, approved := map[string]bool{}, map[string]bool{}
	visits := map[string]*runTally{} // repo + lower-case name → its current visit
	for _, e := range list {
		if !runCall(e) {
			continue
		}
		repo := strings.ToLower(strings.TrimSpace(e.Repo))
		var owner *runTally
		if _, id, ok := launcher.StartIDFromAgent(strings.TrimSpace(e.Agent)); ok {
			owner = byStart[startKey{repo, id}]
			if owner == nil {
				// A start that isn't loaded (older than the window): not a
				// run here, and not a visit either.
				continue
			}
		}
		stable := agentname.Stable(e.Agent)
		if e.Kind == events.ClaimGranted {
			tookTask[stable] = true
		} else if events.IsApproval(e.Kind) {
			approved[stable] = true
		}
		if owner != nil {
			if !e.At.Before(owner.run.Started) && !e.At.After(owner.run.Started.Add(RunLimit)) {
				owner.add(e)
			}
			continue
		}
		name := strings.ToLower(strings.TrimSpace(e.Agent))
		vk := repo + "\x00" + name
		t := visits[vk]
		if t == nil || e.At.Sub(t.run.Ended) >= VisitGap {
			t = &runTally{run: Run{Repo: e.Repo, ID: name + "@" + e.At.UTC().Format(time.RFC3339), Started: e.At}}
			visits[vk] = t
			tallies = append(tallies, t)
		}
		t.add(e)
	}
	// Code host reviews, by pull request, for the starts made for one.
	reviews := map[pullKey][]time.Time{}
	for _, e := range list {
		if e.Kind == Review && e.PR != 0 {
			k := pullKey{strings.ToLower(strings.TrimSpace(e.Repo)), e.PR}
			reviews[k] = append(reviews[k], e.At)
		}
	}
	reviewed := func(repo string, pr int, from time.Time) bool {
		for _, at := range reviews[pullKey{strings.ToLower(strings.TrimSpace(repo)), pr}] {
			if !at.Before(from) && !at.After(from.Add(RunLimit)) {
				return true
			}
		}
		return false
	}
	prOf := map[startKey]int{}
	for _, s := range starts {
		if s.PR != 0 {
			prOf[startKey{strings.ToLower(strings.TrimSpace(s.Repo)), strings.ToLower(strings.TrimSpace(s.ID))}] = s.PR
		}
	}
	out := make([]Run, 0, len(tallies))
	for _, t := range tallies {
		r := t.run
		if r.Role != RoleBuilder && r.Role != RoleReviewer {
			r.Role = RoleBuilder
			if approved[r.Agent] && !tookTask[r.Agent] {
				r.Role = RoleReviewer
			}
		}
		if r.Role == RoleReviewer {
			r.DidSomething = t.approved || t.asked
			if pr := prOf[startKey{strings.ToLower(strings.TrimSpace(r.Repo)), strings.ToLower(r.ID)}]; r.Start && pr != 0 && !r.DidSomething {
				r.DidSomething = reviewed(r.Repo, pr, r.Started)
			}
		} else {
			r.DidSomething = t.claimed
		}
		if r.Start && !now.Before(r.Started.Add(CallInWithin)) {
			r.Silent = t.calledIn.IsZero() || t.calledIn.After(r.Started.Add(CallInWithin))
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if x, y := strings.ToLower(a.Repo), strings.ToLower(b.Repo); x != y {
			return x < y
		}
		if !a.Started.Equal(b.Started) {
			return a.Started.Before(b.Started)
		}
		return a.ID < b.ID
	})
	return out
}

// countRun adds r to c; gap is the time since the previous reviewer run
// (ok false when none is known).
func (c *RunCounts) countRun(r Run, gap time.Duration, ok bool) {
	c.Runs++
	switch {
	case r.Silent:
		c.RunsSilent++
	case !r.DidSomething:
		c.RunsIdle++
	}
	if r.Role == RoleReviewer {
		c.ReviewerRuns++
		if ok {
			c.ReviewerGapSeconds += max(gap, 0).Seconds()
		}
	}
}

// RunsByAgent adds up each agent's runs per repository and UTC day, by the
// day each run started. runs come from Runs (sorted). A run with no agent
// name (a start that never called in) is in no agent's row. Sorted by
// repository (ignoring case), day, then agent.
func RunsByAgent(runs []Run) []AgentRunDay {
	type key struct {
		repo, agent string
		date        time.Time
	}
	rows := map[key]*AgentRunDay{}
	names := map[string]string{}
	prev := map[[2]string]time.Time{} // repo, agent → its last reviewer run's start
	for _, r := range runs {
		if r.Agent == "" {
			continue
		}
		low := strings.ToLower(r.Repo)
		if _, ok := names[low]; !ok {
			names[low] = r.Repo
		}
		k := key{low, r.Agent, dayOf(r.Started)}
		d := rows[k]
		if d == nil {
			d = &AgentRunDay{Repo: names[low], Agent: r.Agent, Date: k.date}
			rows[k] = d
		}
		pk := [2]string{low, r.Agent}
		last, ok := prev[pk]
		d.countRun(r, r.Started.Sub(last), ok)
		if r.Role == RoleReviewer {
			prev[pk] = r.Started
		}
	}
	out := make([]AgentRunDay, 0, len(rows))
	for _, d := range rows {
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if x, y := strings.ToLower(a.Repo), strings.ToLower(b.Repo); x != y {
			return x < y
		}
		if !a.Date.Equal(b.Date) {
			return a.Date.Before(b.Date)
		}
		return a.Agent < b.Agent
	})
	return out
}
