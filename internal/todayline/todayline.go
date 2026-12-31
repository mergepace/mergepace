// Package todayline works out Today's line to main from saved facts: which
// changes are on their way, where each one is and what to call it
// (docs/design/app, "Today: needs you, then the line"). It reads nothing
// itself; the pages give it the facts, and the Work board takes a pull
// request's place from here too, so the two never disagree.
package todayline

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Shown is the most rows the line draws.
const Shown = 6

// titleMax is the longest title a row shows, in characters.
const titleMax = 90

// PhaseConflict is the phase of a pull request that conflicts with its base
// branch, which the stats phases don't have.
const PhaseConflict = "conflict"

// Work is an agent at work on a task that has no pull request yet.
type Work struct {
	Agent, Task, Title, Href string
	// Since is when it took the task, zero when not known.
	Since time.Time
	// Starting: it was started and hasn't called in. Quiet: it hasn't been
	// heard from for a while. NeedsYou: a person has to act on its task.
	Starting, Quiet, NeedsYou bool
}

// Pull is an open pull request.
type Pull struct {
	Number int
	// Tasks are the tasks it closes ("#97"), as far as known.
	Tasks            []string
	Title, Href, Who string
	// Phase is a stats.Phase… constant or PhaseConflict; any other counts
	// as not checked yet.
	Phase string
	// InTrain: it is in a group being merged. Held: it is ready, but
	// merging waits. YouMerge: a person merges it here. NeedsYou: it is
	// stuck until a person acts. Reviewing and Fixing: an agent is on it now.
	InTrain, Held, YouMerge, NeedsYou, Reviewing, Fixing bool
}

// Facts is what the line is worked out from.
type Facts struct {
	Works   []Work
	Pulls   []Pull
	MainRed bool
	Now     time.Time
}

const needsYou = "Needs you"

// PlaceOf is where a pull request is on the line, its state and its pill's
// words. mainRed holds what is ready until main's tests pass.
func PlaceOf(p Pull, mainRed bool) (place ui.Place, state, words string) {
	place, state, words = phasePlace(p, mainRed)
	if p.Fixing && state == ui.StateHold {
		state, words = ui.StateNow, "Fixing"
	}
	if p.NeedsYou {
		state = ui.StateStop
	}
	if state == ui.StateStop {
		words = needsYou
	}
	return place, state, words
}

func phasePlace(p Pull, mainRed bool) (ui.Place, string, string) {
	if p.InTrain {
		return ui.PlaceMerging, ui.StateNow, "Merging"
	}
	switch p.Phase {
	case stats.PhaseDraft:
		return ui.PlaceBuilding, ui.StateNext, "Draft"
	case stats.PhaseTests:
		return ui.PlaceTests, ui.StateNow, "Testing"
	case stats.PhaseTestsFailed:
		return ui.PlaceTests, ui.StateHold, "Tests fail"
	case stats.PhaseNoTests:
		return ui.PlaceTests, ui.StateStop, needsYou
	case PhaseConflict:
		return ui.PlaceTests, ui.StateHold, "Conflict"
	case stats.PhaseReviewAgent:
		if p.Reviewing {
			return ui.PlaceReview, ui.StateNow, "In review"
		}
		return ui.PlaceReview, ui.StateHold, "Waits for review"
	case stats.PhaseReviewPeople:
		return ui.PlaceReview, ui.StateStop, needsYou
	case stats.PhaseChangesAsked:
		return ui.PlaceReview, ui.StateHold, "Changes asked"
	case stats.PhaseHeld:
		return ui.PlaceReview, ui.StateHold, "Held"
	case stats.PhaseReady:
		switch {
		case p.YouMerge:
			return ui.PlaceMerging, ui.StateStop, needsYou
		case mainRed || p.Held:
			return ui.PlaceMerging, ui.StateHold, "Held"
		}
		return ui.PlaceMerging, ui.StateNow, "Next to merge"
	}
	return ui.PlaceTests, ui.StateHold, "Checking"
}

// Changes are the changes on their way to main.
type Changes struct {
	// Rows are at most Shown of them, More how many others there are.
	Rows []ui.LineRow
	More int
	// Moving is how many move or wait on something other than a person;
	// Held how many are ready but wait for main or for merging to go on;
	// Active how many an agent, their tests or a merge works on now; and
	// NeedsYou how many wait for a person.
	Moving, Held, Active, NeedsYou int
}

// Count is how many changes there are.
func (c Changes) Count() int { return len(c.Rows) + c.More }

