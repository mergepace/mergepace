package notify

import (
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// An alert stays in a person's list for KeepFor, but it needs them only
// while its problem lasts. Whether it still does is a fact (Facts), read
// from what is saved; one that can't be read keeps the alert open.

// Truth is a fact that may not be known.
type Truth int

const (
	Unknown Truth = iota
	Yes
	No
)

// Known is v as a Truth when ok, else Unknown.
func Known(v, ok bool) Truth {
	switch {
	case !ok:
		return Unknown
	case v:
		return Yes
	}
	return No
}

// Facts is what a repository's alerts are about, as it is now.
type Facts struct {
	// Paused: everything is paused. CIBlocked: CI still isn't starting.
	Paused, CIBlocked Truth
	// Deployed is the newest deploy seen; zero when none is known.
	Deployed time.Time
	// Deploys says whether a deploy still normally follows a merge here.
	Deploys Truth
	// Ended is when each pull request merged or closed (EndedPulls).
	Ended map[int]time.Time
}

const (
	// budgetAlertFor is how long an alert about the agent starts a day can
	// need a person: a start leaves the count after a day.
	budgetAlertFor = 24 * time.Hour
	// OwnLooserFor is how long a "Looser:" notice asks the person who made
	// the change themselves (owner, 2026-12-23). Other admins keep theirs.
	OwnLooserFor = 7 * 24 * time.Hour
)

// oneAtATime are the alerts about a repository where a newer one says all
// that an older one did, by what they are about: "used 12 of its 15" after
// "used all 10" means the limit was raised, so only the newer one is true.
var oneAtATime = map[string]string{
	KindMainRed: KindMainRed, KindPaused: KindPaused, KindCINotStarted: KindCINotStarted,
	KindDeployMissing: KindDeployMissing, KindBudgetNear: "budget", KindBudgetUsedUp: "budget",
}

// Over marks the alerts of items, one person's and newest first, whose
// problem ended: over[i] is items[i]'s. facts are a repository's, asked
// once for each repository. An item that isn't an alert is never over.
func Over(items []Item, now time.Time, facts func(repo string) Facts) []bool {
	over := make([]bool, len(items))
	asked := map[string]Facts{}
	seen := map[string]bool{}
	for i, it := range items {
		repo := strings.ToLower(it.Repo)
		if about := oneAtATime[it.Kind]; about != "" {
			k := repo + "|" + about
			if seen[k] {
				over[i] = true
				continue
			}
			seen[k] = true
		}
		f, ok := asked[repo]
		if !ok {
			f = facts(it.Repo)
			asked[repo] = f
		}
		switch it.Kind {
		case KindPaused:
			over[i] = f.Paused == No
		case KindDeployMissing:
			// No deploy for a week: this isn't how the repository deploys
			// any more, so nothing would ever close the alert.
			over[i] = f.Deployed.After(it.At) || f.Deploys == No
		case KindCINotStarted:
			over[i] = f.CIBlocked == No
		case KindBudgetNear, KindBudgetUsedUp:
			over[i] = now.Sub(it.At) >= budgetAlertFor
		case KindChangesAsked, KindCIRed, KindStuck, KindCINotRun, KindOtherCheckFailed:
			end, ended := f.Ended[it.PR]
			over[i] = it.PR > 0 && ended && !end.Before(it.At)
		}
	}
	return over
}

// EndedPulls is when each pull request in evs merged or closed, leaving out
// those opened again since. evs may be in any order.
func EndedPulls(evs []events.Event) map[int]time.Time {
	type last struct {
		at    time.Time
		ended bool
	}
	by := map[int]last{}
	for _, e := range evs {
		var ended bool
		switch e.Kind {
		case events.PRMerged, events.PRClosed, events.MergeRecorded:
			ended = true
		case events.PRReopened:
		default:
			continue
		}
		if l, ok := by[e.PR]; e.PR > 0 && (!ok || e.At.After(l.at)) {
			by[e.PR] = last{e.At, ended}
		}
	}
	out := map[int]time.Time{}
	for pr, l := range by {
		if l.ended {
			out[pr] = l.at
		}
	}
	return out
}

// How a settings_looser notice goes on after the name of who made it.
const (
	looserNamed = " made this looser in "
	looserShort = " loosened a setting in " // when the change doesn't fit
)

// OwnLooserOver says it is a "Looser:" notice about a change login made
// themselves, older than OwnLooserFor: it no longer asks them. A login cut
// short in the text doesn't match, so the notice keeps asking.
func OwnLooserOver(it Item, login string, now time.Time) bool {
	who := strings.ToLower(CleanText(login, 60))
	if it.Kind != KindSettingsLooser || who == "" || now.Sub(it.At) < OwnLooserFor {
		return false
	}
	text := strings.ToLower(it.Text)
	return strings.HasPrefix(text, who+looserNamed) || strings.HasPrefix(text, who+looserShort) ||
		strings.HasPrefix(text, "looser: "+who+" ") // saved before the wording changed
}
