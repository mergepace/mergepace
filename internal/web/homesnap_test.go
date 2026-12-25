package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// homeCopy is a server copy whose router holds acme/app (or not).
func homeRowOf(t *testing.T, o orgData, repo string) orgRow {
	t.Helper()
	for _, g := range o.Groups {
		for _, r := range g.Rows {
			if r.Name == repo {
				return r
			}
		}
	}
	t.Fatalf("no row for %s", repo)
	return orgRow{}
}

// A new copy with Home's rows saved shows them at once, reading nothing
// from the git host; without the saved store it shows dashes.
func TestHomeNewCopyShowsSavedRows(t *testing.T) {
	t.Parallel()
	st := &MemoryPageSnaps{}
	ctx := context.Background()
	r := httptest.NewRequest("GET", "/", nil)

	a, _ := orgSite(t)
	a.KeepPageSnaps(st)
	if _, err := a.Router.Status(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	first := homeRowOf(t, a.orgFor(ctx, r, []string{"acme/app"}), "acme/app")
	a.WaitHomeReads()
	if first.Going == goingNone {
		t.Fatalf("the copy holding the data shows %+v", first)
	}

	b, reads := orgSite(t)
	b.KeepPageSnaps(st)
	row := homeRowOf(t, b.orgFor(ctx, r, []string{"acme/app"}), "acme/app")
	b.WaitHomeReads()
	if row.Going != first.Going || row.Agents != first.Agents || row.Needs != first.Needs {
		t.Errorf("new copy shows %+v, want %+v", row, first)
	}
	if n := reads.Load(); n != 0 {
		t.Errorf("showing saved rows read the git host %d times", n)
	}

	// No saved store: nothing to show.
	c, _ := orgSite(t)
	if row := homeRowOf(t, c.orgFor(ctx, r, []string{"acme/app"}), "acme/app"); row.Going != goingNone {
		t.Errorf("a copy with nothing saved shows %+v", row)
	}
}

// Saved rows older than a read's freshness go out while one runs behind
// them, and the page asks again by itself to swap the new rows in.
func TestHomeSavedRowsAskAgainWhileUpdating(t *testing.T) {
	t.Parallel()
	st := &MemoryPageSnaps{}
	ctx := context.Background()
	r := httptest.NewRequest("GET", "/", nil)
	a, _ := orgSite(t)
	a.KeepPageSnaps(st)
	if _, err := a.Router.Status(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	a.orgFor(ctx, r, []string{"acme/app"})
	a.WaitHomeReads()

	b, _ := orgSite(t)
	b.KeepPageSnaps(st)
	now := time.Now().Add(homeFresh + time.Minute)
	b.Now = func() time.Time { return now }
	o := b.orgFor(ctx, r, []string{"acme/app"})
	if o.Refresh == 0 {
		t.Errorf("old saved rows say nothing about asking again")
	}
	b.WaitHomeReads()
}

// A saved row never comes back from another version's data.
func TestHomeSavedRowRefusesOtherShape(t *testing.T) {
	t.Parallel()
	if _, err := decodeHome([]byte("not a row")); err == nil {
		t.Error("garbage decoded")
	}
	b, err := encodeHome(homeRowData{Name: "acme/app", HasData: true, Lines: []homeNeed{{Text: "x", Link: "/y", Red: true}}})
	if err != nil {
		t.Fatal(err)
	}
	d, err := decodeHome(b)
	if err != nil || len(d.Lines) != 1 || !d.Lines[0].Red {
		t.Errorf("round trip: %+v, %v", d, err)
	}
	if homeSnap.keep(homeRowData{}) {
		t.Error("a row with no numbers would be saved")
	}
}

// Home's first byte doesn't wait for the git host: the person's last list
// and the saved rows answer while the host holds.
func TestHomeFirstByteDoesNotWaitForHost(t *testing.T) {
	t.Parallel()
	srv, app, _, c := signedInMergeSite(t)
	app.frameAfterFn = firedAfter
	app.KeepPageSnaps(&MemoryPageSnaps{})
	req := requestAs(t, srv, c)
	app.setListRepos((&heldList{release: closedChan(), repos: []string{"acme/app"}}).list)
	if got := app.myRepos(req); len(got) != 1 {
		t.Fatalf("list: %v", got)
	}
	held := &heldList{release: make(chan struct{}), repos: []string{"acme/app"}}
	t.Cleanup(func() { close(held.release) })
	app.setListRepos(held.list)

	done := make(chan string, 1)
	go func() {
		resp, err := c.Get(srv.URL + "/")
		if err != nil {
			done <- err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		done <- resp.Status + string(b)
	}()
	select {
	case body := <-done:
		if !strings.Contains(body, "acme/app") {
			t.Errorf("Home doesn't show the repository:\n%.500s", body)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Home waited for the git host")
	}
	app.WaitHomeReads()
	_ = http.StatusOK
}

// A merge or a claim marks the saved row stale and it is read again with
// no visit: a burst of events costs one read, not one each.
func TestHomeEventRefreshesSavedRowWithoutVisit(t *testing.T) {
	t.Parallel()
	st := &MemoryPageSnaps{}
	ctx := context.Background()
	r := httptest.NewRequest("GET", "/", nil)
	a, reads := orgSite(t)
	a.KeepPageSnaps(st)
	a.Router.CacheFor = time.Hour // the router's own reads are reused: the events add none
	if _, err := a.Router.Status(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	a.Now = func() time.Time { return now }
	a.orgFor(ctx, r, []string{"acme/app"})
	a.WaitHomeReads()

	c := &a.orgLast.snap
	slotAt := func() time.Time {
		c.Mu.Lock()
		defer c.Mu.Unlock()
		return c.M["acme/app"].At
	}
	// round sends the events, waits for the read they start and says how
	// many git host reads it made and whether the saved row moved.
	round := func(kinds ...string) (int64, bool) {
		before, hostReads := slotAt(), reads.Load()
		now = now.Add(homeCoalesce + time.Second)
		for _, kind := range kinds {
			a.eventChanged(events.Event{Repo: "acme/app", Kind: kind})
		}
		a.WaitHomeReads()
		return reads.Load() - hostReads, slotAt().After(before)
	}
	one, moved := round(events.PRMerged)
	if !moved {
		t.Fatal("the saved row was not read again after a merge, with no visit")
	}
	burst, moved := round(events.ClaimGranted, events.PRMerged, events.ClaimGranted)
	if !moved {
		t.Error("the saved row was not read again after a claim and a burst")
	}
	if burst > one {
		t.Errorf("a burst of 3 events read the git host %d times, one event %d", burst, one)
	}
}

// One visit builds a repository's row once, for the pill and for the list;
// the next visit builds it again.
func TestHomeBuildsEachRowOncePerVisit(t *testing.T) {
	t.Parallel()
	a, _ := orgSite(t)
	a.KeepPageSnaps(&MemoryPageSnaps{})
	if _, err := a.Router.Status(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	var looks atomic.Int64
	a.Now = func() time.Time { return start.Add(time.Duration(looks.Add(1)) * time.Microsecond) } // every look is later
	built := func(r *http.Request) time.Time {
		_, _, at := a.homeRowsFor(r).build(r.Context(), "acme/app")
		a.WaitHomeReads()
		return at
	}
	plain := httptest.NewRequest("GET", "/", nil)
	built(plain) // saves the row, so no read behind the visits below builds one
	visit := oneVisit(plain, a.Now())
	first := built(visit)
	if first.IsZero() {
		t.Fatal("no row")
	}
	if again := built(visit); !again.Equal(first) {
		t.Errorf("the same visit built the row again (%v, then %v)", first, again)
	}
	if next := built(oneVisit(plain, a.Now())); !next.After(first) {
		t.Errorf("the next visit shows the row of the one before")
	}
	if last := built(plain); !last.After(first) {
		t.Errorf("without a visit the row isn't built")
	}
}
