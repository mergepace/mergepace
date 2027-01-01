package sim

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// feed runs the checker over minutes rounds of one repository, one a
// minute, each round given by f (the minute since the start).
func feed(c *checker, minutes int, f func(m int) (watched, int, []string, stopAnswer)) {
	for m := 1; m <= minutes; m++ {
		now := simStart.Add(time.Duration(m) * time.Minute)
		w, running, held, stop := f(m)
		if stop.stopped {
			stop.at = now
		}
		c.round("acme/app", now, w, running, held, stop)
	}
}

func TestCheckerReadyWorkWaiting(t *testing.T) {
	t.Parallel()
	c := newChecker()
	feed(c, 40, func(m int) (watched, int, []string, stopAnswer) { return watched{ready: 3}, 0, nil, stopAnswer{} })
	if len(c.found) != 1 || !strings.Contains(c.found[0].what, "ready work waited") {
		t.Fatalf("found %v", c.found)
	}
	f := c.found[0]
	// The break is seen at minute 16, so 16 rounds came before it.
	if len(f.before) != 16 || len(f.after) != timelineAround {
		t.Errorf("timeline of %d rounds before and %d after, want 16 and %d", len(f.before), len(f.after), timelineAround)
	}
	if !strings.Contains(f.String(), "the break was seen here") {
		t.Errorf("the failure doesn't mark the break:\n%s", f)
	}

	// An agent running, a held reason, or work that goes away: no stall.
	for name, f := range map[string]func(m int) (watched, int, []string, stopAnswer){
		"agent running": func(int) (watched, int, []string, stopAnswer) { return watched{ready: 3}, 1, nil, stopAnswer{} },
		"held": func(int) (watched, int, []string, stopAnswer) {
			return watched{ready: 3}, 0, []string{"paused"}, stopAnswer{}
		},
		"budget": func(int) (watched, int, []string, stopAnswer) {
			return watched{ready: 3, hostLimited: true}, 0, nil, stopAnswer{}
		},
		"waits briefly": func(m int) (watched, int, []string, stopAnswer) {
			return watched{ready: 3}, map[bool]int{true: 0, false: 1}[m%10 < 5], nil, stopAnswer{}
		},
	} {
		c := newChecker()
		feed(c, 60, f)
		if len(c.found) != 0 {
			t.Errorf("%s: %v", name, c.found)
		}
	}
}

func TestCheckerApprovedPullRequestNotMerged(t *testing.T) {
	t.Parallel()
	ready := func(int) (watched, int, []string, stopAnswer) {
		return watched{approvedPR: []int{7}}, 1, nil, stopAnswer{}
	}
	c := newChecker()
	feed(c, 30, ready)
	if len(c.found) != 1 || !strings.Contains(c.found[0].what, "#7 is green and approved") {
		t.Fatalf("found %v", c.found)
	}
	// Merged in time: it leaves the list.
	c = newChecker()
	feed(c, 40, func(m int) (watched, int, []string, stopAnswer) {
		if m < 10 {
			return watched{approvedPR: []int{7}}, 1, nil, stopAnswer{}
		}
		return watched{}, 1, nil, stopAnswer{}
	})
	if len(c.found) != 0 {
		t.Errorf("merged pull request: %v", c.found)
	}
	// Named reasons: main red, a stop, a held reason.
	for name, f := range map[string]func(int) (watched, int, []string, stopAnswer){
		"main red": func(int) (watched, int, []string, stopAnswer) {
			return watched{approvedPR: []int{7}, mainRed: true}, 1, nil, stopAnswer{}
		},
		"held, naming it": func(int) (watched, int, []string, stopAnswer) {
			return watched{approvedPR: []int{7}, heldPR: []int{7}}, 1, []string{"merge_limit"}, stopAnswer{}
		},
	} {
		c := newChecker()
		feed(c, 40, f)
		if len(c.found) != 0 {
			t.Errorf("%s: %v", name, c.found)
		}
	}
}

