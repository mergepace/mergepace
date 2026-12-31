package dispatch

import (
	"testing"
	"time"
)

// improverFacts is base() with the improver on, a launcher for it and a
// pull request merged an hour ago, the improver's last start 7 hours ago.
func improverFacts(level string) Facts {
	f := base()
	f.Launchers[RoleImprover] = 1
	f.ImproverLevel = level
	f.ImproverLast = ago(7 * time.Hour)
	f.ImproverMergedAt = ago(time.Hour)
	return f
}

func improverStarts(d Decision) int {
	n := 0
	for _, s := range d.Starts {
		if s.Rule == RuleImprover {
			if s.Role != RoleImprover {
				return -1
			}
			n++
		}
	}
	return n
}

// Rule 7a: the period has passed and a pull request merged since the last
// start; each period passes on its own length.
func TestImproverStartsAfterItsPeriod(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		level string
		last  time.Duration
		want  int
	}{
		{"every 6 hours, 7 hours since", "every_6h", 7 * time.Hour, 1},
		{"every 6 hours, 5 hours since", "every_6h", 5 * time.Hour, 0},
		{"daily, 7 hours since", "daily", 7 * time.Hour, 0},
		{"daily, 25 hours since", "daily", 25 * time.Hour, 1},
		{"off", "off", 25 * time.Hour, 0},
		{"a value it can't read", "hourly", 25 * time.Hour, 0},
	} {
		f := improverFacts(c.level)
		f.ImproverLast = ago(c.last)
		f.ImproverMergedAt = ago(time.Hour)
		if c.last < time.Hour {
			f.ImproverMergedAt = ago(c.last / 2)
		}
		if got := improverStarts(Decide(f)); got != c.want {
			t.Errorf("%s: %d improver starts, want %d", c.name, got, c.want)
		}
	}
}

// Nothing merged and nothing stuck since the last start: none starts, and
// it isn't a hold. A merge, or a Stuck now item, since it starts one; a
// merge before it doesn't count; it never ran: any activity counts.
func TestImproverNeedsActivity(t *testing.T) {
	t.Parallel()
	f := improverFacts("every_6h")
	f.ImproverMergedAt = ago(8 * time.Hour) // before the last start
	d := Decide(f)
	if improverStarts(d) != 0 || heldHas(d, "improver") {
		t.Fatalf("no activity: %+v, held %+v", d.Starts, d.Held)
	}
	f.ImproverStuckAt = ago(30 * time.Minute)
	if improverStarts(Decide(f)) != 1 {
		t.Fatalf("a Stuck now item since: want one improver")
	}
	f = improverFacts("daily")
	f.ImproverLast, f.ImproverMergedAt = time.Time{}, time.Time{}
	if improverStarts(Decide(f)) != 0 {
		t.Fatalf("never ran and nothing happened: want none")
	}
	f.ImproverMergedAt = ago(time.Hour)
	if improverStarts(Decide(f)) != 1 {
		t.Fatalf("never ran and a merge: want one")
	}
}

// Nothing starts while main is broken.
func TestImproverWaitsForMain(t *testing.T) {
	t.Parallel()
	f := improverFacts("every_6h")
	f.MainRed = true
	if got := improverStarts(Decide(f)); got != 0 {
		t.Fatalf("%d improver starts while main is broken", got)
	}
}

// A start found in the records counts as the last start (a restart never
// repeats one), and one still working holds the next with a plain hold.
func TestImproverFromStartRecords(t *testing.T) {
	t.Parallel()
	f := improverFacts("every_6h")
	f.ImproverLast = time.Time{}
	f.Starts = []Start{{ID: "s-1", Role: RoleImprover, Rule: RuleImprover, At: ago(2 * time.Hour), CalledIn: true, LastSeen: ago(time.Hour), Ended: true}}
	d := Decide(f)
	if improverStarts(d) != 0 {
		t.Fatalf("started again 2 hours after a start: %+v", d.Starts)
	}
	f.Starts[0].At, f.Starts[0].Ended = ago(7*time.Hour), false
	f.Starts[0].LastSeen = ago(time.Minute)
	d = Decide(f)
	if improverStarts(d) != 0 || !heldHas(d, "An improver is already working") {
		t.Fatalf("one still working: %+v, held %+v", d.Starts, d.Held)
	}
	f.Starts[0].Ended = true
	if improverStarts(Decide(f)) != 1 {
		t.Fatalf("the earlier one ended: want one")
	}
}

// improver_daily caps the starts in a day, with a hold that says so.
func TestImproverDailyCap(t *testing.T) {
	t.Parallel()
	f := improverFacts("every_6h")
	f.ImproverDaily = 2
	f.ImproverLast = time.Time{}
	f.Starts = []Start{
		{ID: "s-1", Role: RoleImprover, Rule: RuleImprover, At: ago(20 * time.Hour), Ended: true},
		{ID: "s-2", Role: RoleImprover, Rule: RuleImprover, At: ago(8 * time.Hour), Ended: true},
	}
	d := Decide(f)
	if improverStarts(d) != 0 || !heldHas(d, "2 improver starts were made today (the most a day is 2)") {
		t.Fatalf("at the cap: %+v, held %+v", d.Starts, d.Held)
	}
	f.ImproverDaily = 3
	if improverStarts(Decide(f)) != 1 {
		t.Fatalf("under the cap: want one")
	}
	f.ImproverDaily = 0 // not set: the default, 4
	if improverStarts(Decide(f)) != 1 {
		t.Fatalf("default cap: want one")
	}
}

// Holds say why none started: no launcher, unread facts, the day's budget.
// The improver is new work: finishing work starts first, and a used-up
// budget holds it.
func TestImproverHolds(t *testing.T) {
	t.Parallel()
	f := improverFacts("daily")
	f.ImproverLast = ago(30 * time.Hour)
	f.Launchers = map[Role]int{RoleBuilder: 1, RoleReviewer: 1}
	d := Decide(f)
	if improverStarts(d) != 0 || !heldHas(d, NoImproverWhy) {
		t.Fatalf("no launcher: %+v, held %+v", d.Starts, d.Held)
	}
	f = improverFacts("daily")
	f.ImproverLast = ago(30 * time.Hour)
	f.ImproverUnread = true
	d = Decide(f)
	if improverStarts(d) != 0 || !heldHas(d, "Couldn't read what happened since the last improver run") {
		t.Fatalf("unread: %+v, held %+v", d.Starts, d.Held)
	}
	f = improverFacts("daily")
	f.ImproverLast = ago(30 * time.Hour)
	f.StartsToday = f.Budget - 1
	f.ReadyToMerge = []PRHead{{PR: 8, Head: "bbb"}}
	d = Decide(f)
	if len(d.Starts) != 1 || d.Starts[0].Rule != RuleMerge || !heldHas(d, "agent starts of the last 24 hours are used") {
		t.Fatalf("budget for one: %+v, held %+v", d.Starts, d.Held)
	}
}
