package web

import (
	"testing"
	"time"
)

// #9: "Biggest wait" is the usual wait of one task, never the part's
// total, and never more than the days the table counts.
func TestOrgBiggestWaitIsUsualWait(t *testing.T) {
	t.Parallel()
	week := int64(orgStatsDays) * 86400
	for _, c := range []struct {
		name string
		part statsPart
		want string
	}{
		{"average of 40 tasks", statsPart{Name: "Waiting for an agent", Seconds: 80 * 86400, Started: 40, AverageSeconds: 2 * 86400}, "An agent, 2 days"},
		{"never over the days counted", statsPart{Name: "Waiting for an agent", Seconds: 80 * 86400, Started: 1, AverageSeconds: 80 * 86400}, "An agent, 7 days"},
		{"nothing started keeps the total", statsPart{Name: "Tests", Seconds: 3 * 3600}, "Tests, 3 h"},
	} {
		got := orgRepoStats{has: true, biggest: &c.part}.cell()
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		if s := c.part.usualSeconds(orgStatsDays); s > week {
			t.Errorf("%s: %d s is over a week", c.name, s)
		}
	}
}

// #9: the page's time is that of the numbers it shows: a repository with
// no numbers doesn't hold it back.
func TestOrgPageUpdatedIgnoresRowsWithoutNumbers(t *testing.T) {
	t.Parallel()
	o := newWebTest(t)
	now := o.App.Now()
	rows := make([]orgBuilt, 2)
	rows[0].row.Name, rows[1].row.Name = "acme/app", "acme/quiet"
	rows[0].row.hasData, rows[0].at = true, now.Add(-time.Minute)
	rows[1].at = now.Add(-5 * time.Hour) // no numbers, saved long ago
	d := o.App.orgPageOf([]string{"acme/app", "acme/quiet"}, rows, orgReads{})
	if want := now.Add(-time.Minute); !d.Updated.Equal(want) {
		t.Errorf("updated %v, want %v (the row with numbers)", d.Updated, want)
	}
}
