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

// entry is one stuck thing of f, as StuckKey names it.
type entry struct {
	key    string
	since  time.Time
	person bool // only a person can clear it (PersonOnly)
	tried  bool // a watchdog finding whose self-heal didn't help
}

func entries(f Facts) []entry {
	var out []entry
	for _, it := range f.Items {
		out = append(out, entry{key: cleanToken(it.Kind) + "@" + cleanRef(it.Ref), since: it.Since, person: PersonOnly(it.Kind)})
	}
	for _, x := range f.Findings {
		k := "w:" + cleanToken(x.Invariant) + "@" + cleanRef(x.Ref)
		if x.Tried {
			k += "!"
		}
		out = append(out, entry{key: k, since: x.Since, tried: x.Tried})
	}
	return out
}

func keySet(key string) map[string]bool {
	m := map[string]bool{}
	for _, k := range strings.Split(key, ",") {
		if k != "" {
			m[k] = true
		}
	}
	return m
}

// StuckKey names the set of stuck things in f, so a check isn't repeated
// for the same set: kinds and refs, sorted, plus which findings were
// tried.
func StuckKey(f Facts) string {
	var ks []string
	for _, e := range entries(f) {
		ks = append(ks, e.key)
	}
	slices.Sort(ks)
	return strings.Join(slices.Compact(ks), ",")
}

// KeyCovers reports whether every stuck thing of told (a StuckKey) is
// still in now (another): what was told still holds, whatever else got
// stuck or cleared since. An empty told covers nothing.
func KeyCovers(now, told string) bool {
	t := keySet(told)
	if len(t) == 0 {
		return false
	}
	n := keySet(now)
	for k := range t {
		if !n[k] {
			return false
		}
	}
	return true
}

// Due says when a check for the repository is due: now (true, now), later
// (false, the time to come back), or not at all (false, zero). With no
// check yet, a check is due when a stuck item has lasted after, or a
// watchdog finding was tried and didn't help. Once one was opened, only a
// stuck thing that wasn't in it counts, from its own since: a thing that
// only cleared never makes one due. A new thing only a person can clear
// (PersonOnly) counts too: when it is all that is new, the check is the
// rules' alone (NewPersonOnly). Never while one is open, and never sooner
// than after since the last opened.
func Due(f Facts, last Last, after time.Duration) (bool, time.Time) {
	after = ClampRecoverAfter(after)
	if last.Open {
		return false, time.Time{}
	}
	var before map[string]bool
	if !last.Opened.IsZero() {
		before = keySet(last.Key)
	}
	var at time.Time
	for _, e := range entries(f) {
		if before != nil && before[e.key] {
			continue
		}
		t := time.Time{}
		switch {
		case e.tried:
			t = f.Now
		case strings.HasPrefix(e.key, "w:") || e.since.IsZero():
			continue
		default:
			t = e.since.Add(after)
		}
		if at.IsZero() || t.Before(at) {
			at = t
		}
	}
	if at.IsZero() {
		return false, time.Time{}
	}
	if !last.Opened.IsZero() {
		if t := last.Opened.Add(after); t.After(at) {
			at = t
		}
	}
	if at.After(f.Now) {
		return false, at
	}
	return true, f.Now
}

// NewPersonOnly reports whether the stuck things of f that weren't in the
// last check (all of them, with none yet) are all things only a person can
// clear (PersonOnly), and there is at least one: then the check is the
// rules' alone, with no helper asked and no model check counted. When a
// thing a helper could help with is new too, the helper is asked as usual.
// A watchdog finding not tried yet doesn't count, as for Due: it never
// makes a check due, and once tried it is new again (its key changes). A
// new item not yet past Recover after does count: once in this check's
// key it would never be new again, so the helper sees it now.
func NewPersonOnly(f Facts, last Last) bool {
	var before map[string]bool
	if !last.Opened.IsZero() {
		before = keySet(last.Key)
	}
	n := 0
	for _, e := range entries(f) {
		if before[e.key] || strings.HasPrefix(e.key, "w:") && !e.tried {
			continue
		}
		if !e.person {
			return false
		}
		n++
	}
	return n > 0
}
