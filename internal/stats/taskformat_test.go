package stats

import "testing"

func TestFirstCheckLine(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name        string
		cur, before FirstChecks
		want        string
	}{
		{"none", FirstChecks{}, FirstChecks{Passed: 3}, ""},
		{"few: the count, no percentage", FirstChecks{Passed: 3, Failed: 2}, FirstChecks{}, "3 of 5 new tasks passed the check on the first try."},
		{"one", FirstChecks{Passed: 1}, FirstChecks{}, "1 of 1 new task passed the check on the first try."},
		{"19 is still a count", FirstChecks{Passed: 19}, FirstChecks{}, "19 of 19 new tasks passed the check on the first try."},
		{"20 gets a percentage", FirstChecks{Passed: 15, Failed: 5}, FirstChecks{}, "15 of 20 new tasks (75%) passed the check on the first try."},
		{"with the period before", FirstChecks{Passed: 15, Failed: 5}, FirstChecks{Passed: 4, Failed: 4},
			"15 of 20 new tasks (75%) passed the check on the first try (the 7 days before: 4 of 8 new tasks)."},
	} {
		if got := FirstCheckLine(c.cur, c.before, "the 7 days before"); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}
