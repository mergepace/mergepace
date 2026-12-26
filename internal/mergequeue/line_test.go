package mergequeue

import (
	"testing"
	"time"
)

var lineNow = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

// ago is a Since d before lineNow.
func ago(d time.Duration) time.Time { return lineNow.Add(-d) }

// Each row is a neighbour pair in the design's order: first goes before
// second, and the other way round says so too.
func TestBefore(t *testing.T) {
	t.Parallel()
	const wait = time.Hour
	rows := []struct {
		name          string
		first, second Place
		noWait        bool // the repository sets no limit (0)
	}{
		{"fix for a red main before a security fix",
			Place{Number: 9, FixMain: true, Since: ago(time.Minute)}, Place{Number: 1, Security: true, Since: ago(3 * time.Hour)}, false},
		{"security fix before one past the merge wait",
			Place{Number: 9, Security: true, Since: ago(time.Minute)}, Place{Number: 1, Since: ago(3 * time.Hour), Waiting: 9}, false},
		{"past the merge wait before one that unblocks more",
			Place{Number: 9, Since: ago(61 * time.Minute)}, Place{Number: 1, Since: ago(59 * time.Minute), Waiting: 20}, false},
		{"past the merge wait: longest first, whatever it unblocks",
			Place{Number: 9, Since: ago(3 * time.Hour)}, Place{Number: 1, Since: ago(2 * time.Hour), Waiting: 5}, false},
		{"unblocks more before waiting longer",
			Place{Number: 9, Since: ago(time.Minute), Waiting: 2}, Place{Number: 1, Since: ago(50 * time.Minute), Waiting: 1}, false},
		{"waiting longer before the lower number",
			Place{Number: 9, Since: ago(20 * time.Minute)}, Place{Number: 1, Since: ago(10 * time.Minute)}, false},
		{"same wait: the lower number",
			Place{Number: 1, Since: ago(10 * time.Minute)}, Place{Number: 9, Since: ago(10 * time.Minute)}, false},
		{"zero Since counts as longest: past the merge wait",
			Place{Number: 9}, Place{Number: 1, Since: ago(59 * time.Minute), Waiting: 20}, false},
		{"zero Since before a known one past the merge wait",
			Place{Number: 9}, Place{Number: 1, Since: ago(5 * time.Hour)}, false},
		{"no merge wait: zero Since is still longest",
			Place{Number: 9, Waiting: 1}, Place{Number: 1, Waiting: 1, Since: ago(5 * time.Hour)}, true},
	}
	for _, r := range rows {
		w := wait
		if r.noWait {
			w = 0
		}
		if got := Before(r.first, r.second, lineNow, w); got >= 0 {
			t.Errorf("%s: Before(first, second) = %d, want < 0", r.name, got)
		}
		if got := Before(r.second, r.first, lineNow, w); got <= 0 {
			t.Errorf("%s: Before(second, first) = %d, want > 0", r.name, got)
		}
	}
	if got := Before(Place{Number: 3}, Place{Number: 3}, lineNow, wait); got != 0 {
		t.Errorf("the same pull request: %d", got)
	}
}

func TestWhy(t *testing.T) {
	t.Parallel()
	const wait = time.Hour
	for _, c := range []struct {
		p    Place
		want string
	}{
		{Place{FixMain: true, Security: true}, "fixes the failing main branch"},
		{Place{Security: true, Since: ago(72 * time.Minute)}, "security fix"},
		{Place{Since: ago(72 * time.Minute), Waiting: 5}, "waited 72 min, past the 60 min limit"},
		{Place{Waiting: 5}, "waited more than 60 min"},
		{Place{Since: ago(18 * time.Minute), Waiting: 5}, "5 tasks wait for it"},
		{Place{Since: ago(18 * time.Minute), Waiting: 1}, "1 task waits for it"},
		{Place{Since: ago(18 * time.Minute)}, "waiting 18 min"},
	} {
		if got := c.p.Why(lineNow, wait); got != c.want {
			t.Errorf("%+v: %q, want %q", c.p, got, c.want)
		}
	}
}
