package web

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// #5117: approved pull requests behind main are brought up to date one at
// a time. With two, only the holder may; the other waits "Next to merge
// after #N" until the holder merges, fails CI, gets a change request, stops
// wanting it without being brought up to date, or has no news for
// freshPassFor. Fake clock, no sleeps; this copy's memory (no database).
func TestNextToMergeOneAtATime(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	older := catchUpPull{pr: 41, head: "h41", since: t0.Add(-time.Hour)}
	newer := catchUpPull{pr: 43, head: "h43", since: t0.Add(-time.Minute)}
	for name, c := range map[string]struct {
		// after the holder #41 was brought up to date (a push), what ends
		// its turn; nil: it stops wanting it with no push.
		end    *events.Event
		pushed bool
		wait   time.Duration
	}{
		"merges":          {end: &events.Event{Kind: events.PRMerged}, pushed: true},
		"closes":          {end: &events.Event{Kind: events.PRClosed}},
		"fails CI":        {end: &events.Event{Kind: events.CIFailed}, pushed: true},
		"changes asked":   {end: &events.Event{Kind: events.Review, Detail: "changes_asked 414141414141"}, pushed: true},
		"no longer wants": {},
		"no news":         {pushed: true, wait: freshPassFor},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, _ := approvedSite(t, true)
			clock := &testClock{at: t0}
			app.Now = clock.Now
			wants := []catchUpPull{newer, older}
			if ok, why := app.mayCatchUp("acme/app", 43, wants); ok || why != "Next to merge after #41" {
				t.Fatalf("the newer: %v %q, want to wait for #41", ok, why)
			}
			if ok, why := app.mayCatchUp("acme/app", 41, wants); !ok || why != "" {
				t.Fatalf("the older: %v %q", ok, why)
			}
			clock.Add(time.Minute)
			if c.pushed {
				app.Events.Add(events.Event{At: clock.Now(), Repo: "acme/app", Kind: events.PRPushed, PR: 41, Detail: "414141414141"})
				// Brought up to date, #41 no longer wants it, and keeps
				// its turn while its CI runs.
				clock.Add(time.Minute)
				if ok, why := app.mayCatchUp("acme/app", 43, []catchUpPull{newer}); ok || why != "Next to merge after #41" {
					t.Fatalf("while #41's CI runs: %v %q", ok, why)
				}
			}
			if c.end != nil {
				e := *c.end
				e.At, e.Repo, e.PR = clock.Now(), "acme/app", 41
				app.Events.Add(e)
			}
			if c.wait > 0 {
				clock.Add(c.wait)
			}
			clock.Add(time.Second)
			left := []catchUpPull{newer} // #41 is up to date, merged, closed or no longer approved
			if ok, why := app.mayCatchUp("acme/app", 43, left); !ok || why != "" {
				t.Fatalf("after #41's turn ended: %v %q", ok, why)
			}
			if ok, why := app.mayCatchUp("acme/app", 41, left); ok || why != "Next to merge after #43" {
				t.Fatalf("#41 after its turn: %v %q", ok, why)
			}
		})
	}
}

