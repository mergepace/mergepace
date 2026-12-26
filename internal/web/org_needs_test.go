package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/route"
)

// #2320: the organization page links main's failing run as the Overview
// does, from the router's status, with no code-host read; none while
// main is green.
func TestOrgFailingRunLink(t *testing.T) {
	t.Parallel()
	for _, green := range []bool{false, true} {
		s := overviewServer(t)
		src := &ovSource{green: green}
		store, _ := lease.Open("")
		s.Router = &route.Router{Src: src, Leases: store, Config: s.Config, Now: time.Now}
		ctx := context.Background()
		if _, err := s.Router.Status(ctx, overviewRepo); err != nil { // the router's own read
			t.Fatal(err)
		}
		before := src.reads()
		row, needs, _ := s.orgSnapshotRow(ctx, overviewRepo, orgRow{Name: overviewRepo})
		if n := src.reads() - before; n != 0 {
			t.Errorf("green %v: %d code host reads for the row, want none", green, n)
		}
		var red []orgNeed
		for _, n := range needs {
			if n.red {
				red = append(red, n)
			}
		}
		if green {
			if row.red || len(red) != 0 {
				t.Errorf("green main: red %v, needs %+v", row.red, red)
			}
			continue
		}
		if !row.red || len(red) != 1 || red[0].Link != "https://ci.example/run/9" {
			t.Errorf("red main: red %v, needs %+v, want the failing run's link", row.red, red)
		}
	}
}

// #2524: a "Needs you" link to the code host opens with rel="noopener
// noreferrer", as the other outside links do; one on this site doesn't need it.
func TestOrgNeedsYouLinksAreNoopener(t *testing.T) {
	t.Parallel()

	app, _ := orgSite(t)
	got := renderOrg(t, app, orgData{
		NeedsYou:  []orgNeed{{Text: "a/b #1 Fix: review it", Link: "https://git.example/a/b/pull/1"}, {Text: "a/b: Setup", Link: "/settings?repo=a/b&open=setup"}},
		NeedsMore: []orgNeed{{Text: "c/d #2 Fix: review it", Link: "https://git.example/c/d/pull/2"}},
	})
	for _, want := range []string{
		`<a href="https://git.example/a/b/pull/1" rel="noopener noreferrer">`,
		`<a href="https://git.example/c/d/pull/2" rel="noopener noreferrer">`,
		`<a href="/settings?repo=a/b&amp;open=setup">`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s", want)
		}
	}
}

// #4128: the table's Needs you counts what Today lists for the repository
// (including its Setup steps) plus its conflicts and
// alerts, one thing each and once (listed); the cell is
// "—" for nothing.
func TestOrgNeedsCell(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		row  orgRow
		want string
	}{
		{orgRow{}, "—"},
		{orgRow{needs: 2}, "2"},
		{orgRow{needs: 2, conflictN: 1, alertN: 4}, "4"},
		{orgRow{conflictN: 3}, "1"},
		{orgRow{alertN: 5}, "1"},
		{orgRow{needs: 4, conflictN: 3, alertN: 5, listed: true}, "4"},
	} {
		if got := orgNeedsCell(c.row); got != c.want {
			t.Errorf("%+v: %q, want %q", c.row, got, c.want)
		}
	}
}

// A test pattern waiting for an admin shows in the organization's Needs you
// as it does on the repository's Today, with a link to it (#3677).
func TestOrgNeedsYouShowsWaitingTestFiles(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	ctx := context.Background()
	if _, err := s.Router.Status(ctx, "acme/app"); err != nil { // fills the router's snapshot
		t.Fatal(err)
	}
	if _, err := s.Router.OpenPulls(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	q := s.queue()
	q.mu.Lock()
	q.keepPatternsLocked("acme/app", principles.Patterns{Waiting: []string{"**/*.spec.js"}})
	q.mu.Unlock()

	_, needs, _ := s.orgSnapshotRow(ctx, "acme/app", orgRow{})
	want := "acme/app: Looser: new test files found: **/*.spec.js. Accept to count them as tests."
	for _, n := range needs {
		if n.Text == want {
			if n.Link != "/r/acme/app#waiting" {
				t.Errorf("link %q, want /r/acme/app#waiting", n.Link)
			}
			return
		}
	}
	t.Errorf("Needs you %+v has no %q", needs, want)
}
