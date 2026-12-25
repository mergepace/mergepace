package web

import (
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/orglimits"
)

// limitGroup is some of More limits' rows under one question (Team › More
// limits), folded: Now says their values while it is closed.
type limitGroup struct {
	ID, Title, Now string
	Rows           []limitRow
	Open           bool
}

// limitGroups are the groups in the page's order, with the limits of each. A
// limit in none of them would be nowhere: TestEveryLimitHasAGroup.
var limitGroups = []struct {
	id, title string
	keys      []string
}{
	{"pace", "How fast", []string{limitMerges, limitPlanner, limitImprove}},
	{"time", "How long one task may take", []string{limitClaim, limitRun, limitRounds}},
	{"queue", "How much may wait", []string{limitFolder, limitOpenTasks, limitWaiting}},
	{"tokens", "Tokens and your plan", []string{limitBiggest, limitPlan, limitLeft}},
}

// Groups are the rows in their groups; none while they can't be read.
func (v *limitsView) Groups() []limitGroup {
	var out []limitGroup
	for _, g := range limitGroups {
		lg := limitGroup{ID: g.id, Title: g.title}
		var now []string
		for _, key := range g.keys {
			i := slices.IndexFunc(v.Rows, func(r limitRow) bool { return r.Key == key })
			if i < 0 {
				continue
			}
			row := v.Rows[i]
			lg.Rows = append(lg.Rows, row)
			lg.Open = lg.Open || key == v.Named || (v.Open && v.Res != nil && v.Res.Row == key)
			now = append(now, row.Name+": "+limitShort(row))
		}
		if len(lg.Rows) > 0 {
			lg.Now = strings.Join(now, " · ")
			out = append(out, lg)
		}
	}
	return out
}

// limitShort is a row's value beside its name, without the words the name
// already has: "Merges an hour: 30", "Longest run: 180 minutes".
func limitShort(r limitRow) string {
	switch {
	case r.Form != nil || r.Value == 0:
		return r.Text
	case strings.Contains(r.Text, " minutes"):
		return orglimits.Thousands(r.Value) + " minutes"
	}
	return orglimits.Thousands(r.Value)
}