// The order: more free tasks waiting for its files first (#4632), then
// waiting longest (unknown counts as longest), then the lowest number; a
// holder whose time ran out takes it again only when nobody else wants it;
// nobody wanting it frees it.
func TestNextToMergeOrder(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	pick := func(wants ...catchUpPull) int {
		n, ok := pickNext(nextSlot{}, false, wants, t0, nextFacts{})
		if !ok {
			return 0
		}
		return n.PR
	}
	if got := pick(catchUpPull{pr: 41, since: t0.Add(-time.Hour)}, catchUpPull{pr: 43, blocks: 2, since: t0}); got != 43 {
		t.Errorf("blocking more: #%d, want #43", got)
	}
	if got := pick(catchUpPull{pr: 41, since: t0.Add(-time.Minute)}, catchUpPull{pr: 43, since: t0.Add(-time.Hour)}); got != 43 {
		t.Errorf("waiting longer: #%d, want #43", got)
	}
	if got := pick(catchUpPull{pr: 41, since: t0.Add(-time.Hour)}, catchUpPull{pr: 43}); got != 43 {
		t.Errorf("unknown since: #%d, want #43", got)
	}
	if got := pick(catchUpPull{pr: 43, since: t0}, catchUpPull{pr: 41, since: t0}); got != 41 {
		t.Errorf("same: #%d, want #41", got)
	}
	if got := pick(); got != 0 {
		t.Errorf("nobody: #%d", got)
	}
	lapsed := nextSlot{PR: 41, Head: "h41", Since: t0.Add(-freshPassFor), Progress: t0.Add(-freshPassFor)}
	only := []catchUpPull{{pr: 41, head: "h41"}}
	if n, ok := pickNext(lapsed, true, only, t0, nextFacts{}); !ok || n.PR != 41 || !n.Since.Equal(t0) {
		t.Errorf("alone after its time: %+v %v, want #41 again from now", n, ok)
	}
	if n, ok := pickNext(lapsed, true, append(only, catchUpPull{pr: 43, blocks: -1}), t0, nextFacts{}); !ok || n.PR != 43 {
		t.Errorf("after its time with another: %+v %v, want #43", n, ok)
	}
	// News about the holder keeps its turn going.
	news := nextFacts{evs: []events.Event{{At: t0.Add(-time.Minute), Kind: events.CIPassed, PR: 41}}}
	if n, ok := pickNext(lapsed, true, append(only, catchUpPull{pr: 43}), t0, news); !ok || n.PR != 41 || !n.Progress.Equal(t0.Add(-time.Minute)) {
		t.Errorf("with news: %+v %v, want #41 kept", n, ok)
	}
	// A holder whose turn ended goes after the others, even while it still
	// wants it.
	failed := nextFacts{evs: []events.Event{{At: t0.Add(-time.Second), Kind: events.CIFailed, PR: 41}}}
	if n, ok := pickNext(lapsed, true, append(only, catchUpPull{pr: 43, blocks: -1}), t0, failed); !ok || n.PR != 43 {
		t.Errorf("after its CI failed: %+v %v, want #43", n, ok)
	}
	// Mergepace's own merge of the holder ends it.
	own := nextFacts{own: []ownMerge{{pr: 41, at: t0.Add(-time.Second)}}}
	if n, ok := pickNext(lapsed, true, nil, t0, own); ok {
		t.Errorf("after its merge: %+v kept", n)
	}
}

// A pull request still waiting for its review, a draft, one with a real
// conflict, or one not held because main moved never wants the slot.
func TestCatchUpOf(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	ready := func() mergeAnswer {
		a := mergeAnswer{Repo: "acme/app", PR: 41, Head: "h41"}
		a.Allowed = true
		return a
	}
	moved := freshHeldRec{head: "h41", title: "Waiting: main moved under this pull request", moved: true, since: t0}
	if c, ok := catchUpOf(ready(), moved, true, 2); !ok || c != (catchUpPull{pr: 41, head: "h41", blocks: 2, since: t0}) {
		t.Fatalf("ready: %+v %v", c, ok)
	}
	review := ready()
	review.Allowed = false // waiting for its review
	conflict := ready()
	conflict.conflict = true
	draft := ready()
	draft.Draft = true
	// Mergepace won't merge it itself: it names no claimed task (#5277).
	unclaimed := ready()
	unclaimed.mergeHeld = unclaimedWhy
	other := moved
	other.head = "older"
	waits := moved
	waits.moved = false // waits for another pull request, not behind
	for name, c := range map[string]struct {
		ans mergeAnswer
		r   freshHeldRec
		ok  bool
	}{
		"waiting for its review": {review, moved, true},
		"a real conflict":        {conflict, moved, true},
		"a draft":                {draft, moved, true},
		"names no claimed task":  {unclaimed, moved, true},
		"held on another head":   {ready(), other, true},
		"not behind":             {ready(), waits, true},
		"no hold":                {ready(), freshHeldRec{}, false},
	} {
		if got, ok := catchUpOf(c.ans, c.r, c.ok, 0); ok {
			t.Errorf("%s: wants the slot: %+v", name, got)
		}
	}
}

