package mergequeue

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// GatherLimit is how long after the last planned check a gather waits for
// the checks that haven't finished (#932): then the train leaves with what
// is ready, so merging never waits without end.
const GatherLimit = time.Minute

// Gather is a repository's first train after merging starts again (#932):
// the pull requests a stop held are checked again one by one, and one train
// takes those that are ready, instead of the first two checked. Waiting are
// the planned checks that haven't run yet; Until is the limit, GatherLimit
// after the last planned check. The zero Gather gathers nothing.
type Gather struct {
	Planned int
	Waiting []int
	Until   time.Time
}

// StartGather is the gather for prs, whose last check is planned at last.
// Fewer than two pull requests gather nothing: one merges on its own, as
// before.
func StartGather(prs []int, last time.Time) Gather {
	w := slices.Clone(prs)
	slices.Sort(w)
	w = slices.Compact(w)
	if len(w) < 2 {
		return Gather{}
	}
	return Gather{Planned: len(w), Waiting: w, Until: last.Add(GatherLimit)}
}

// Checked is g once pr's check finished, ready or not.
func (g Gather) Checked(pr int) Gather {
	if i, found := slices.BinarySearch(g.Waiting, pr); found {
		g.Waiting = slices.Delete(slices.Clone(g.Waiting), i, i+1)
	}
	return g
}

// On says whether g still gathers at now: some planned check hasn't run and
// the limit hasn't passed.
func (g Gather) On(now time.Time) bool {
	return len(g.Waiting) > 0 && now.Before(g.Until)
}

// Holds says whether a train waits at now with ready pull requests ready,
// at most size in one train: while g gathers and fewer than size are ready.
// A size below 2 counts as 2: a train never takes fewer.
func (g Gather) Holds(ready, size int, now time.Time) bool {
	return g.On(now) && ready < max(size, 2)
}

// Why is the gather in words, for the pull requests it holds.
func (g Gather) Why() string {
	return fmt.Sprintf("Merging starts again: checking %d pull requests, then one train takes those that are ready.", g.Planned)
}

// gathersMax bounds the repositories Gathers remembers at once.
const gathersMax = 20000

// Gathers is one server copy's gathers, one per repository (keyed by its
// name, case ignored), safe for use by many checks at once. It is memory
// only: a copy that doesn't know a repository's gather (a restart, another
// copy) builds trains as without one, with the first two ready, so a lost
// gather never holds merging longer. At most gathersMax are kept: past
// that, ended ones go first, then any.
type Gathers struct {
	mu   sync.Mutex
	kept map[string]gatherKept
}

// gatherKept is a repository's gather and whether a pull request it held
// was already sent to be checked again at its limit (Gathers.Hold).
type gatherKept struct {
	g        Gather
	backstop bool
}

// Start starts repo's gather for prs, whose last check is planned at last.
// A gather still on at now keeps the pull requests it waits for.
func (gs *Gathers) Start(repo string, prs []int, last, now time.Time) {
	k := strings.ToLower(repo)
	gs.mu.Lock()
	defer gs.mu.Unlock()
	if old, ok := gs.kept[k]; ok && old.g.On(now) {
		prs = append(slices.Clone(prs), old.g.Waiting...)
	}
	g := StartGather(prs, last)
	if g.Planned == 0 {
		delete(gs.kept, k)
		return
	}
	if gs.kept == nil {
		gs.kept = map[string]gatherKept{}
	}
	if _, ok := gs.kept[k]; !ok && len(gs.kept) >= gathersMax {
		gs.dropLocked(now)
	}
	gs.kept[k] = gatherKept{g: g}
}

// dropLocked makes room for one more: every gather past its limit goes,
// and if none was, any one.
func (gs *Gathers) dropLocked(now time.Time) {
	for k, v := range gs.kept {
		if !now.Before(v.g.Until) {
			delete(gs.kept, k)
		}
	}
	for k := range gs.kept {
		if len(gs.kept) < gathersMax {
			return
		}
		delete(gs.kept, k)
	}
}

// Get is repo's gather, if one was started and not ended.
func (gs *Gathers) Get(repo string) (Gather, bool) {
	gs.mu.Lock()
	defer gs.mu.Unlock()
	v, ok := gs.kept[strings.ToLower(repo)]
	return v.g, ok
}

// End ends repo's gather: its train was built, or it has nothing left to
// wait for.
func (gs *Gathers) End(repo string) {
	gs.mu.Lock()
	delete(gs.kept, strings.ToLower(repo))
	gs.mu.Unlock()
}

// Checked notes that pr's check in repo finished, and is repo's gather
// after it.
func (gs *Gathers) Checked(repo string, pr int) (Gather, bool) {
	k := strings.ToLower(repo)
	gs.mu.Lock()
	defer gs.mu.Unlock()
	v, ok := gs.kept[k]
	if ok {
		v.g = v.g.Checked(pr)
		gs.kept[k] = v
	}
	return v.g, ok
}

// Holds says whether repo's gather holds its next train at now with ready
// pull requests ready, at most size in one train (Gather.Holds). A gather
// that holds nothing any more ends here.
func (gs *Gathers) Holds(repo string, ready, size int, now time.Time) bool {
	k := strings.ToLower(repo)
	gs.mu.Lock()
	defer gs.mu.Unlock()
	v, ok := gs.kept[k]
	if !ok {
		return false
	}
	if v.g.Holds(ready, size, now) {
		return true
	}
	delete(gs.kept, k)
	return false
}

// Hold is repo's gather while it is on at now, for a pull request ready for
// its train; again is when that pull request is checked again: the gather's
// limit for the first one held, zero for the rest (whichever check comes at
// the limit builds the train). A gather that is no longer on ends here.
func (gs *Gathers) Hold(repo string, now time.Time) (g Gather, again time.Time, ok bool) {
	k := strings.ToLower(repo)
	gs.mu.Lock()
	defer gs.mu.Unlock()
	v, ok := gs.kept[k]
	if !ok {
		return Gather{}, time.Time{}, false
	}
	if !v.g.On(now) {
		delete(gs.kept, k)
		return Gather{}, time.Time{}, false
	}
	if !v.backstop {
		v.backstop = true
		gs.kept[k] = v
		again = v.g.Until
	}
	return v.g, again, true
}
