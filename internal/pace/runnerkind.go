package pace

import (
	"slices"
	"strings"
	"time"
)

const (
	// BlockedAfter is how long jobs of one kind of runner must have waited
	// before the kind counts as blocked.
	BlockedAfter = 30 * time.Minute
	// BlockedMin is how many such jobs it takes: fewer is a short line.
	BlockedMin = 3
)

// Blocked is one kind of runner that nothing serves: Jobs jobs that ask for
// it have waited since Since, and none of its kind started in BlockedAfter
// while jobs of other kinds did.
type Blocked struct {
	// Kind is the kind's labels, as JobWait.Kind has them.
	Kind string
	Jobs int
	// Since is when the oldest of those jobs was queued.
	Since time.Time
}

// Labels is the kind's labels, one per name, for words on screen.
func (b Blocked) Labels() []string { return strings.Split(b.Kind, ",") }

// BlockedKinds lists the kinds of runner that nothing serves, the longest
// waiting first, from the jobs alone (the saved job times: no call). A kind
// counts when BlockedMin or more of its jobs have waited BlockedAfter or
// more, none of its kind started in BlockedAfter, and a job of another kind
// did start then (so CI itself runs). A job with no labels has no known
// kind and never counts: a host that sends none says nothing here. A long
// line behind a busy machine of the same kind is no block, as jobs of that
// kind keep starting.
func BlockedKinds(jobs []JobWait, now time.Time) []Blocked {
	waiting := map[string]*Blocked{}
	served := map[string]bool{}
	anyStarted := false
	for _, j := range jobs {
		if j.Created.IsZero() {
			continue
		}
		if !j.Started.IsZero() {
			if now.Sub(j.Started) <= BlockedAfter {
				anyStarted = true
				served[j.Kind] = true
			}
			continue
		}
		if j.Kind == "" || now.Sub(j.Created) < BlockedAfter {
			continue
		}
		b := waiting[j.Kind]
		if b == nil {
			b = &Blocked{Kind: j.Kind, Since: j.Created}
			waiting[j.Kind] = b
		}
		b.Jobs++
		if j.Created.Before(b.Since) {
			b.Since = j.Created
		}
	}
	if !anyStarted {
		return nil
	}
	var out []Blocked
	for kind, b := range waiting {
		if b.Jobs >= BlockedMin && !served[kind] {
			out = append(out, *b)
		}
	}
	slices.SortFunc(out, func(a, b Blocked) int {
		if c := a.Since.Compare(b.Since); c != 0 {
			return c
		}
		return strings.Compare(a.Kind, b.Kind)
	})
	return out
}