// A pull request Mergepace won't merge itself (no claimed task) is not
// brought up to date and never takes the slot; the next one takes it, and
// once it names a claimed task (its hold gone) it takes the slot again.
func TestCatchUpMovedSkipsUnclaimed(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	app, _ := approvedSite(t, true)
	clock := &testClock{at: t0}
	app.Now = clock.Now
	mk := func(pr int, held string) movedPull {
		a := mergeAnswer{Repo: "acme/app", PR: pr, Head: fmt.Sprintf("h%d", pr), mergeHeld: held}
		a.Allowed = true
		return movedPull{p: github.PullRequest{Number: pr}.Neutral(), ans: a}
	}
	// Only the unclaimed one is behind: nothing is updated, no slot is taken.
	if out := app.catchUpMoved(context.Background(), "acme/app", "acme", "app", []movedPull{mk(41, unclaimedWhy)}, map[int]int{41: 8}, nil, nil); len(out) != 0 {
		t.Fatalf("started a builder for an unclaimed pull request: %+v", out)
	}
	if st, ok := app.nextStore(); ok {
		if n, held, err := st.NextToMerge(context.Background(), "acme/app"); err != nil || held {
			t.Fatalf("slot taken: %+v %v %v", n, held, err)
		}
	}
	// With a claimed one beside it (more tasks wait for the unclaimed one's
	// files), the claimed one takes the slot.
	wants := []catchUpPull{{pr: 43, head: "h43"}}
	if ok, why := app.mayCatchUp("acme/app", 43, wants); !ok || why != "" {
		t.Fatalf("the claimed one: %v %q", ok, why)
	}
	// Its hold gone (a claimed task linked), the unclaimed one wants it.
	if _, ok := catchUpOf(mk(41, "").ans, freshHeldRec{head: "h41", moved: true, since: t0}, true, 8); !ok {
		t.Fatal("after linking a claimed task it should want a catch-up")
	}
}

// The slot is saved: another server copy, or one started later (a
// restart), sees the same holder and lets no other pull request be brought
// up to date; Stuck on any copy says what the held one waits for.
func TestNextToMergeSharedAcrossCopies(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	clock := &testClock{at: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}
	copyOn := func() *Server {
		app, _ := approvedSite(t, true)
		app.Now = clock.Now
		app.FreshPasses = db
		return app
	}
	wants := []catchUpPull{{pr: 41, head: "h41", since: clock.Now().Add(-time.Hour)}, {pr: 43, head: "h43", since: clock.Now()}}
	a, b := copyOn(), copyOn()
	if ok, _ := a.mayCatchUp("acme/app", 41, wants); !ok {
		t.Fatal("#41 on copy a may not")
	}
	if ok, why := b.mayCatchUp("Acme/App", 43, wants); ok || why != "Next to merge after #41" {
		t.Fatalf("#43 on copy b: %v %q", ok, why)
	}
	clock.Add(time.Minute)
	c := copyOn() // a restart
	if ok, why := c.mayCatchUp("acme/app", 43, wants); ok || why != "Next to merge after #41" {
		t.Fatalf("#43 after a restart: %v %q", ok, why)
	}
	// Stuck says it, from #43's saved hold because main moved.
	held := &mergeAnswer{Repo: "acme/app", PR: 43, Head: "h43", base: "main"}
	title, why, needs := freshWords(freshVerdict{wait: true, commits: []string{"c1"}, ahead: 1, dirs: []string{"internal/web"}}, "main", nil)
	b.noteFreshHeld(held, title, why, needs, true)
	r, ok := copyOn().freshHeldSeen("acme/app", 43, "h43")
	if !ok || !strings.HasPrefix(r.why, "Next to merge after #41. The base branch moved under it, and Mergepace brings approved pull requests up to date one at a time") ||
		r.needs != "Nothing to do: once #41 merges or stops being ready, this one is brought up to date." {
		t.Fatalf("Stuck's words: %+v %v", r, ok)
	}
	// #41 merges: #43's hold says main moved again, and #43 takes the slot.
	c.Events.Add(events.Event{At: clock.Now(), Repo: "acme/app", Kind: events.PRMerged, PR: 41})
	if r, _ := c.freshHeldSeen("acme/app", 43, "h43"); r.why != why {
		t.Fatalf("after #41 merged, Stuck says %q", r.why)
	}
	if ok, why := c.mayCatchUp("acme/app", 43, wants[1:]); !ok {
		t.Fatalf("#43 after #41 merged: %q", why)
	}
	if got, ok, err := db.NextToMerge(context.Background(), "acme/app"); err != nil || !ok || got.PR != 43 {
		t.Fatalf("saved: %+v %v %v", got, ok, err)
	}
}

