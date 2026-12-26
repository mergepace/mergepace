package weakspot

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// Reason is why a spot opens a task, or doesn't.
type Reason string

const (
	// SharedBy3: seen in SharedBy workspaces or more.
	SharedBy3 Reason = "shared"
	// OwnWorkspace: seen OwnTimes in a workspace of the operator's own.
	OwnWorkspace Reason = "own"
	// Private: neither. It stays on the operator's page.
	Private Reason = "private"
)

// Tally is how often something happened, out of how often it could have.
type Tally struct{ Count, Chances int }

// Found is one weak spot of the last Window whole days.
type Found struct {
	Spot       Spot
	Workspaces int // settled ones, and the operator's own
	Tally      Tally
	Lost       time.Duration
	Why        Reason
	// Types are the types of repository SharedBy of the workspaces have.
	Types []string
	// Versions are the server's versions it was counted on, sorted.
	Versions []string
	// Proposal: the fix changes a default or loosens a rule, so a person
	// decides (design, "What waits for the operator").
	Proposal bool
}

// Task says whether f opens a task by itself.
func (f Found) Task() bool { return f.Why != Private }

// proposal says whether a kind always waits for a person.
func proposal(k Kind) bool { return k == WrongDefault || k == NeedlessHold }

type seen struct {
	settled, own map[string]int // workspace → count
	types        map[string]map[string]bool
	versions     map[string]bool
	tally        Tally
	lost         time.Duration
}

// Decide finds the weak spots in days: those of the last Window whole days
// before now's, the most costly first. A count of 0, and one Known doesn't
// know, says nothing.
func Decide(days []Day, now time.Time) []Found {
	to := Today(now)
	from := to.AddDate(0, 0, -Window)
	by := map[Spot]*seen{}
	for _, d := range days {
		if d.Date.Before(from) || !d.Date.Before(to) || !Known(d.Spot) {
			continue
		}
		s := by[d.Spot]
		if s == nil {
			s = &seen{settled: map[string]int{}, own: map[string]int{}, types: map[string]map[string]bool{}, versions: map[string]bool{}}
			by[d.Spot] = s
		}
		s.tally.Chances += d.Chances
		if d.Count > 0 {
			s.add(d)
		}
	}
	var out []Found
	for spot, s := range by {
		if s.tally.Count == 0 {
			continue
		}
		f := Found{Spot: spot, Workspaces: len(s.settled), Tally: s.tally, Lost: s.lost, Why: s.why(spot), Proposal: proposal(spot.Kind),
			Types: s.shared(), Versions: sortedKeys(s.versions)}
		if spot.Kind == WrongDefault && (f.Why != SharedBy3 || !half(by, spot)) {
			continue // one team's choice says nothing about a default
		}
		out = append(out, f)
	}
	return costlyFirst(out)
}

func costlyFirst(found []Found) []Found {
	slices.SortFunc(found, func(a, b Found) int {
		return cmp.Or(cmp.Compare(b.cost(), a.cost()), cmp.Compare(a.Spot.Kind, b.Spot.Kind), cmp.Compare(a.Spot.What, b.Spot.What))
	})
	return found
}

func (s *seen) add(d Day) {
	s.tally.Count += d.Count
	s.lost += d.Lost
	if d.Version != "" {
		s.versions[d.Version] = true
	}
	if d.Own {
		s.own[d.Workspace] += d.Count
	}
	if d.New && !d.Own {
		return
	}
	s.settled[d.Workspace] += d.Count
	for _, t := range d.Types {
		if s.types[t] == nil {
			s.types[t] = map[string]bool{}
		}
		s.types[t][d.Workspace] = true
	}
}

func (s *seen) why(spot Spot) Reason {
	if len(s.settled) >= SharedBy {
		return SharedBy3
	}
	for _, n := range s.own {
		if n >= OwnTimes && spot.Kind != WrongDefault {
			return OwnWorkspace
		}
	}
	return Private
}

func (s *seen) shared() []string {
	var out []string
	for t, ws := range s.types {
		if len(ws) >= SharedBy {
			out = append(out, t)
		}
	}
	slices.Sort(out)
	return out
}

// half says whether half or more of the workspaces that moved spot's
// setting moved it spot's way.
func half(by map[Spot]*seen, spot Spot) bool {
	name, _, _ := strings.Cut(spot.What, " ")
	all := map[string]bool{}
	for o, s := range by {
		if n, _, _ := strings.Cut(o.What, " "); o.Kind == WrongDefault && n == name {
			for ws := range s.settled {
				all[ws] = true
			}
		}
	}
	return 2*len(by[spot].settled) >= len(all)
}

// cost puts spots in order: the workspaces it is in times the time lost.
func (f Found) cost() time.Duration {
	return time.Duration(max(f.Workspaces, 1)) * max(f.Lost, time.Duration(f.Tally.Count)*perCount)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// Under is what a worse version made worse, and any other spot itself: the
// two are one problem, so they share a task.
func Under(s Spot) Spot {
	if s.Kind != WorseRelease {
		return s
	}
	k, w, _ := strings.Cut(s.What, " ")
	return Spot{Kind(k), w}
}

// Due is the found spots that open a task, one for each problem: a worse
// version says more than the count it made worse.
func Due(found []Found) []Found {
	worse := map[Spot]bool{}
	for _, f := range found {
		if f.Task() && f.Spot.Kind == WorseRelease {
			worse[Under(f.Spot)] = true
		}
	}
	var out []Found
	for _, f := range found {
		if f.Task() && !worse[f.Spot] {
			out = append(out, f)
		}
	}
	return out
}

// Pick is the spots that get a task now, in found's order: at most PerDay a
// day with openedToday opened already, and MostOpen open at once.
func Pick(found []Found, openedToday, open int) []Found {
	room := min(PerDay-openedToday, MostOpen-open)
	var out []Found
	for _, f := range found {
		if len(out) >= room {
			break
		}
		if f.Task() {
			out = append(out, f)
		}
	}
	return out
}

// Result is whether a fix helped.
type Result string

const (
	Helped    Result = "helped"
	NoChange  Result = "no_change"
	TooLittle Result = "too_little"
)

// Verdict compares the CheckDays before a task with those after its fix
// went live, as a share of the times it could have happened: it helped when
// the share is lower by half or more.
func Verdict(before, after Tally) Result {
	if before.Chances < MinChances || after.Chances < MinChances || before.Count == 0 {
		return TooLittle
	}
	// after/afterChances <= before/beforeChances / 2, without rounding.
	if 2*after.Count*before.Chances <= before.Count*after.Chances {
		return Helped
	}
	return NoChange
}

// Down is by how many percent the share fell, 0 when it didn't.
func Down(before, after Tally) int {
	if before.Count == 0 || before.Chances == 0 || after.Chances == 0 {
		return 0
	}
	return max(0, 100-100*after.Count*before.Chances/(before.Count*after.Chances))
}
