package stats

import (
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/hostconnect"
)

// heardLate gives evs (in order) with the opening of each change on another
// code host that was merged as an agent's work but not heard of as one when it
// opened: its webhook wasn't there yet, or the task was claimed later. Its
// merge says whose it is, as that is decided from all claims so far (#1617).
// An opening never heard of is taken to be the first event of the change.
// The main host's events, and evs itself, stay as they are.
func heardLate(evs []Event) []Event {
	merged := map[pullKey]Event{}
	for _, e := range evs {
		if _, _, elsewhere := hostconnect.SplitRepo(e.Repo); elsewhere && e.PR != 0 && e.Kind == events.PRMerged && strings.HasPrefix(e.Detail, "agent ") {
			merged[pullOf(e)] = e
		}
	}
	if len(merged) == 0 {
		return evs
	}
	first, opened := map[pullKey]int{}, map[pullKey]int{}
	for i, e := range evs {
		k := pullOf(e)
		if _, ok := first[k]; !ok {
			first[k] = i
		}
		if _, ok := opened[k]; !ok && e.Kind == events.PROpened {
			opened[k] = i
		}
	}
	out := make([]Event, 0, len(evs)+len(merged))
	for i, e := range evs {
		k := pullOf(e)
		m, ok := merged[k]
		at, heard := opened[k]
		switch {
		case ok && !heard && first[k] == i:
			m.ID, m.At, m.Kind, m.Title = e.ID, e.At, events.PROpened, ""
			out = append(out, m)
		case ok && heard && at == i && PersonPR(e.Event):
			e.Detail = m.Detail
			if e.Task == "" {
				e.Task = m.Task
			}
		}
		out = append(out, e)
	}
	return slices.Clip(out)
}
