package web

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// #1804: a pull request let through that is closed without merging, gets
// a new commit or is no longer allowed frees its folders at once, and the
// ones that waited for it are checked again, once each.

// freshAnswer is an allowed answer for pr on head changing dirs.
func freshAnswer(pr int, head string, dirs ...string) *mergeAnswer {
	a := &mergeAnswer{Repo: "acme/app", PR: pr, Head: head, base: "main", baseSHA: "base123", dirs: dirs}
	a.Allowed = true
	return a
}

// dueChecks is the pull requests of acme/app whose check is queued.
func dueChecks(app *Server) []int {
	q := app.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	var prs []int
	for _, j := range q.due {
		if strings.EqualFold(j.repo, "acme/app") {
			prs = append(prs, j.pr)
		}
	}
	slices.Sort(prs)
	return prs
}

// clearDue empties the check queue.
func clearDue(app *Server) {
	q := app.queue()
	q.mu.Lock()
	clear(q.due)
	q.mu.Unlock()
}

// prEvent delivers the pull_request webhook action for pr (head: its new
// head, for synchronize), as recordEventsIn records it.
func prEvent(app *Server, action string, pr int, head string) {
	p := &webhookPR{Number: pr}
	p.Head.SHA, p.Head.Ref = head, fmt.Sprintf("feat/%d", pr)
	app.recordEventsIn(context.Background(), "pull_request", action, "acme/app", "main", p, nil, nil)
}

func TestFreshBaseEndedFreesFolders(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name string
		end  func(app *Server)
	}{
		{"closed", func(app *Server) { prEvent(app, "closed", 41, "") }},
		{"pushed", func(app *Server) { prEvent(app, "synchronize", 41, "def456") }},
		{"no longer allowed", func(app *Server) {
			a := freshAnswer(41, "abc123", "internal/web")
			a.Allowed = false
			if app.freshHold(a, false) {
				t.Fatal("an answer that isn't allowed was held")
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			app, _ := approvedSite(t, true)
			clock := &testClock{at: time.Date(2026, 11, 22, 7, 4, 0, 0, time.UTC)}
			app.Now = clock.Now
			if a := freshAnswer(41, "abc123", "internal/web"); app.freshHold(a, false) {
				t.Fatalf("first: %+v", a)
			}
			if b := freshAnswer(43, "abc123", "internal/web"); !app.freshHold(b, false) || b.brake != "Waiting: #41 merges first" {
				t.Fatalf("second: %+v", b)
			}
			if c := freshAnswer(44, "abc123", "internal/route"); app.freshHold(c, false) {
				t.Fatalf("another folder: %+v", c)
			}
			clearDue(app)
			clock.Add(time.Second)
			c.end(app)
			// #43 waited: it is checked again now; #44 went through and
			// #41 is the one that ended.
			if got := dueChecks(app); !slices.Contains(got, 43) || slices.Contains(got, 44) {
				t.Fatalf("checked again: %v, want 43 and not 44", got)
			}
			clearDue(app)
			if b := freshAnswer(43, "abc123", "internal/web"); app.freshHold(b, false) {
				t.Fatalf("still held after #41 ended: %+v", b)
			}
			// #41 back (reopened, its new commit, allowed again): #43 goes first.
			if a := freshAnswer(41, "def456", "internal/web"); !app.freshHold(a, false) || a.brake != "Waiting: #43 merges first" {
				t.Fatalf("#41 back: %+v", a)
			}
			// Nothing ended again: nobody is checked again.
			if got := dueChecks(app); len(got) != 0 {
				t.Fatalf("checked again with no pass ended: %v", got)
			}
		})
	}
}