// The saved slot can't be read: nobody is brought up to date (fail
// closed), and Stuck keeps the hold's own words.
func TestNextToMergeUnreadWaits(t *testing.T) {
	t.Parallel()
	app, _ := approvedSite(t, true)
	app.FreshPasses = failingNext{}
	wants := []catchUpPull{{pr: 41, head: "h41"}}
	if ok, why := app.mayCatchUp("acme/app", 41, wants); ok || why != "Waiting: can't tell yet which pull request is next to merge" {
		t.Fatalf("unread: %v %q", ok, why)
	}
	if n := app.nextToMergeSeen("acme/app"); n != 0 {
		t.Fatalf("Stuck saw #%d", n)
	}
}

// At the cap, the in-memory "next to merge" map drops only the repository
// whose slot made progress longest ago; the others keep their holder (#5256).
// Not parallel: it lowers a package variable.
func TestNextToMergeCapDropsOldestOnly(t *testing.T) {
	old := freshReposMax
	freshReposMax = 2
	t.Cleanup(func() { freshReposMax = old })

	t0 := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	app, _ := approvedSite(t, true)
	app.FreshPasses = nil
	clock := &testClock{at: t0}
	app.Now = clock.Now
	wants := []catchUpPull{{pr: 8, head: "h8"}, {pr: 9, head: "h9"}}
	for _, repo := range []string{"acme/one", "acme/two", "acme/three"} {
		if ok, why := app.mayCatchUp(repo, 8, wants); !ok || why != "" {
			t.Fatalf("%s #8: %v %q", repo, ok, why)
		}
		clock.Add(time.Minute)
	}
	// acme/one, the oldest, was dropped; the other two keep #8.
	for _, repo := range []string{"acme/two", "acme/three"} {
		if ok, why := app.mayCatchUp(repo, 9, wants); ok || why != "Next to merge after #8" {
			t.Fatalf("%s #9: %v %q, want to wait for #8", repo, ok, why)
		}
	}
	q := app.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	if got := len(q.brakeLocked().nextToMerge); got != 2 {
		t.Fatalf("%d slots kept, want 2", got)
	}
}

// At the cap, the fresh-base answers in memory drop one repository, the one
// whose newest record is oldest (#5256).
func TestFreshPRsCapDropsOldestOnly(t *testing.T) {
	old := freshReposMax
	freshReposMax = 2
	t.Cleanup(func() { freshReposMax = old })

	t0 := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	b := &brakeState{freshHeld: map[string]map[int]freshHeldRec{}}
	b.freshPRsLocked("acme/one")[1] = freshHeldRec{head: "a", since: t0}
	b.freshPRsLocked("acme/two")[2] = freshHeldRec{head: "b", since: t0.Add(2 * time.Minute)}
	b.freshPRsLocked("acme/two")[3] = freshHeldRec{head: "c", since: t0.Add(-time.Hour)}
	b.freshPRsLocked("acme/three")[4] = freshHeldRec{head: "d", since: t0.Add(3 * time.Minute)}
	if _, ok := b.freshHeld["acme/one"]; ok {
		t.Fatal("acme/one, the oldest, was kept")
	}
	if len(b.freshHeld["acme/two"]) != 2 || len(b.freshHeld["acme/three"]) != 1 {
		t.Fatalf("others lost records: %v", b.freshHeld)
	}
}

