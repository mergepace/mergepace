package dispatch

import (
	"fmt"
	"slices"
	"strings"
)

// Fixers used up with no push (#6659). Once ChangesTries builders started
// for a review that asked for changes each stopped without pushing a fix
// or answering it in a comment, the pull request is held for a person
// (HeldChangesNotFixed, which the open pull request limit counts as
// waiting for a person): no more builders, and no reviewer on the same,
// unchanged commit either, since a second look at it can't change the
// verdict. Only a real comment by a builder answers a review
// (answeredByBuilder); "2 tries with no push" doesn't. The held line names
// why each builder stopped, from what its start's record already keeps.

// fixersExhausted holds change request c's pull request for a person after
// tries builders stopped without a fix or an answer.
func (d *decider) fixersExhausted(c ChangeRequest, tries int) {
	d.holdReason(HeldChangesNotFixed, c.PR, c.Task, FixersFailedWhy(tries, c.PR, d.fixerStops(c.PR, c.ReviewID)))
}

// fixerStops is why each builder started for review reviewID on pull
// request pr (rule 5) stopped, oldest first: one entry per start counted
// toward ChangesTries (changesTries), from its saved record.
func (d *decider) fixerStops(pr int, reviewID string) []string {
	var starts []Start
	for _, s := range d.f.Starts {
		if s.Role != RoleBuilder || s.Rule != RuleChanges || s.PR != pr || s.ReviewID != reviewID || s.ClaimRefused() || s.ToldToWait() {
			continue
		}
		starts = append(starts, s)
	}
	slices.SortStableFunc(starts, func(a, b Start) int { return a.At.Compare(b.At) })
	out := make([]string, 0, len(starts))
	for _, s := range starts {
		out = append(out, FixerStop(s))
	}
	return out
}

// FixerStop says why builder start s stopped without a fix, from what its
// record keeps: it never called in, never claimed the task, ended its run
// (with its last words, outside text, only ever quoted and cut short) or
// stopped calling in. A reason the record doesn't keep (a claim that ran
// out, a refused file outside its Paths) reads as the last of these.
func FixerStop(s Start) string {
	words := strings.TrimSpace(s.LastWords)
	if r := []rune(words); len(r) > maxHeldWords {
		words = string(r[:maxHeldWords]) + "…"
	}
	said := ""
	if words != "" {
		said = fmt.Sprintf(", saying %q", words)
	}
	switch {
	case !s.CalledIn:
		return "never called Mergepace"
	case !s.ClaimGranted:
		return "ended without claiming the task" + said
	case !s.SilentEnd.IsZero():
		return "ended without a fix or an answer" + said
	case s.Ended:
		return "ended its run without pushing" + said
	}
	return "stopped calling Mergepace without pushing"
}

// FixersFailedWhy is the held line for pull request pr after n builders
// started for its requested changes stopped without pushing a fix or
// answering the review (#6659); stops says why each stopped (fixerStops).
func FixersFailedWhy(n, pr int, stops []string) string {
	why := ""
	if len(stops) > 0 {
		parts := make([]string, len(stops))
		for i, s := range stops {
			parts[i] = fmt.Sprintf("%s %s", ordinal(i+1), s)
		}
		why = " The " + strings.Join(parts, "; the ") + "."
	}
	return fmt.Sprintf("%d builders started for #%d's requested changes stopped without pushing a fix or answering the review, so it waits for a person: none more is started, and no reviewer looks at the same commit again.%s Fix it yourself, answer the review, or ask for changes again.", n, pr, why)
}

// ordinal names the nth builder in a held line.
func ordinal(n int) string {
	switch n {
	case 1:
		return "first"
	case 2:
		return "second"
	case 3:
		return "third"
	case 4:
		return "fourth"
	}
	return fmt.Sprintf("%dth", n)
}