// Of is the changes in f: what needs a person first, then what is closest
// to main, then the newest. A task whose pull request is open is that pull
// request's row.
func Of(f Facts) (c Changes) {
	type placed struct {
		ui.LineRow
		number int
		since  time.Time
	}
	var all []placed
	open := Opened(f.Pulls)
	for _, p := range f.Pulls {
		r := ui.LineRow{Title: PullTitle(p.Title, p.Number), Href: p.Href, Who: who(p.Who, "#"+strconv.Itoa(p.Number))}
		r.Place, r.State, r.Words = PlaceOf(p, f.MainRed)
		all = append(all, placed{LineRow: r, number: p.Number})
	}
	for _, w := range f.Works {
		if open[strings.ToLower(w.Task)] {
			continue
		}
		all = append(all, placed{LineRow: workRow(w, f.Now), since: w.Since})
	}
	slices.SortStableFunc(all, func(a, b placed) int {
		return cmp.Or(cmp.Compare(stopFirst(a.State), stopFirst(b.State)), cmp.Compare(b.Place, a.Place),
			cmp.Compare(b.number, a.number), b.since.Compare(a.since))
	})
	for i, p := range all {
		if p.State == ui.StateNow || p.State == ui.StateHold {
			c.Moving++
		}
		switch p.State {
		case ui.StateNow:
			c.Active++
		case ui.StateStop:
			c.NeedsYou++
		}
		if p.State == ui.StateHold && p.Place == ui.PlaceMerging {
			c.Held++
		}
		if i < Shown {
			p.Title = cut(PlainTitle(p.Title), titleMax)
			c.Rows = append(c.Rows, p.LineRow)
		}
	}
	c.More = len(all) - len(c.Rows)
	return c
}

func stopFirst(state string) int {
	if state == ui.StateStop {
		return 0
	}
	return 1
}

func workRow(w Work, now time.Time) ui.LineRow {
	title, name := TaskTitle(w.Title, w.Task), ""
	if Titled(w.Title, w.Task) != "" {
		name = w.Task // else the title says it
	}
	r := ui.LineRow{Title: title, Href: w.Href, Who: who(w.Agent, name), Place: ui.PlaceBuilding, State: ui.StateNow}
	switch {
	case w.NeedsYou:
		r.State, r.Words = ui.StateStop, needsYou
	case w.Quiet:
		r.State, r.Words = ui.StateHold, "No news"
	case w.Starting:
		r.Words = "Starting"
	default:
		r.Words = "Writing"
		if s := forWords(w.Since, now); s != "" {
			r.Words += ", " + s
		}
	}
	return r
}

// who joins who works on a change and its number, either of which may be
// missing.
func who(name, number string) string {
	if name == "" || number == "" {
		return name + number
	}
	return name + ", " + number
}

// forWords is how long since is before now, in short words: "25 min",
// "3 h"; "" under a minute, for a clock ahead or when since isn't known.
func forWords(since, now time.Time) string {
	d := now.Sub(since)
	switch {
	case since.IsZero() || d < time.Minute:
		return ""
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + " min"
	}
	return strconv.Itoa(int(d/time.Hour)) + " h"
}

// cut shortens s to n characters, ending in "…" when it was longer.
func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// commitTypes are the leading words of a conventional title ("feat: …").
var commitTypes = map[string]bool{"feat": true, "fix": true, "docs": true, "chore": true, "refactor": true, "test": true, "tests": true,
	"perf": true, "ci": true, "build": true, "style": true, "revert": true}

// PlainTitle is title without a leading "feat:", "fix(scope):" and the
// like, which tell a reader nothing on the line. A title that is only the
// prefix stays as it is.
func PlainTitle(title string) string {
	title = strings.TrimSpace(title)
	head, rest, ok := strings.Cut(title, ":")
	if !ok {
		return title
	}
	head = strings.TrimSuffix(strings.TrimSpace(head), "!")
	if i := strings.IndexByte(head, '('); i > 0 && strings.HasSuffix(head, ")") {
		head = head[:i]
	}
	rest = strings.TrimSpace(rest)
	if !commitTypes[strings.ToLower(head)] || rest == "" {
		return title
	}
	return rest
}

// MainUnknown says why nobody can say whether main's tests pass: its runs
// couldn't be read, or there is none yet. "" when it can be said.
func MainUnknown(unread, untested bool) string {
	switch {
	case unread:
		return "Can't tell right now if tests pass on main"
	case untested:
		return "No tests have run on main yet"
	}
	return ""
}