// Without a database, at the cap a new repository drops only the repository
// whose newest pass is oldest; a folder held in a kept repository still holds
// a second pull request (#5258). Not parallel: it lowers a package variable.
func TestFreshTakeCapDropsOldestOnly(t *testing.T) {
	old := freshReposMax
	freshReposMax = 2
	t.Cleanup(func() { freshReposMax = old })

	t0 := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	app, _ := approvedSite(t, true)
	app.FreshPasses = nil
	clock := &testClock{at: t0}
	app.Now = clock.Now
	for i, repo := range []string{"acme/one", "acme/two", "acme/three"} {
		if o, _, _, err := app.freshTake(repo, 10+i, []string{"internal/web"}, false); err != nil || o != 0 {
			t.Fatalf("%s: other #%d, err %v", repo, o, err)
		}
		clock.Add(time.Minute)
	}
	// acme/one, the oldest, was dropped; acme/two and acme/three keep their passes.
	for i, repo := range []string{"acme/two", "acme/three"} {
		o, dirs, _, err := app.freshTake(repo, 99, []string{"internal/web"}, false)
		if err != nil || o != 11+i || len(dirs) != 1 {
			t.Fatalf("%s: other #%d dirs %v err %v, want #%d to hold the folder", repo, o, dirs, err, 11+i)
		}
	}
	q := app.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	if got := len(q.brakeLocked().fresh); got != 2 {
		t.Fatalf("%d repositories kept, want 2", got)
	}
}

// A pull request whose review isn't in is never brought up to date for
// "main moved", with or without a brake, and never takes the slot (#5480).
func TestCatchUpMovedSkipsUnreviewed(t *testing.T) {
	t.Parallel()
	app, _ := approvedSite(t, true)
	app.Now = (&testClock{at: time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)}).Now
	unreviewed := func(pr int, brake string) movedPull {
		a := mergeAnswer{Repo: "acme/app", PR: pr, Head: fmt.Sprintf("h%d", pr), brake: brake}
		p := github.PullRequest{Number: pr}
		p.Head.SHA = a.Head
		return movedPull{p: p.Neutral(), ans: a}
	}
	for name, brake := range map[string]string{"no brake": "", "brake": "Waiting: tests are failing on main"} {
		m := unreviewed(51, brake)
		if reviewIsIn(m.ans) {
			t.Errorf("%s: an unreviewed head counts as reviewed", name)
		}
		if out := app.catchUpMoved(context.Background(), "acme/app", "acme", "app", []movedPull{m}, map[int]int{51: 9}, nil, nil); len(out) != 0 {
			t.Errorf("%s: started a builder: %+v", name, out)
		}
		if st, ok := app.nextStore(); ok {
			if n, held, err := st.NextToMerge(context.Background(), "acme/app"); err != nil || held {
				t.Errorf("%s: slot taken: %+v %v %v", name, n, held, err)
			}
		}
	}
	// An approved head the brake then held still counts as reviewed.
	held := mergeAnswer{Repo: "acme/app", PR: 52, Head: "h52", Allowed: true}
	holdAnswer(&held, "why", "needs", false)
	held.brake = "Waiting: tests are failing on main"
	if !reviewIsIn(held) {
		t.Error("an approved head held by the brake should count as reviewed")
	}
}

