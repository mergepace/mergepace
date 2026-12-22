package recovery

import (
	"fmt"
	"strings"
)

// What people are told about a check: fixed words around the helper's cause,
// what Mergepace did and what was tried before.

// ToldLine is what people see: the helper's cause, quoted and
// labelled as its suggestion (the design's "The answer"), and apart from
// it what Mergepace did, when it acted ("Telling people"). Templates escape
// it; no link is made from it.
func ToldLine(helper, cause, did string, tried []Candidate) string {
	line := "Stuck."
	if cause != "" {
		line += fmt.Sprintf(" Suggested by %s: %q", helper, cause)
	}
	if did != "" {
		line += " Mergepace did: " + did + "."
	}
	if len(tried) > 0 {
		names := make([]string, len(tried))
		for i, c := range tried {
			names[i] = c.String()
		}
		line += " Already tried: " + strings.Join(names, ", ") + "."
	}
	return line
}

// TriedFor is whether do is for a stuck thing one of tried was
// already for (its For, or its Target when it has none).
func TriedFor(tried []Candidate, do Candidate) bool {
	of := func(c Candidate) string {
		if c.For != "" {
			return c.For
		}
		return c.Target
	}
	for _, t := range tried {
		if of(t) == of(do) {
			return true
		}
	}
	return false
}

// AlreadyTried is the safe actions that apply to the stuck things
// but were tried before: SafeActions with nothing tried and the day's cap
// ignored, kept when f.Tried has them. ask_person is never one.
func AlreadyTried(f Facts) []Candidate {
	if len(f.Tried) == 0 {
		return nil
	}
	g := f
	g.Tried, g.ActionsToday = nil, 0
	var out []Candidate
	for _, c := range SafeActions(g) {
		if c.Action != AskPerson && f.Tried[f.Key(c)] {
			out = append(out, c)
		}
	}
	return out
}

// PersonLine is the told line when only a person can clear all
// that is newly stuck: the Needs-you item names the stuck things, and
// Stuck now says what to do for each.
const PersonLine = "Stuck. Only a person can clear this: Stuck now says what to do."

// PersonRest is added to an earlier told line that still holds,
// so a helper's cause for what is still stuck isn't lost.
const PersonRest = "Only a person can clear the rest: Stuck now says what to do."

// PersonTold is the told line of a check by the rules for things
// only a person can clear: earlier, still true, with PersonRest
// added once, or PersonLine.
func PersonTold(earlier string) string {
	switch {
	case earlier == "":
		return PersonLine
	case earlier == PersonLine || strings.HasSuffix(earlier, PersonRest):
		return earlier
	}
	return earlier + " " + PersonRest
}
