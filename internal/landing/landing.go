// Package landing decides whether a pull request's landing label
// (merging.land_label, #1563) lets Mergepace merge it although no agent
// claimed a task for it. The label only lets Mergepace press the button:
// the merge rules, reviews, tests, pauses and the stop after a broken main
// apply as to any agent's pull request. Who put the label on is read from
// the webhook that says it changed, and saved then (events.PRLandLabel).
package landing

import (
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// Label is the landing label Merging's switch turns on (#1564), unless the
// server's settings file names another, and Description what it says on the
// code host when Mergepace makes it.
const (
	Label       = "land"
	Description = "Mergepace merges this pull request once the merge rules allow it"
)

// AgentLine is the one line for agents, beside the switch: what to do when a
// pull request is ready.
func AgentLine(label string) string {
	return "When your pull request is ready, add the label `" + label + "`."
}

// Pull is what is known of an open pull request, read fresh by the caller.
type Pull struct {
	Number      int
	Branch      string
	Labels      []string
	Fork, Draft bool
}

// Candidate says whether p carries label and may land by it at all: never a
// fork's pull request, a draft, or one on a branch Mergepace names
// ("mergepace/..."), nor any while label is "" (off).
func Candidate(label string, p Pull) bool {
	return label != "" && !p.Fork && !p.Draft && !mergerule.SetupBranch(p.Branch) &&
		slices.ContainsFunc(p.Labels, func(l string) bool { return same(l, label) })
}

// Change is one change of the label on a pull request: put on, or taken off,
// by an account of the code host ("" when it isn't known).
type Change struct {
	Added bool
	By    string
	At    time.Time
}

const added, removed = "added", "removed"

// Event is the event saved for c of label on pull request pr of repo.
func Event(repo string, pr int, label string, c Change) events.Event {
	what := removed
	if c.Added {
		what = added
	}
	return events.Event{Repo: repo, Kind: events.PRLandLabel, PR: pr, Agent: c.By, At: c.At, Detail: what + " " + strings.TrimSpace(label)}
}

// Read is Event read back: the change and its label, "" when e isn't one.
func Read(e events.Event) (c Change, label string) {
	what, label, _ := strings.Cut(e.Detail, " ")
	if e.Kind != events.PRLandLabel || what != added && what != removed {
		return Change{}, ""
	}
	return Change{Added: what == added, By: e.Agent, At: e.At}, label
}

// Last is the newest saved change of label on pull request pr among evs, in
// any order; false when there is none. Of two at the same time the removal
// counts: that never merges by mistake.
func Last(evs []events.Event, pr int, label string) (last Change, found bool) {
	for _, e := range evs {
		c, name := Read(e)
		if e.PR != pr || name == "" || !same(name, label) || found && (c.At.Before(last.At) || c.At.Equal(last.At) && !last.Added) {
			continue
		}
		last, found = c, true
	}
	return last, found
}

// Counts says whether the label counts by its last change c: it was put on,
// by an account that is one of agents (agents.authors) or, as writes says,
// has write access now. An account that isn't known, or whose access can't
// be read (ok false), doesn't count.
func Counts(c Change, agents []string, writes func(login string) (writer, ok bool)) bool {
	if !c.Added || c.By == "" {
		return false
	}
	if slices.ContainsFunc(agents, func(a string) bool { return same(a, c.By) }) {
		return true
	}
	writer, ok := writes(c.By)
	return writer && ok
}

func same(a, b string) bool { return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b)) }