// #5534, #1166: the slot goes in the merge line's order (mergequeue.Before):
// a pull request that has waited longer than the merge wait before any that
// hasn't, whatever the tasks it unblocks; below the wait the one that
// unblocks more first.
func TestNextToMergeWaitedLongestWins(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	wait := time.Hour
	facts := nextFacts{wait: wait}
	pick := func(wants ...catchUpPull) int {
		n, ok := pickNext(nextSlot{}, false, wants, t0, facts)
		if !ok {
			return 0
		}
		return n.PR
	}
	// New pull requests blocking 3 tasks arrive every 10 minutes while #22
	// (blocking none) waits.
	old := catchUpPull{pr: 22, since: t0.Add(-2 * time.Hour)}
	var fresh []catchUpPull
	for i := range 6 {
		fresh = append(fresh, catchUpPull{pr: 30 + i, blocks: 3, since: t0.Add(-time.Duration(i) * 10 * time.Minute)})
	}
	if got := pick(append(slices.Clone(fresh), old)...); got != 22 {
		t.Errorf("waited 2 h past a 1 h wait: #%d, want #22", got)
	}
	// Below the wait, blocking more tasks still goes first.
	young := catchUpPull{pr: 22, since: t0.Add(-30 * time.Minute)}
	if got := pick(append(slices.Clone(fresh), young)...); got != 35 {
		t.Errorf("waited 30 min of 1 h: #%d, want #35 (blocks first, then waiting longest)", got)
	}
	// Two past the wait: the longest first, whatever they unblock (#1166).
	older := catchUpPull{pr: 23, blocks: 1, since: t0.Add(-90 * time.Minute)}
	if got := pick(old, older); got != 22 {
		t.Errorf("both past the wait: #%d, want #22 (waited longest)", got)
	}
	// An unknown wait time counts as longest (#1166): past the wait too.
	if got := pick(catchUpPull{pr: 22}, catchUpPull{pr: 30, blocks: 3, since: t0}); got != 22 {
		t.Errorf("unknown since: #%d, want #22", got)
	}
	// A security fix goes before one past the wait, and the fix for a red
	// main before both.
	sec := catchUpPull{pr: 40, since: t0, security: true}
	if got := pick(old, sec); got != 40 {
		t.Errorf("security fix: #%d, want #40", got)
	}
	if got := pick(old, sec, catchUpPull{pr: 41, since: t0, fixMain: true}); got != 41 {
		t.Errorf("fix for main: #%d, want #41", got)
	}
	if !pastMergeWait(t0.Add(-2*time.Hour), t0, wait) || pastMergeWait(t0.Add(-time.Hour), t0, wait) || pastMergeWait(time.Time{}, t0, wait) || pastMergeWait(t0.Add(-time.Hour), t0, 0) {
		t.Error("pastMergeWait: past means longer than the wait, with a known time and a wait")
	}
}

// #5534: past the merge wait, Stuck says it is next in line, not "Nothing
// to do" about a wait with no end.
func TestNextToMergeLateWords(t *testing.T) {
	t.Parallel()
	why, needs := nextToMergeLateWords(41)
	for _, want := range []string{"Next to merge after #41", "next in line"} {
		if !strings.Contains(why, want) {
			t.Errorf("why = %q, want %q", why, want)
		}
	}
	if !strings.Contains(needs, "as soon as #41 merges or its turn ends") || strings.Contains(needs, "stops being ready") {
		t.Errorf("needs = %q", needs)
	}
}

