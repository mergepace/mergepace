package recovery

import (
	"slices"
	"strings"
	"time"
)

// Decision is what to do after a check: act on one candidate, tell people,
// or nothing (mode off).
type Decision struct {
	Act  bool
	Do   Candidate // set when Act
	Tell bool
}

// Decide turns a mode, a helper and a checked answer into a decision.
//   - Off: nothing.
//   - Tell: tell; never act.
//   - Fix with a model or agent helper: act only on an accepted answer
//     with sure high and an action other than ask_person; otherwise tell.
//   - Fix with rules only (no answer): act only when exactly one safe
//     action (ask_person aside) is for the case's first stuck thing.
//
// A decision to act always tells too: people learn what was done.
func Decide(mode Mode, helper Helper, c Case, ans Checked) Decision {
	switch mode {
	case ModeOff:
		return Decision{}
	case ModeFix:
	default:
		return Decision{Tell: true}
	}
	if helper == HelperRules {
		if cand, ok := onlyActionForFirst(c); ok {
			return Decision{Act: true, Do: cand, Tell: true}
		}
		return Decision{Tell: true}
	}
	if !ans.OK || ans.Action == AskPerson || ans.Sure != SureHigh {
		return Decision{Tell: true}
	}
	i := slices.IndexFunc(c.Actions, func(x Candidate) bool { return x.Action == ans.Action && x.Target == ans.Target })
	if i < 0 {
		return Decision{Tell: true}
	}
	return Decision{Act: true, Do: c.Actions[i], Tell: true}
}

func onlyActionForFirst(c Case) (Candidate, bool) {
	if len(c.Stuck) == 0 || c.Stuck[0].Ref == "" {
		return Candidate{}, false
	}
	first := c.Stuck[0].Ref
	var found []Candidate
	for _, a := range c.Actions {
		if a.Action != AskPerson && a.For == first {
			found = append(found, a)
		}
	}
	if len(found) != 1 {
		return Candidate{}, false
	}
	return found[0], true
}

// Last is the repository's last check, as saved.
type Last struct {
	Open   bool      // a check is still open
	Opened time.Time // when the last check opened (zero: none yet)
	Key    string    // StuckKey of the facts it was opened on
}

// StuckKey names the set of stuck things in f, so a check isn't repeated
// for the same set: kinds and refs, sorted, plus which findings were
// tried.
func StuckKey(f Facts) string {
	var ks []string
	for _, it := range f.Items {
		ks = append(ks, cleanToken(it.Kind)+"@"+cleanRef(it.Ref))
	}
	for _, x := range f.Findings {
		k := "w:" + cleanToken(x.Invariant) + "@" + cleanRef(x.Ref)
		if x.Tried {
			k += "!"
		}
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return strings.Join(slices.Compact(ks), ",")
}

// Due says when a check for the repository is due: now (true, now), later
// (false, the time to come back), or not at all (false, zero) when nothing
// is stuck. A check is due when a stuck item has lasted after, or a
// watchdog finding was tried and didn't help; never while one is open,
// never sooner than after since the last opened, and never again for the
// same set of stuck things.
func Due(f Facts, last Last, after time.Duration) (bool, time.Time) {
	after = ClampRecoverAfter(after)
	if last.Open {
		return false, time.Time{}
	}
	var at time.Time
	for _, it := range f.Items {
		if it.Since.IsZero() {
			continue
		}
		if t := it.Since.Add(after); at.IsZero() || t.Before(at) {
			at = t
		}
	}
	for _, x := range f.Findings {
		if x.Tried {
			at = f.Now
			break
		}
	}
	if at.IsZero() {
		return false, time.Time{}
	}
	if !last.Opened.IsZero() {
		if last.Key == StuckKey(f) {
			return false, time.Time{}
		}
		if t := last.Opened.Add(after); t.After(at) {
			at = t
		}
	}
	if at.After(f.Now) {
		return false, at
	}
	return true, f.Now
}
