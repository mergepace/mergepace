package stats

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/match"
)

// FilePull is one agent pull request as Files reads it: when it was open
// and the files it changes. The caller fills Files from the router's files
// cache (no new reads from the code host).
type FilePull struct {
	Repo   string
	PR     int
	Opened time.Time
	Ended  time.Time // merged or closed; zero while still open
	Files  []string
}

// FileTask is a ready task's Paths, to tell which of a blocking pull
// request's files a task_held "files <blocker>" was about.
type FileTask struct {
	Repo  string
	Task  string
	Paths []string
}

// FileDay is one row of stats_files: a path in a repository on a UTC day.
type FileDay struct {
	Repo string
	Date time.Time // the day's start, 00:00 UTC
	Path string
	// MostAtOnce is the most open pull requests changing Path at the same
	// moment on this day (back to back is 1, not 2), Pulls how many
	// different pull requests were open changing it on this day.
	MostAtOnce, Pulls int
	// Tasks is how many task waits began on this day whose blocker changes
	// Path and whose task's Paths match it, Seconds the time waited on this
	// day (a wait over midnight is split).
	Tasks   int
	Seconds float64
}

type fileKey struct {
	repo string
	date time.Time
	path string
}

type span struct {
	pr       int
	from, to time.Time
}

// Files adds up, per repository, UTC day and path, how many pull requests
// changed it at once and how many tasks waited for it. A pull request is
// open from Opened to Ended (or now). A task wait comes from a task_held
// "files <pull request>" in evs and runs as in Blockers (to the blocker
// done, the task's next claim_granted, or now); the paths it is counted on
// are the blocker's files that match the task's Paths (a task with no entry
// in tasks, or no match, adds nothing). A row is listed when at least 2
// pull requests changed the path at once, or a task waited for it.
// Events after now are ignored. The result is sorted by repository
// (ignoring case), day, then path.
func Files(pulls []FilePull, evs []Event, tasks []FileTask, now time.Time) []FileDay {
	names := map[string]string{}
	spans := map[string]map[string][]span{} // repo (lower) → path → spans
	files := map[pullKey][]string{}
	for _, p := range pulls {
		low := strings.ToLower(p.Repo)
		if _, ok := names[low]; !ok {
			names[low] = p.Repo
		}
		if p.Opened.IsZero() || p.Opened.After(now) {
			continue
		}
		to := now
		if !p.Ended.IsZero() && p.Ended.Before(now) {
			to = p.Ended
		}
		to = maxTime(to, p.Opened)
		files[pullKey{low, p.PR}] = p.Files
		if spans[low] == nil {
			spans[low] = map[string][]span{}
		}
		seen := map[string]bool{}
		for _, f := range p.Files {
			if seen[f] {
				continue
			}
			seen[f] = true
			spans[low][f] = append(spans[low][f], span{p.PR, p.Opened, to})
		}
	}
	rows := map[fileKey]*FileDay{}
	get := func(repo string, at time.Time, path string) *FileDay {
		low := strings.ToLower(repo)
		if _, ok := names[low]; !ok {
			names[low] = repo
		}
		k := fileKey{low, dayOf(at), path}
		r := rows[k]
		if r == nil {
			r = &FileDay{Repo: names[low], Date: k.date, Path: path}
			rows[k] = r
		}
		return r
	}
	for low, byPath := range spans {
		for path, list := range byPath {
			for day, st := range dayStats(list) {
				r := get(names[low], day, path)
				r.MostAtOnce, r.Pulls = st.most, st.pulls
			}
		}
	}

	taskPaths := map[taskKey][]string{}
	for _, t := range tasks {
		taskPaths[taskOf(t.Repo, t.Task)] = t.Paths
	}
	ix := newIndex(sortedUpTo(evs, now))
	for k, idx := range ix.byTask {
		paths := taskPaths[k]
		if len(paths) == 0 {
			continue
		}
		waitEnds := map[string]time.Time{}
		for p, j := range idx {
			e := ix.evs[j]
			if e.Kind != TaskHeld {
				continue
			}
			bl, ok := parseHeld(e)
			if !ok || bl.kind != "files" {
				continue
			}
			ref := strings.TrimPrefix(strings.TrimPrefix(bl.ref, "pr "), "#")
			n, err := strconv.Atoi(ref)
			if err != nil {
				continue
			}
			if end, ok := waitEnds[ref]; ok && e.At.Before(end) {
				continue // the same wait, noted again
			}
			end := now
			if d := ix.done(blocker{"files", ref}, e.Repo, j); d >= 0 {
				end = ix.evs[d].At
			}
			for _, q := range idx[p+1:] {
				if ix.evs[q].Kind == events.ClaimGranted {
					if at := ix.evs[q].At; at.Before(end) {
						end = at
					}
					break
				}
			}
			waitEnds[ref] = end
			if !end.After(e.At) {
				continue
			}
			for _, f := range files[pullKey{k.repo, n}] {
				if !match.Any(paths, f) {
					continue
				}
				get(e.Repo, e.At, f).Tasks++
				for from := e.At; from.Before(end); {
					to := dayOf(from).Add(24 * time.Hour)
					if end.Before(to) {
						to = end
					}
					get(e.Repo, from, f).Seconds += to.Sub(from).Seconds()
					from = to
				}
			}
		}
	}

	out := make([]FileDay, 0, len(rows))
	for _, r := range rows {
		if r.MostAtOnce >= 2 || r.Tasks > 0 || r.Seconds > 0 {
			out = append(out, *r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if x, y := strings.ToLower(a.Repo), strings.ToLower(b.Repo); x != y {
			return x < y
		}
		if !a.Date.Equal(b.Date) {
			return a.Date.Before(b.Date)
		}
		return a.Path < b.Path
	})
	return out
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

type dayStat struct{ most, pulls int }

// dayStats finds, for each UTC day any of list touches, the most spans open
// at the same moment and how many different pull requests were open.
func dayStats(list []span) map[time.Time]dayStat {
	out := map[time.Time]dayStat{}
	type edge struct {
		at    time.Time
		delta int
	}
	edges := map[time.Time][]edge{}
	pulls := map[time.Time]map[int]bool{}
	for _, s := range list {
		last := dayOf(s.from)
		if s.to.After(s.from) {
			last = dayOf(s.to.Add(-time.Nanosecond))
		}
		for d := dayOf(s.from); !d.After(last); d = d.Add(24 * time.Hour) {
			if pulls[d] == nil {
				pulls[d] = map[int]bool{}
			}
			pulls[d][s.pr] = true
			st := out[d]
			st.most = max(st.most, 1)
			out[d] = st
			from, to := maxTime(s.from, d), s.to
			if end := d.Add(24 * time.Hour); to.After(end) {
				to = end
			}
			if to.After(from) {
				edges[d] = append(edges[d], edge{from, 1}, edge{to, -1})
			}
		}
	}
	for d, es := range edges {
		// Ends come before starts at the same moment: one pull request
		// after another is 1.
		sort.SliceStable(es, func(i, j int) bool {
			if !es[i].at.Equal(es[j].at) {
				return es[i].at.Before(es[j].at)
			}
			return es[i].delta < es[j].delta
		})
		cur := 0
		st := out[d]
		for _, e := range es {
			cur += e.delta
			st.most = max(st.most, cur)
		}
		out[d] = st
	}
	for d, set := range pulls {
		st := out[d]
		st.pulls = len(set)
		out[d] = st
	}
	return out
}

// Break is one merge that broke main (stats_breaks): the pull request a
// main_red named, its merge commit and when main was failing.
type Break struct {
	Repo   string
	PR     int
	Commit string    // the main_red Detail: the merge commit (12 characters)
	From   time.Time // the main_red
	// To is the next main_green; zero while main is still red. It is From
	// when that passing run was on Commit itself (Rerun): saved so, it
	// failed main for no time and no screen lists it (BreaksIn).
	To time.Time
	// Rerun: the same commit passed when its tests ran again. The tests
	// are unreliable; the merge didn't break main, so it isn't counted.
	Rerun bool
}

// redPeriod is main failing from one main_red to the next main_green. Later
// main_red events while it lasts don't start another one.
type redPeriod struct {
	repo     string
	from, to time.Time // to is zero while still red
	// afterFrom is the first main_red in the period that names a pull
	// request (zero if none): red time from then on is "after a merge".
	afterFrom time.Time
	// afterCommit is that main_red's commit.
	afterCommit string
	breaks      []int // positions in the breaks list
}

// redPeriods reads main_red and main_green from evs (already sorted).
func redPeriods(evs []Event) ([]redPeriod, []Break) {
	var periods []redPeriod
	var breaks []Break
	open := map[string]int{}    // repo (lower) → position in periods
	named := map[pullKey]bool{} // pull requests already listed
	for _, e := range evs {
		low := strings.ToLower(e.Repo)
		switch e.Kind {
		case events.MainRed:
			i, red := open[low]
			if !red {
				periods = append(periods, redPeriod{repo: e.Repo, from: e.At})
				i = len(periods) - 1
				open[low] = i
			}
			if e.PR != 0 {
				p := &periods[i]
				if p.afterFrom.IsZero() {
					p.afterFrom, p.afterCommit = e.At, short(e.Detail)
				}
				if !named[pullOf(e)] {
					named[pullOf(e)] = true
					breaks = append(breaks, Break{Repo: e.Repo, PR: e.PR, Commit: e.Detail, From: e.At})
					p.breaks = append(p.breaks, len(breaks)-1)
				}
			}
		case events.MainGreen:
			if i, red := open[low]; red {
				periods[i].end(e, breaks)
				delete(open, low)
			}
		}
	}
	return periods, breaks
}

// end closes the period at green, the main_green after it. A break whose
// own commit is the one that passed is a Rerun; red time "after a merge"
// then starts at the first break left, if any.
func (p *redPeriod) end(green Event, breaks []Break) {
	p.to = green.At
	passed := short(green.Detail)
	var first time.Time
	for _, i := range p.breaks {
		b := &breaks[i]
		if passed != "" && short(b.Commit) == passed {
			b.Rerun, b.To = true, b.From
			continue
		}
		b.To = green.At
		if first.IsZero() {
			first = b.From
		}
	}
	if passed != "" && p.afterCommit == passed {
		p.afterFrom = first
	}
}

func sortedEvents(evs []Event) []Event {
	return sortedUpTo(evs, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC))
}

// Breaks lists, for each pull request a main_red named, the merge commit
// and the time main failed from and to (the next main_green; To is zero
// while main is still red). A pull request is listed once, at its first
// main_red. One whose commit passed when its tests ran again is marked
// Rerun. The result is in the order the main_red events happened.
func Breaks(evs []Event) []Break {
	_, breaks := redPeriods(sortedEvents(evs))
	return breaks
}

// AddBreaks adds the main numbers to days, which AddCounts and Daily made:
// MainBreaks (a main_red naming a pull request, counted on the day of the
// first for each pull request, unless the same commit passed on a re-run), MainRedSeconds (all time main was failing,
// from a main_red to the next main_green, split at midnight UTC; a red
// still open runs to now) and MainRedSecondsAfterMerge (the part of it
// from the first main_red in a red stretch that names a pull request).
// Events after now are ignored.
func AddBreaks(days []Day, evs []Event, now time.Time) []Day {
	get := dayGetter(&days)
	secs := map[dayKey]*[2]time.Duration{}
	periods, breaks := redPeriods(sortedUpTo(evs, now))
	for _, b := range breaks {
		if !b.Rerun {
			get(b.Repo, b.From).MainBreaks++
		}
	}
	for _, p := range periods {
		end := p.to
		if end.IsZero() {
			end = now
		}
		for from := p.from; from.Before(end); {
			to := dayOf(from).Add(24 * time.Hour)
			if end.Before(to) {
				to = end
			}
			k := dayKey{strings.ToLower(p.repo), dayOf(from)}
			if secs[k] == nil {
				secs[k] = new([2]time.Duration)
			}
			secs[k][0] += to.Sub(from)
			if !p.afterFrom.IsZero() && to.After(p.afterFrom) {
				secs[k][1] += to.Sub(maxTime(from, p.afterFrom))
			}
			get(p.repo, from)
			from = to
		}
	}
	for i := range days {
		if s := secs[dayKey{strings.ToLower(days[i].Repo), days[i].Date}]; s != nil {
			days[i].MainRedSeconds += s[0].Seconds()
			days[i].MainRedSecondsAfterMerge += s[1].Seconds()
		}
	}
	sortDays(days)
	return days
}

// MainTotals is the one reading of "main broke", for every screen: how
// many merges were followed by red tests on main, and for how long main's
// tests failed. Red time shared by several merges counts once.
type MainTotals struct {
	Merges        int           // merges followed by red main
	Red           time.Duration // all the time main's tests were failing
	RedAfterMerge time.Duration // the part of Red from the first merge that broke main
}

// MainTotalsOf adds up the whole-repository days AddBreaks made (rows with
// an agent are skipped).
func MainTotalsOf(days []Day) MainTotals {
	var t MainTotals
	for _, d := range days {
		t.Merges += d.MainBreaks
		t.Red += time.Duration(d.MainRedSeconds * float64(time.Second))
		t.RedAfterMerge += time.Duration(d.MainRedSecondsAfterMerge * float64(time.Second))
	}
	return t
}

// Failing is how long main's tests failed, as every screen says it: the
// one measure, RedAfterMerge (from the first merge that broke main to the
// next passing run; MainTotalsHint says so).
func (t MainTotals) Failing() string { return Duration(t.RedAfterMerge) }

// MainTotalsHint says what Failing measures, for a hint beside it.
const MainTotalsHint = "From the merge that broke the tests on main to the next passing run. Time several merges share counts once."

// Sentence says what was measured, in the words every screen uses.
func (t MainTotals) Sentence() string {
	if t.Merges == 0 {
		return "No merge broke the tests on main."
	}
	return plural(t.Merges, "merge", "merges") + " broke the tests on main; main's tests failed for " +
		t.Failing() + " after them."
}
