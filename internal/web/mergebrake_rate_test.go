package web

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
)

// Once merge.max_per_hour agent pull requests merged in the last hour,
// can_merge says no and Mergepace waits; people's merges and older ones
// don't count. The merge check isn't changed (people can still merge).
func TestMergesPerHourCap(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	setBrake(t, app, 2, "")
	now := time.Now()
	app.Events.Add(events.Event{At: now.Add(-10 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 40, Detail: "agent claude/a"})
	app.Events.Add(events.Event{At: now.Add(-5 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 41, Detail: "person fix-typo"})
	app.Events.Add(events.Event{At: now.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.PRMerged, PR: 39, Detail: "agent claude/old"})
	if ans, _ := canMergeNow(t, app); !ans.Allowed {
		t.Fatalf("1 of 2 merged: %+v", ans)
	}
	app.Events.Add(events.Event{At: now.Add(-time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 43, Detail: "agent claude/b"})
	ans, _ := canMergeNow(t, app)
	if ans.Allowed || !strings.HasPrefix(ans.Why, "Mergepace merges at most 2 pull requests an hour here, and 2 merged in the last hour.") {
		t.Fatalf("2 of 2 merged: %+v", ans)
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged over the cap: %v", got)
	}
	if got := lastPosted(h); !strings.Contains(got, "completed success") {
		t.Fatalf("the check changed: %q", got)
	}
}

// A merge with no person mark counts toward the cap as an agent's (fails
// closed, #1193): one recorded while the repository's lists couldn't be
// read (the branch alone, even one starting with "person") and an older
// event with another Detail.
func TestMergesPerHourUnmarkedCount(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	setBrake(t, app, 2, "")
	now := time.Now()
	app.Events.Add(events.Event{At: now.Add(-10 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 40, Detail: "personal/fix"})
	app.Events.Add(events.Event{At: now.Add(-5 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 41, Detail: ""})
	ans, _ := canMergeNow(t, app)
	if ans.Allowed || !strings.HasPrefix(ans.Why, "Mergepace merges at most 2 pull requests an hour here, and 2 merged in the last hour.") {
		t.Fatalf("2 unmarked merges: %+v", ans)
	}
}

// Mergepace's own merges count before their event comes, and two merges at
// once can't both pass the cap.
func TestMergesPerHourReserve(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	p := mergerule.Default()
	p.MaxPerHour = 1
	if !app.reserveMerge(context.Background(), "acme/app", 42, p) || app.reserveMerge(context.Background(), "ACME/app", 43, p) {
		t.Fatal("the second merge passed the cap")
	}
	app.unreserveMerge("acme/app", 42)
	if !app.reserveMerge(context.Background(), "acme/app", 43, p) {
		t.Fatal("a merge given back still counts")
	}
}

// A signed delivery dropped as busy may have been a merge that is then
// never counted, so the cap holds that repository, and only it, for an
// hour after the drop (fail closed, #1629). The fix for main isn't held.
func TestMergesPerHourDroppedDelivery(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	setBrake(t, app, 5, "")
	app.noteDroppedDelivery("Acme/App")
	ans, _ := canMergeNow(t, app)
	if ans.Allowed || !strings.HasPrefix(ans.Why, "Mergepace was too busy to take an update from GitHub about this repository") {
		t.Fatalf("after a dropped delivery: %+v", ans)
	}
	p := mergerule.Default()
	p.MaxPerHour = 5
	if app.reserveMerge(context.Background(), "acme/app", 42, p) {
		t.Fatal("Mergepace's own merge passed the hold")
	}
	if full, n, most := app.capFull("acme/app", p); !full || n != most {
		t.Fatalf("capFull = %v, %d, %d; want at the cap", full, n, most)
	}
	if full, _, _ := app.capFull("acme/other", p); full {
		t.Fatal("another repository is held")
	}
	if !app.reserveMerge(context.Background(), "acme/other", 7, p) {
		t.Fatal("another repository's merge was held")
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged during the hold: %v", got)
	}

	// An hour after the drop the hold ends.
	q := app.queue()
	q.mu.Lock()
	q.brakeLocked().dropped["acme/app"] = time.Now().Add(-dropHeldFor - time.Minute)
	q.mu.Unlock()
	if ans, _ := canMergeNow(t, app); !ans.Allowed {
		t.Fatalf("an hour after the drop: %+v", ans)
	}
}

// A repository with no deliveries isn't held, and once the repositories
// remembered are full a drop holds every repository rather than forget
// one.
func TestDroppedDeliveriesBounded(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	app.noteDroppedDelivery("")
	if _, held := app.deliveryHold("acme/quiet"); held {
		t.Fatal("a quiet repository is held")
	}
	q := app.queue()
	q.mu.Lock()
	b := q.brakeLocked()
	for i := range brakeDropsMax {
		b.dropped[fmt.Sprintf("o/r%d", i)] = time.Now()
	}
	b.dropped["o/r0"] = time.Now().Add(-2 * dropHeldFor) // pruned to make room
	q.mu.Unlock()
	app.noteDroppedDelivery("acme/new")
	if _, held := app.deliveryHold("acme/quiet"); held {
		t.Fatal("an expired entry wasn't pruned to make room")
	}
	app.noteDroppedDelivery("acme/newer")
	if _, held := app.deliveryHold("acme/quiet"); !held {
		t.Fatal("a drop past the bound didn't hold every repository")
	}
}

// #2224: the merge brake's and Mergepace's merging's log limits are each
// server's own: one line a minute per repository on each, and two servers
// in one process don't share a limit.
func TestMergeLogLimitsPerServer(t *testing.T) {
	t.Parallel()

	one, two := &Server{}, &Server{}
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	for name, of := range map[string]func(*Server) *warnLimiter{
		"brake":  func(s *Server) *warnLimiter { return s.mergeLogLimits().brake },
		"claims": func(s *Server) *warnLimiter { return s.mergeLogLimits().claims },
	} {
		if of(one) == of(two) {
			t.Fatalf("%s: both servers have the same limiter", name)
		}
		if of(one) != of(one) {
			t.Fatalf("%s: a server's limiter changed between calls", name)
		}
		if !of(one).allow("acme/app", now) || of(one).allow("Acme/App", now.Add(time.Second)) {
			t.Fatalf("%s: want one line a minute per repository", name)
		}
		if !of(two).allow("acme/app", now.Add(time.Second)) {
			t.Fatalf("%s: the other server shares the first one's limit", name)
		}
		if !of(one).allow("acme/app", now.Add(time.Minute)) {
			t.Fatalf("%s: no line after a minute", name)
		}
	}
	if one.mergeLogLimits().brake == one.mergeLogLimits().claims {
		t.Fatal("the brake and the claims share a limiter")
	}
}

// A dropped delivery's hold is saved in the database (#3378): two server
// copies on one database, a hold made on one holds the other's
// deliveryHold, can_merge and own merges, and a copy started later sees
// it too. It holds only that repository, and ends after dropHeldFor on
// every copy.
func TestDroppedDeliveryHoldSharedAcrossCopies(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	clock := &testClock{at: time.Now().Truncate(time.Second)}
	copyOn := func() (*Server, *prHost) {
		app, h := approvedSite(t, true)
		app.Now = clock.Now
		app.MergeHolds = db
		setBrake(t, app, 5, "")
		return app, h
	}
	a, _ := copyOn()
	b, hb := copyOn()
	if ans, _ := canMergeNow(t, b); !ans.Allowed {
		t.Fatalf("before any drop: %+v", ans)
	}
	dropped := clock.Now()
	a.noteDroppedDelivery("Acme/App")
	clock.Add(time.Minute)

	c, _ := copyOn() // started after the drop
	for name, app := range map[string]*Server{"a": a, "b": b, "c": c} {
		if until, held := app.deliveryHold("acme/app"); !held || !until.Equal(dropped.Add(dropHeldFor)) {
			t.Fatalf("copy %s: deliveryHold = %v, %v; want held until %v", name, until, held, dropped.Add(dropHeldFor))
		}
		if _, held := app.deliveryHold("acme/other"); held {
			t.Fatalf("copy %s holds another repository", name)
		}
	}
	ans, _ := canMergeNow(t, b)
	if ans.Allowed || !strings.HasPrefix(ans.Why, "Mergepace was too busy to take an update from GitHub about this repository") {
		t.Fatalf("other copy's can_merge after the drop: %+v", ans)
	}
	p := mergerule.Default()
	p.MaxPerHour = 5
	if b.reserveMerge(context.Background(), "acme/app", 42, p) {
		t.Fatal("the other copy's own merge passed the hold")
	}
	if full, n, most := b.capFull("acme/app", p); !full || n != most {
		t.Fatalf("other copy's capFull = %v, %d, %d; want at the cap", full, n, most)
	}
	b.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(hb); len(got) != 0 {
		t.Fatalf("the other copy merged during the hold: %v", got)
	}

	// dropHeldFor after the drop the hold ends on every copy.
	clock.Add(dropHeldFor - time.Minute)
	for name, app := range map[string]*Server{"a": a, "b": b, "c": c} {
		if _, held := app.deliveryHold("acme/app"); held {
			t.Fatalf("copy %s still holds after dropHeldFor", name)
		}
	}
	if ans, _ := canMergeNow(t, b); !ans.Allowed {
		t.Fatalf("the other copy after dropHeldFor: %+v", ans)
	}
}

// While the saved holds can't be read, every repository is held (fail
// closed): can_merge says why, and Mergepace's own merges wait. A hold that
// can't be saved still holds on the copy that dropped the delivery.
func TestDroppedDeliveryHoldUnreadable(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	setBrake(t, app, 5, "")
	st := &holdStore{readErr: errors.New("database not available")}
	app.MergeHolds = st
	if until, held := app.deliveryHold("acme/app"); !held || until.Before(time.Now()) {
		t.Fatalf("unreadable: deliveryHold = %v, %v; want held", until, held)
	}
	ans, _ := canMergeNow(t, app)
	if ans.Allowed || !strings.HasPrefix(ans.Why, "Mergepace can't read right now whether an update from GitHub") {
		t.Fatalf("can_merge while unreadable: %+v", ans)
	}
	p := mergerule.Default()
	p.MaxPerHour = 5
	if app.reserveMerge(context.Background(), "acme/app", 42, p) {
		t.Fatal("Mergepace's own merge passed while unreadable")
	}
	if full, _, _ := app.capFull("acme/app", p); !full {
		t.Fatal("capFull isn't full while unreadable")
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged while unreadable: %v", got)
	}

	// Readable again, nothing held; a hold that can't be saved holds here.
	st.readErr, st.noteErr = nil, errors.New("database not available")
	if _, held := app.deliveryHold("acme/app"); held {
		t.Fatal("held once readable with no hold saved")
	}
	app.noteDroppedDelivery("acme/app")
	if st.notes != 1 {
		t.Fatalf("saves tried: %d, want 1", st.notes)
	}
	if _, held := app.deliveryHold("acme/app"); !held {
		t.Fatal("a hold that couldn't be saved doesn't hold its own copy")
	}
}

// While the saved holds can't be read, the brake line says what can_merge
// says, not a time to merge again (#3437).
func TestBrakeLineHoldsUnreadable(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	setBrake(t, app, 5, "")
	app.MergeHolds = &holdStore{readErr: errors.New("database not available")}
	app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: github.ChecksPassing, Checked: time.Now(), byAgent: true, Allowed: true})
	l := app.brakeLineOn(context.Background(), "acme/app", []route.InFlight{{PR: 42}})
	if l == nil || !strings.Contains(l.Before, "Mergepace can't read right now whether an update from GitHub it was too busy to take holds merging here") || strings.Contains(l.Before, "merges again from") {
		t.Fatalf("brake line: %+v", l)
	}
}