// A base branch that moved under a pull request let through ends its pass
// too: it can't merge on that head any more.
func TestFreshBaseMovedEndsPass(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	clock := &testClock{at: time.Date(2026, 11, 22, 7, 4, 0, 0, time.UTC)}
	app.Now = clock.Now
	if a := freshAnswer(41, "abc123", "internal/web"); app.freshHold(a, false) {
		t.Fatalf("first: %+v", a)
	}
	if b := freshAnswer(43, "bbb", "internal/web"); !app.freshHold(b, false) {
		t.Fatal("second went through")
	}
	clock.Add(time.Second)
	h.mu.Lock()
	h.compare = `{"status":"ahead","ahead_by":1,"commits":[{"sha":"4141414141414141"}],"files":[{"filename":"internal/web/a.go"}]}`
	h.mu.Unlock()
	if a := freshAnswer(41, "abc123", "internal/web"); !app.freshHold(a, false) || a.brake != "Waiting: main moved under this pull request" {
		t.Fatalf("moved: %+v", a)
	}
	h.mu.Lock()
	h.compare = ""
	h.mu.Unlock()
	if b := freshAnswer(43, "bbb", "internal/web"); app.freshHold(b, false) {
		t.Fatalf("still held by a pass that can't merge: %+v", b)
	}
}

// A pass taken after the event (on the new commit) is kept: an event about
// an older head never frees what the new one holds.
func TestFreshBaseLaterPassKept(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	clock := &testClock{at: time.Date(2026, 11, 22, 7, 4, 0, 0, time.UTC)}
	app.Now = clock.Now
	if a := freshAnswer(41, "abc123", "internal/web"); app.freshHold(a, false) {
		t.Fatalf("first: %+v", a)
	}
	clock.Add(time.Second)
	freshEnded(app, "acme/app", 41, clock.Now().Add(-2*time.Second))
	if b := freshAnswer(43, "bbb", "internal/web"); !app.freshHold(b, false) {
		t.Fatal("an end from before the pass freed it")
	}
}

// With the passes saved and two copies: the copy that hears #41 closed
// frees its folders for the other, and checks again the one that waited
// on the other copy.
func TestFreshBaseEndedSharedAcrossCopies(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	clock := &testClock{at: time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)}
	copyOn := func() *Server {
		app, _ := approvedSite(t, true)
		app.Now = clock.Now
		app.FreshPasses = db
		return app
	}
	a, b := copyOn(), copyOn()
	if x := freshAnswer(41, "abc123", "internal/web"); a.freshHold(x, false) {
		t.Fatalf("first on copy a: %+v", x)
	}
	if y := freshAnswer(43, "abc123", "internal/web"); !b.freshHold(y, false) || y.brake != "Waiting: #41 merges first" {
		t.Fatalf("second on copy b: %+v", y)
	}
	clearDue(a)
	clock.Add(time.Second)
	prEvent(a, "closed", 41, "")
	if got := dueChecks(a); !slices.Equal(got, []int{43}) {
		t.Fatalf("checked again on copy a: %v, want [43]", got)
	}
	if y := freshAnswer(43, "abc123", "internal/web"); b.freshHold(y, false) {
		t.Fatalf("still held on copy b: %+v", y)
	}
	// Reopened and checked on copy b: #43 goes first, on every copy.
	prEvent(a, "reopened", 41, "")
	if x := freshAnswer(41, "abc123", "internal/web"); !b.freshHold(x, false) || x.brake != "Waiting: #43 merges first" {
		t.Fatalf("reopened: %+v", x)
	}
	// A pushed pull request frees its folders the same way.
	clock.Add(time.Second)
	prEvent(b, "synchronize", 43, "def456")
	if x := freshAnswer(41, "abc123", "internal/web"); a.freshHold(x, false) {
		t.Fatalf("still held after #43's push: %+v", x)
	}
}

// No order of checks, closes, reopens, pushes, answers that aren't allowed
// and merges lets two pull requests in one folder merge on the same base:
// in this copy's memory and, with two copies taking turns, in the database.
func TestFreshBaseEndedNoTwoOnOneBase(t *testing.T) {
	t.Parallel()

	t.Run("memory", func(t *testing.T) {
		t.Parallel()
		app, h := approvedSite(t, true)
		freshOrders(t, []*Server{app}, h)
	})
	t.Run("two copies", func(t *testing.T) {
		t.Parallel()
		db := sharedDB(t)
		a, h := approvedSite(t, true)
		b, _ := approvedSite(t, true)
		b.GitHub = a.GitHub // one host: the same base branch
		a.FreshPasses, b.FreshPasses = db, db
		freshOrders(t, []*Server{a, b}, h)
	})
}