// An unreviewed holder never keeps the slot from the approved pull requests
// behind it, whatever news it gets (#5515): once it was brought up to date
// and still doesn't want it a CI cycle later, or held it longer than the
// merge wait, the next approved one takes it.
func TestNextToMergeSkipsStalledHolder(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	behind := []catchUpPull{{pr: 41, head: "h41"}, {pr: 43, head: "h43"}, {pr: 44, head: "h44"}}
	// #50 is no review's worth: pushed (brought up to date), comments keep
	// coming, never wanted again.
	cur := nextSlot{PR: 50, Head: "h50", Since: t0.Add(-freshPassFor - time.Minute), Progress: t0.Add(-time.Minute)}
	news := nextFacts{evs: []events.Event{
		{At: t0.Add(-time.Minute), Kind: events.PRPushed, PR: 50},
		{At: t0.Add(-time.Second), Kind: events.CIPassed, PR: 50},
	}}
	if n, ok := pickNext(cur, true, behind, t0, news); !ok || n.PR != 41 {
		t.Fatalf("unreviewed holder with news: %+v %v, want #41", n, ok)
	}
	// Within its CI cycle it is still let finish.
	fresh := cur
	fresh.Since = t0.Add(-2 * time.Minute)
	if n, ok := pickNext(fresh, true, behind, t0, news); !ok || n.PR != 50 {
		t.Fatalf("just brought up to date: %+v %v, want #50 kept", n, ok)
	}
	// An approved holder past the merge wait goes after the others.
	long := nextSlot{PR: 41, Head: "h41", Since: t0.Add(-2 * time.Hour), Progress: t0.Add(-time.Second)}
	h := nextFacts{wait: time.Hour, evs: []events.Event{{At: t0.Add(-time.Second), Kind: events.CIPassed, PR: 41}}}
	if n, ok := pickNext(long, true, behind, t0, h); !ok || n.PR != 43 {
		t.Fatalf("past the merge wait: %+v %v, want #43", n, ok)
	}
}

// The line behind a holder that waits for its review or tests says so
// instead of "Nothing to do".
func TestNextToMergeStalledWords(t *testing.T) {
	t.Parallel()
	why, needs := nextToMergeStalledWords(50, "its review")
	for _, want := range []string{"Next to merge after #50", "waits for its review", "skips it"} {
		if !strings.Contains(why, want) {
			t.Errorf("why %q lacks %q", why, want)
		}
	}
	if strings.HasPrefix(needs, "Nothing to do:") || !strings.Contains(needs, "#50 needs its review") {
		t.Errorf("needs %q", needs)
	}
	app, _ := approvedSite(t, true)
	cases := map[string]struct {
		ans  mergeAnswer
		want string
	}{
		"no review": {mergeAnswer{Repo: "acme/app", PR: 50, Head: "h50", CI: "passing"}, "its review"},
		"failing":   {mergeAnswer{Repo: "acme/app", PR: 51, Head: "h51", CI: "failing"}, "its tests to pass"},
		// No review counted, tests running: still its review.
		"no review, tests running": {mergeAnswer{Repo: "acme/app", PR: 53, Head: "h53", CI: "pending"}, "its review"},
		// Review counted, tests running (#5805): never its review.
		"review in, tests running": {mergeAnswer{Repo: "acme/app", PR: 54, Head: "h54", CI: "pending", reviewInOnceGreen: true}, ""},
	}
	for name, c := range cases {
		app.keepAnswer(c.ans)
		if got := app.nextHolderWaits("acme/app", c.ans.PR); got != c.want {
			t.Errorf("%s: waits for %q, want %q", name, got, c.want)
		}
	}
	if !app.nextHolderTesting("acme/app", 54) || app.nextHolderTesting("acme/app", 53) || app.nextHolderTesting("acme/app", 51) {
		t.Errorf("tests-running holder: #54 %v, #53 %v, #51 %v, want true, false, false",
			app.nextHolderTesting("acme/app", 54), app.nextHolderTesting("acme/app", 53), app.nextHolderTesting("acme/app", 51))
	}
	why, needs = nextToMergeTestingWords(54)
	if strings.Contains(why+needs, "review") || strings.Contains(why+needs, "skips") || !strings.Contains(needs, "#54 needs its tests to finish") {
		t.Errorf("testing words: %q / %q", why, needs)
	}
	ready := mergeAnswer{Repo: "acme/app", PR: 52, Head: "h52", CI: "passing"}
	ready.Allowed = true
	app.keepAnswer(ready)
	if got := app.nextHolderWaits("acme/app", 52); got != "" {
		t.Errorf("approved holder waits for %q", got)
	}
	if got := app.nextHolderWaits("acme/app", 99); got != "" {
		t.Errorf("unknown holder waits for %q", got)
	}
}

