// Package limitgroups puts Team's other limits (More limits) in a few groups,
// each a fold that says its values while it is closed.
package limitgroups

import (
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/orglimits"
)

// Row is one limit: its key, its name and its value in words. Value is the
// number, when it is one.
type Row struct {
	Key, Name, Text string
	Value           int
}

// Group is some of the limits under one question. Now says their values
// ("Merges an hour: 30 · Planner starts a day: 20").
type Group struct {
	ID, Title, Now string
	Keys           []string
}

// all are the groups in the page's order.
var all = []Group{
	{ID: "pace", Title: "How fast", Keys: []string{"merges_per_hour", "planner_daily", "improver_daily"}},
	{ID: "time", Title: "How long one task may take", Keys: []string{"claim_minutes", "run_minutes", "review_rounds"}},
	{ID: "queue", Title: "How much may wait", Keys: []string{"max_open_per_folder", "max_open_tasks", "max_waiting"}},
	{ID: "tokens", Title: "Tokens and your plan", Keys: []string{"biggest_task", "plan_limit", "use_leftover"}},
}

// Of is rows in their groups, in the groups' order; a group with none of them
// is left out. A row no group names comes last, in a group of its own, so
// none is ever missing from the page.
func Of(rows []Row) []Group {
	var out []Group
	left := slices.Clone(rows)
	take := func(g Group) {
		var now, keys []string
		for _, key := range g.Keys {
			i := slices.IndexFunc(left, func(r Row) bool { return r.Key == key })
			if i < 0 {
				continue
			}
			keys, now = append(keys, key), append(now, left[i].Name+": "+short(left[i]))
			left = slices.Delete(left, i, i+1)
		}
		if len(keys) > 0 {
			out = append(out, Group{ID: g.ID, Title: g.Title, Now: strings.Join(now, " · "), Keys: keys})
		}
	}
	for _, g := range all {
		take(g)
	}
	other := Group{ID: "other", Title: "Other"}
	for _, r := range left {
		other.Keys = append(other.Keys, r.Key)
	}
	take(other)
	return out
}

// short is a value beside its name, without the words the name already has:
// "Merges an hour: 30", "Longest run: 180 minutes".
func short(r Row) string {
	switch {
	case r.Value == 0:
		return r.Text
	case strings.Contains(r.Text, " minutes"):
		return orglimits.Thousands(r.Value) + " minutes"
	}
	return orglimits.Thousands(r.Value)
}
