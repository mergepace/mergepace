package stats

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// More kinds of events internal/events doesn't record yet (design, "What
// is recorded"), read here by name.
const (
	Review         = "review"          // PR; Agent: the reviewer's account; Detail: "approved" or "changes_asked", then the head
	TestsCancelled = "tests_cancelled" // PR; Detail: the run's name, then the minutes it ran
	MainRed        = "main_red"        // PR when known; Detail: the commit
)

// RedoWindow is how soon a new pull request for the same task must open
// after a pull request closed without merging for that one to count as
// redone (design, "Wasted work").
const RedoWindow = 7 * 24 * time.Hour

// Pull is one agent pull request's row: what stats_pulls holds (design,
// "What is stored for the numbers").
type Pull struct {
	Repo string
	PR   int
	Task string // the task its text names; "" when none
	// Agent is who built it, as a stable name: the agent that last held a
	// claim on its task when it opened, else the first agent that asked
	// can_merge about it. Empty when neither: Account is then the account
	// that opened it ("Not through Mergepace").
	Agent   string
	Account string
	// Opened is its first pr_opened; Ended when it merged, or last closed
	// without merging; zero while it is open.
	Opened, Ended time.Time
	Outcome       string // OutcomeOpen, OutcomeMerged or OutcomeClosed: what happened last
	// Seconds and Started are its time in each part and how many times each
	// part started, by part name.
	Seconds map[string]float64
	Started map[string]int
	// Reviewed: a verdict was recorded for it (a review, a verdict
	// comment or an approval through Mergepace), or changes were asked.
	Reviewed bool
	// ChangesAsked is how many times changes were asked: its fix_review
	// parts, or the heads a review asked changes on, whichever is more.
	ChangesAsked int
	// Commits is its first commit (pr_opened) plus each pr_pushed.
	// CommitsWithResults is how many of them got a test result (ci_passed or
	// ci_failed while it was the head), CommitsFailed how many of those
	// failed.
	Commits, CommitsWithResults, CommitsFailed int
	// TestsStopped is its tests_cancelled events.
	TestsStopped int
	// Redone: it closed without merging and a new pull request for its task
	// opened within RedoWindow. Reopened: it was reopened at least once.
	// They are kept apart here; the step that writes prs_redone counts a pull
	// request once when either is true (Redone || Reopened).
	Redone, Reopened bool
	// BrokeMain: a main_red names it.
	BrokeMain bool
}

// ended reports whether p has ended (merged or closed).
func (p Pull) ended() bool { return p.Outcome == OutcomeMerged || p.Outcome == OutcomeClosed }

// Pulls makes one Pull for each pull request in parts (from Timeline over
// the same evs and now), in the same order. Events after now are ignored.
func Pulls(evs []Event, parts []PullParts, now time.Time) []Pull {
	ix := newIndex(sortedUpTo(evs, now))
	out := make([]Pull, 0, len(parts))
	for _, pp := range parts {
		out = append(out, ix.pullRow(pp))
	}
	return out
}

// sortedUpTo is evs up to now, ordered by (At, ID): events saved at the
// same time (At ties at the database's microseconds) keep the order they
// were saved in. Timeline and Pulls both read events in this order, with the
// openings another host's webhook missed (heardLate).
func sortedUpTo(evs []Event, now time.Time) []Event {
	list := make([]Event, 0, len(evs))
	for _, e := range evs {
		if !e.At.After(now) {
			list = append(list, e)
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		if !list[i].At.Equal(list[j].At) {
			return list[i].At.Before(list[j].At)
		}
		return list[i].ID < list[j].ID
	})
	return heardLate(list)
}

// pullRow builds pp's row from its own events.
func (ix *index) pullRow(pp PullParts) Pull {
	p := Pull{Repo: pp.Repo, PR: pp.PR, Task: pp.Task, Outcome: pp.Outcome, Reopened: pp.Reopened,
		Seconds: map[string]float64{}, Started: map[string]int{}}
	fixReview := 0
	for _, part := range pp.Parts {
		p.Started[part.Name]++
		if d := part.Duration(); d > 0 {
			p.Seconds[part.Name] += d.Seconds()
		}
		if part.Name == PartFixReview {
			fixReview++
		}
	}
	key := pullKey{strings.ToLower(pp.Repo), pp.PR}
	opened, ok := ix.opened[key]
	if !ok {
		return p
	}
	p.Opened = ix.evs[opened].At
	p.Agent, p.Account = ix.attribute(pp.Repo, pp.PR, pp.Task, opened)
	commit := 0                // the head's number: 1 for the first commit
	results := map[int]bool{}  // commits with a test result
	failed := map[int]bool{}   // commits whose tests failed
	asked := map[string]bool{} // heads a review asked changes on
	var closes []time.Time     // each pr_closed
	for _, j := range ix.byPull[key] {
		if j < opened {
			continue
		}
		e := ix.evs[j]
		switch e.Kind {
		case events.PROpened:
			if j == opened {
				commit = 1
			}
		case PRPushed:
			commit++
		case events.CIPassed, events.CIFailed:
			if commit > 0 {
				results[commit] = true
				if e.Kind == events.CIFailed {
					failed[commit] = true
				}
			}
		case Review, events.Approved, events.KindApproved:
			// A reviewer's verdict: a review on the git host, a writer's
			// verdict comment, or an approval through Mergepace
			// (approve_pr, also for one kind), which records no review
			// event (#2756).
			p.Reviewed = true
			if verdict, head, _ := strings.Cut(strings.TrimSpace(e.Detail), " "); e.Kind == Review && verdict == PhaseChangesAsked {
				asked[strings.ToLower(strings.TrimSpace(head))] = true
			}
		case TestsCancelled:
			p.TestsStopped++
		case MainRed:
			p.BrokeMain = true
		case events.PRMerged:
			if p.Outcome == OutcomeMerged && p.Ended.IsZero() {
				p.Ended = e.At
			}
		case events.PRClosed:
			closes = append(closes, e.At)
		}
	}
	if p.Outcome == OutcomeClosed && len(closes) > 0 {
		p.Ended = closes[len(closes)-1]
	}
	p.Commits = commit
	p.CommitsWithResults, p.CommitsFailed = len(results), len(failed)
	p.ChangesAsked = max(fixReview, len(asked))
	p.Reviewed = p.Reviewed || p.ChangesAsked > 0
	p.Redone = ix.redone(pp, closes)
	return p
}