// A head whose tests are running has its review in when, with them passing,
// the rules would allow it (#5805); one without the approval its rules ask
// for does not.
func TestReviewInOnceGreen(t *testing.T) {
	t.Parallel()
	pol := mergerule.Policy{
		Rules:   []mergerule.Rule{{Name: "Passing", When: mergerule.Cond{CI: mergerule.Passing}, Then: mergerule.Outcome{Kind: mergerule.People, People: 1}}},
		Default: mergerule.Outcome{Kind: mergerule.Never},
	}
	facts := func(approvals int, ci, state string) mergerule.Facts {
		return mergerule.Facts{Number: 1, Head: "abc", Files: []string{"a.go"}, Lines: 10, CI: ci, CIState: state, Approvals: approvals}
	}
	for _, c := range []struct {
		name string
		f    mergerule.Facts
		want bool
	}{
		{"approved, tests running", facts(1, mergerule.NotPassing, github.ChecksPending), true},
		{"no approval, tests running", facts(0, mergerule.NotPassing, github.ChecksPending), false},
		{"approved, tests failing", facts(1, mergerule.NotPassing, github.ChecksFailing), false},
		{"approved, tests passing", facts(1, mergerule.Passing, github.ChecksPassing), false},
	} {
		chain := []mergerule.Set{{Level: "repo", Policy: pol, Facts: c.f}}
		if got := reviewInOnceGreen(chain, mergerule.DecideChain(chain), c.f.CIState); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// Stuck says an approved holder waits for its tests to finish, not for its
// review, while its tests run (#5805); with no review counted it still says
// its review, and with failing tests its tests to pass.
func TestFreshHeldSeenHolderTesting(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	clock := &testClock{at: time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)}
	app, _ := approvedSite(t, true)
	app.Now = clock.Now
	app.FreshPasses = db
	wants := []catchUpPull{{pr: 41, head: "h41", since: clock.Now().Add(-time.Hour)}, {pr: 43, head: "h43", since: clock.Now()}}
	if ok, _ := app.mayCatchUp("acme/app", 41, wants); !ok {
		t.Fatal("#41 may not take the slot")
	}
	title, why, needs := freshWords(freshVerdict{wait: true, commits: []string{"c1"}, ahead: 1, dirs: []string{"internal/web"}}, "main", nil)
	app.noteFreshHeld(&mergeAnswer{Repo: "acme/app", PR: 43, Head: "h43", base: "main"}, title, why, needs, true)
	cases := []struct {
		name string
		ans  mergeAnswer
		want string
	}{
		{"review in, tests running", mergeAnswer{CI: "pending", reviewInOnceGreen: true}, "approved and waits for its tests to finish"},
		{"no review, tests running", mergeAnswer{CI: "pending"}, "waits for its review"},
		{"tests failing", mergeAnswer{CI: "failing"}, "waits for its tests to pass"},
	}
	for _, c := range cases {
		c.ans.Repo, c.ans.PR, c.ans.Head = "acme/app", 41, "h41"
		app.keepAnswer(c.ans)
		r, ok := app.freshHeldSeen("acme/app", 43, "h43")
		if !ok || !strings.Contains(r.why, c.want) {
			t.Errorf("%s: why %q (held %v), want it to say %q", c.name, r.why, ok, c.want)
		}
		if c.name == "review in, tests running" && (strings.Contains(r.why+r.needs, "review") || strings.Contains(r.why, "skips")) {
			t.Errorf("%s: %q / %q mention a review or a skip", c.name, r.why, r.needs)
		}
	}
}