// A held line excuses only the pull request it names (#1833): one about
// another pull request, or about none, doesn't.
func TestCheckerHeldLineMustNameThePullRequest(t *testing.T) {
	t.Parallel()
	if got := prsNamed("Waiting for #12 and #34 to finish"); len(got) != 2 || got[0] != 12 || got[1] != 34 {
		t.Fatalf("prsNamed = %v", got)
	}
	for name, w := range map[string]watched{
		"another pull request": {approvedPR: []int{7}, heldPR: []int{8}},
		"no pull request":      {approvedPR: []int{7}},
	} {
		c := newChecker()
		feed(c, 40, func(int) (watched, int, []string, stopAnswer) { return w, 1, []string{"merge_limit"}, stopAnswer{} })
		if len(c.found) != 1 || !strings.Contains(c.found[0].what, "#7 is green and approved") {
			t.Errorf("%s: found %v", name, c.found)
		}
	}
}

func TestCheckerStopEnds(t *testing.T) {
	t.Parallel()
	// Main red for 10 minutes, then green for good; a stop that still holds
	// BreakGreenFor + stallAfter after that is a failure, one that ends
	// before isn't.
	run := func(stopUntil int) *checker {
		c := newChecker()
		feed(c, 120, func(m int) (watched, int, []string, stopAnswer) {
			return watched{mainRed: m <= 10}, 1, nil, stopAnswer{stopped: m <= stopUntil}
		})
		return c
	}
	if c := run(10 + int((mergerule.BreakGreenFor+stallAfter)/time.Minute) - 2); len(c.found) != 0 {
		t.Errorf("a stop that ended in time: %v", c.found)
	}
	c := run(100)
	if len(c.found) != 1 || !strings.Contains(c.found[0].what, "merging was still stopped") {
		t.Fatalf("found %v", c.found)
	}
}

func TestCheckerFixersWaitForEachOther(t *testing.T) {
	t.Parallel()
	waits := func(int) (watched, int, []string, stopAnswer) {
		return watched{}, 0, []string{filesWait}, stopAnswer{}
	}
	c := newChecker()
	feed(c, 30, waits)
	if len(c.found) != 1 || !strings.Contains(c.found[0].what, "waited") || !strings.Contains(c.found[0].what, "each other's files") {
		t.Fatalf("found %v", c.found)
	}
	// An agent running, or another hold beside the wait: no stall.
	for name, f := range map[string]func(int) (watched, int, []string, stopAnswer){
		"agent running": func(int) (watched, int, []string, stopAnswer) {
			return watched{}, 1, []string{filesWait}, stopAnswer{}
		},
		"other hold": func(int) (watched, int, []string, stopAnswer) {
			return watched{}, 0, []string{filesWait, "paused"}, stopAnswer{}
		},
	} {
		c := newChecker()
		feed(c, 40, f)
		if len(c.found) != 0 {
			t.Errorf("%s: %v", name, c.found)
		}
	}
}

// Invariant 5 (#4622): main red only in quarantined flaky tests must not be
// held as broken for more than flakyGrace.
func TestCheckerFlakyRedHeldAsBroken(t *testing.T) {
	t.Parallel()
	c := newChecker()
	feed(c, 30, func(m int) (watched, int, []string, stopAnswer) {
		return watched{mainRed: true, flakyRed: true}, 1, []string{holdMainBroken}, stopAnswer{}
	})
	if len(c.found) != 1 || !strings.Contains(c.found[0].what, "main was red only in tests that failed and passed on a re-run") {
		t.Fatalf("found %v", c.found)
	}
	if !strings.Contains(c.found[0].String(), "RED(flaky tests only)") {
		t.Errorf("the timeline doesn't say the red is flaky tests only:\n%s", c.found[0])
	}

	// Not held as broken, held only briefly, or red in tests that aren't
	// quarantined (a real break): no failure.
	for name, f := range map[string]func(m int) (watched, int, []string, stopAnswer){
		"not held": func(int) (watched, int, []string, stopAnswer) {
			return watched{mainRed: true, flakyRed: true}, 1, nil, stopAnswer{}
		},
		"held a moment": func(m int) (watched, int, []string, stopAnswer) {
			return watched{mainRed: true, flakyRed: true}, 1, map[bool][]string{true: {holdMainBroken}}[m <= 3], stopAnswer{}
		},
		"a real break": func(int) (watched, int, []string, stopAnswer) {
			return watched{mainRed: true}, 1, []string{holdMainBroken}, stopAnswer{}
		},
	} {
		c := newChecker()
		feed(c, 30, f)
		if len(c.found) != 0 {
			t.Errorf("%s: %v", name, c.found)
		}
	}
}
