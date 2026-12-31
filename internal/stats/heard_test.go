package stats

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
)

// A change on another host that merged as an agent's work counts as one, also
// when its opening wasn't heard of or was taken for a person's; a person's
// never does, and the main host's are counted as before (#1617).
func TestAgentsMergesHeardLate(t *testing.T) {
	t.Parallel()
	const there = "forge.example:acme/web"
	for name, tc := range map[string]struct {
		repo, opened, merged string
		counts               bool
		start                int // the minute it opened
	}{
		"heard as an agent's":        {there, "agent x", "agent x", true, 2},
		"opening not heard":          {there, "", "agent x", true, 4},
		"taken for a person's":       {there, "person x", "agent x", true, 2},
		"a person's":                 {there, "person x", "person x", false, 0},
		"a person's, not heard":      {there, "", "person x", false, 0},
		"no mark, not heard":         {there, "", "x", false, 0},
		"main host, not heard":       {"acme/web", "", "agent x", false, 0},
		"main host, taken for one's": {"acme/web", "person x", "agent x", false, 0},
	} {
		f := &fixture{}
		f.add(1, events.ClaimGranted, 0, "mp-5", "")
		if tc.opened != "" {
			task := ""
			if strings.HasPrefix(tc.opened, "agent") {
				task = "mp-5"
			}
			f.add(2, events.PROpened, 7, task, tc.opened)
		}
		f.add(4, events.CIPassed, 7, "", "tests").add(9, events.PRMerged, 7, "mp-5", tc.merged)
		for i := range f.evs {
			f.evs[i].Repo = tc.repo
		}
		f.evs[0].Agent = "octo/b1"
		rows := Compute(tc.repo, f.evs, nil, nil, at(20)).Pulls
		if !tc.counts {
			if len(rows) != 0 {
				t.Errorf("%s: counted %+v", name, rows)
			}
			continue
		}
		if len(rows) != 1 || rows[0].Outcome != OutcomeMerged || !rows[0].Ended.Equal(at(9)) || !rows[0].Opened.Equal(at(tc.start)) || rows[0].Agent != "octo/b1" || rows[0].Task != "mp-5" {
			t.Errorf("%s: %+v", name, rows)
		}
	}
}