// redone says whether a new pull request for pp's task opened within
// RedoWindow after one of closes (pp's pr_closed times).
func (ix *index) redone(pp PullParts, closes []time.Time) bool {
	if pp.Task == "" || len(closes) == 0 {
		return false
	}
	for _, j := range ix.byTask[taskOf(pp.Repo, pp.Task)] {
		e := ix.evs[j]
		if e.Kind != events.PROpened || e.PR == pp.PR {
			continue
		}
		for _, c := range closes {
			if e.At.After(c) && e.At.Sub(c) <= RedoWindow {
				return true
			}
		}
	}
	return false
}

// TimeThrown is the time on pull requests closed without merging (design,
// "Wasted work", time_thrown): every part of each row whose last outcome is
// closed, in seconds. A reopened pull request that then merged or is still
// open adds nothing.
func TimeThrown(rows []Pull) float64 {
	var s float64
	for _, p := range rows {
		if p.Outcome != OutcomeClosed {
			continue
		}
		for _, sec := range p.Seconds {
			s += sec
		}
	}
	return s
}

// AddCounts adds to days (from Daily) what is counted per pull request and
// per test run, and returns the days sorted like Daily's, with new days for
// counts on days that had no parts:
//   - on the day each row ended (merged or closed): PRsReviewed,
//     PRsChangesAsked, ChangesAsked, CommitsWithResults and CommitsFailed,
//     so a pull request counts once however many days it lasted;
//   - on the day of each event up to now, for the rows' pull requests only
//     (agent pull requests): TestsRuns (ci_passed, ci_failed and
//     tests_cancelled), TestsStopped and TestsStoppedMinutes (the last word
//     of a tests_cancelled Detail).
func AddCounts(days []Day, rows []Pull, evs []Event, now time.Time) []Day {
	byKey := map[dayKey]int{}
	names := map[string]string{}
	for i, d := range days {
		low := strings.ToLower(d.Repo)
		byKey[dayKey{low, d.Date}] = i
		if _, ok := names[low]; !ok {
			names[low] = d.Repo
		}
	}
	get := func(repo string, at time.Time) *Day {
		low := strings.ToLower(repo)
		if _, ok := names[low]; !ok {
			names[low] = repo
		}
		k := dayKey{low, dayOf(at)}
		i, ok := byKey[k]
		if !ok {
			days = append(days, Day{Repo: names[low], Date: k.date, Seconds: map[string]float64{}, Started: map[string]int{}, Longest: map[string]float64{}})
			i = len(days) - 1
			byKey[k] = i
		}
		return &days[i]
	}
	agentPulls := map[pullKey]bool{}
	for _, p := range rows {
		agentPulls[pullKey{strings.ToLower(p.Repo), p.PR}] = true
		if !p.ended() || p.Ended.After(now) {
			continue
		}
		d := get(p.Repo, p.Ended)
		if p.Reviewed {
			d.PRsReviewed++
		}
		if p.ChangesAsked > 0 {
			d.PRsChangesAsked++
		}
		d.ChangesAsked += p.ChangesAsked
		d.CommitsWithResults += p.CommitsWithResults
		d.CommitsFailed += p.CommitsFailed
	}
	for _, e := range evs {
		if e.At.After(now) || !agentPulls[pullOf(e)] {
			continue
		}
		switch e.Kind {
		case events.CIPassed, events.CIFailed:
			get(e.Repo, e.At).TestsRuns++
		case TestsCancelled:
			d := get(e.Repo, e.At)
			d.TestsRuns++
			d.TestsStopped++
			d.TestsStoppedMinutes += stoppedMinutes(e.Detail)
		}
	}
	sortDays(days)
	return days
}

// stoppedMinutes is the minutes a cancelled run ran: the last word of a
// tests_cancelled Detail ("test 12.5"), 0 when it isn't a number of 0 or
// more.
func stoppedMinutes(detail string) float64 {
	f := strings.Fields(detail)
	if len(f) == 0 {
		return 0
	}
	m, err := strconv.ParseFloat(f[len(f)-1], 64)
	if err != nil || m < 0 || m != m || m > 1e9 {
		return 0
	}
	return m
}