// freshOp is one step of freshOrders on pull request 0 or 1 of a round.
type freshOp struct {
	what string
	pr   int
}

// freshOrders runs every order of three steps (after the first let
// through and the second held) on copies, taking turns, and fails when two
// pull requests merge on the same base.
func freshOrders(t *testing.T, copies []*Server, h *prHost) {
	t.Helper()
	clock := &testClock{at: time.Date(2026, 11, 22, 7, 4, 0, 0, time.UTC)}
	for _, c := range copies {
		c.Now = clock.Now
	}
	var ops []freshOp
	for _, w := range []string{"check", "close", "reopen", "push", "merge", "fail"} {
		ops = append(ops, freshOp{w, 0})
	}
	for _, w := range []string{"check", "push", "merge"} {
		ops = append(ops, freshOp{w, 1})
	}
	round := 0
	for _, x := range ops {
		for _, y := range ops {
			for _, z := range ops {
				steps := []freshOp{{"check", 0}, {"check", 1}, x, y, z, {"check", 0}, {"merge", 0}, {"merge", 1}, {"check", 1}, {"merge", 1}, {"check", 0}, {"merge", 0}}
				if err := freshRound(copies, h, clock, round, steps); err != "" {
					t.Fatalf("%v: %s", steps[2:5], err)
				}
				round++
			}
		}
	}
}

// freshRound plays steps with two pull requests of their own in a folder
// of their own, and says what went wrong, if anything.
func freshRound(copies []*Server, h *prHost, clock *testClock, round int, steps []freshOp) string {
	clock.Add(freshPassFor + time.Minute) // rounds never meet
	dir := fmt.Sprintf("pkg%d", round)
	prs := [2]int{1000 + 2*round, 1001 + 2*round}
	type pull struct {
		open, merged bool
		head, onBase int // head: its version; onBase: the base it was updated to
		live         bool
		liveHead     int
		liveBase     int
	}
	var p [2]pull
	p[0].open, p[1].open = true, true
	base := 0
	mergedOn := map[int]int{}
	for i, s := range steps {
		app := copies[i%len(copies)]
		clock.Add(time.Second)
		q := &p[s.pr]
		head := fmt.Sprintf("h%d-%d", prs[s.pr], q.head)
		switch s.what {
		case "check", "fail":
			if !q.open {
				continue
			}
			h.mu.Lock()
			h.compare = ""
			if q.onBase != base {
				h.compare = `{"status":"ahead","ahead_by":1,"commits":[{"sha":"4141414141414141"}],"files":[{"filename":"` + dir + `/a.go"}]}`
			}
			h.mu.Unlock()
			a := freshAnswer(prs[s.pr], head, dir)
			a.Allowed = s.what == "check"
			if held := app.freshHold(a, false); held || !a.Allowed {
				q.live = false
				continue
			}
			q.live, q.liveHead, q.liveBase = true, q.head, base
		case "close":
			if q.open {
				q.open, q.live = false, false
				prEvent(app, "closed", prs[s.pr], "")
			}
		case "reopen":
			if !q.open && !q.merged {
				q.open = true
				prEvent(app, "reopened", prs[s.pr], "")
			}
		case "push":
			if q.open {
				q.head++
				q.onBase, q.live = base, false
				prEvent(app, "synchronize", prs[s.pr], fmt.Sprintf("h%d-%d", prs[s.pr], q.head))
			}
		case "merge":
			if !q.open || !q.live || q.liveHead != q.head {
				continue
			}
			if o, ok := mergedOn[q.liveBase]; ok {
				return fmt.Sprintf("#%d merged on base %d after #%d merged on it", prs[s.pr], q.liveBase, o)
			}
			mergedOn[q.liveBase] = prs[s.pr]
			q.open, q.merged, q.live = false, true, false
			base++
			for _, c := range copies {
				// Each copy hears of the merge, as the merge rules check does.
				c.Events.Add(events.Event{At: clock.Now(), Repo: "acme/app", Kind: events.PRMerged, PR: prs[s.pr]})
			}
		}
	}
	return ""
}
