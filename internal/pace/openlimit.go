package pace

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// The open pull request limit: how many agent pull requests may be open
// at once, whatever "Fewest agents at once" says. The merge pace only
// limits agents; builders could still open pull requests on top of a
// backlog that isn't clearing. Every open agent pull request counts,
// reviewed or not, except those set aside for a person (OpenLimit.WithWaiting).
const (
	// LandHours is how many hours of merging the open pull requests may be:
	// the limit is the merges an hour times this.
	LandHours = 2
	// MinOpenLimit is the fewest open pull requests the limit ever is.
	MinOpenLimit = 2
	// UnknownOpenFactor times "Most agents at once" is the limit until the
	// merges an hour are known (fewer than MinMerges in MergeWindow).
	UnknownOpenFactor = 3
	// MinLandHours is the shortest median time to merge the capacity
	// estimate trusts, so one very fast week doesn't open the limit wide.
	MinLandHours = 0.25
)

// OpenLimit says how many agent pull requests may be open, and whether
// that is reached.
type OpenLimit struct {
	// Limit is the most open pull requests; no new work starts at or over it.
	Limit int
	// PerHour is the merges an hour the limit comes from; 0 while it isn't
	// known (Limit is then UnknownOpenFactor times the most agents).
	PerHour float64
	// Open is how many agent pull requests are open now.
	Open int
	// Waiting lists the open pull requests set aside for a person (they
	// hold no files and no agent can move them). They are not in Open.
	Waiting []int
}

// WithWaiting is o without the pull requests in waiting: those wait for a
// person, so they don't count toward the limit. Open drops by their number
// and the Hold names them. o is not changed.
func (o OpenLimit) WithWaiting(waiting []int) OpenLimit {
	if len(waiting) == 0 {
		return o
	}
	o.Waiting = append([]int(nil), waiting...)
	slices.Sort(o.Waiting)
	o.Open = max(0, o.Open-len(o.Waiting))
	return o
}

// waitingNote names the pull requests that wait for a person, or "".
func (o OpenLimit) waitingNote() string {
	if len(o.Waiting) == 0 {
		return ""
	}
	refs := make([]string, len(o.Waiting))
	for i, n := range o.Waiting {
		refs[i] = "#" + strconv.Itoa(n)
	}
	return fmt.Sprintf(" %d more wait for a person and don't count: %s.", len(o.Waiting), strings.Join(refs, ", "))
}

// Reached is true when no new build task may be handed out.
func (o OpenLimit) Reached() bool { return o.Limit > 0 && o.Open >= o.Limit }

// Hold is the sentence for a hold or an answer while Reached: plain words,
// a full sentence.
func (o OpenLimit) Hold() string {
	if o.PerHour <= 0 {
		return fmt.Sprintf("Too many pull requests are open: %d, and %d is the most until Mergepace has seen enough merges to know how many can land. New work waits until fewer are open.", o.Open, o.Limit) + o.waitingNote()
	}
	return fmt.Sprintf("Landing is the limit: %d pull requests open, about %d can merge in %d hours. New work waits until fewer are open.", o.Open, o.Limit, LandHours) + o.waitingNote()
}

// OpenLimitOf works out the limit from the signals: the merge ceiling's
// merges an hour when it is known, else the merges of the last
// MergeWindow divided by its hours (at least MinMerges of them), or, when
// faster, what the median time to merge allows (MergeHours), else
// UnknownOpenFactor times l.Max.
func OpenLimitOf(s Signals, l Limits) OpenLimit {
	o := OpenLimit{Open: s.OpenPulls}
	switch {
	case s.Merge != nil && s.Merge.PerHour > 0:
		o.PerHour = s.Merge.PerHour
	case s.Merges >= MinMerges:
		o.PerHour = float64(s.Merges) / MergeWindow.Hours()
		// The week's average counts nights and idle hours: it says how busy
		// the repository was, not how fast it can land. When the median time
		// to merge is known, pull requests can land at least that fast, one
		// after another, so a quiet week doesn't keep the limit low.
		if s.MergeHours > 0 {
			capacity := 1 / max(s.MergeHours, MinLandHours)
			if capacity > o.PerHour {
				o.PerHour = capacity
				// Never wider than the unknown-pace limit: the estimate is a
				// guess, the measured average is not.
				o.Limit = min(int(math.Floor(capacity*LandHours)), max(MinOpenLimit, UnknownOpenFactor*max(1, l.Max)))
				o.Limit = max(o.Limit, MinOpenLimit, int(math.Floor(float64(s.Merges)/MergeWindow.Hours()*LandHours)))
				return o
			}
		}
	}
	if o.PerHour <= 0 {
		o.Limit = max(MinOpenLimit, UnknownOpenFactor*max(1, l.Max))
		return o
	}
	o.Limit = max(MinOpenLimit, int(math.Floor(o.PerHour*LandHours)))
	return o
}
