package web

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/replay"
)

func TestOrgStates(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		red         bool
		setup       int
		known       bool
		tasks       int
		going, tone string
	}{
		{true, 2, true, 0, goingRed, toneRed},
		{false, 1, true, 0, goingSetup, toneAmber},
		{false, 0, true, 0, goingIdle, toneGrey},
		{false, 0, true, 3, goingOK, toneGreen},
		{false, 0, false, 0, goingOK, toneGreen},
	} {
		g, tone := orgStateOf(c.red, c.setup, c.known, c.tasks)
		if g != c.going || tone != c.tone {
			t.Errorf("%+v: got %q/%q, want %q/%q", c, g, tone, c.going, c.tone)
		}
	}
}

func TestOrgNoDataAndNoExtraReads(t *testing.T) {
	t.Parallel()

	s, reads := orgSite(t)
	ctx := context.Background()
	// Nothing cached yet: every number is "—" and the host isn't read.
	o := s.orgPage(ctx, []string{"acme/app", "acme/other"})
	if n := reads.Load(); n != 0 {
		t.Fatalf("a visit with nothing cached made %d host reads", n)
	}
	for _, g := range o.Groups {
		for _, r := range g.Rows {
			if r.Going != goingNone || r.Agents != "—" || r.TimeToMerge != "—" || r.Needs != "—" {
				t.Errorf("%s: want dashes, got %+v", r.Name, r)
			}
		}
	}
	// Once the router holds acme/app, visiting reads nothing more, even
	// for a pull request whose merge check would fail.
	if _, err := s.Router.Status(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	after := reads.Load()
	s.orgPage(ctx, []string{"acme/app", "acme/other"})
	s.orgPage(ctx, []string{"acme/app", "acme/other"})
	if reads.Load() != after {
		t.Errorf("visits made %d extra host reads", reads.Load()-after)
	}
	o = s.orgPage(ctx, []string{"acme/app", "acme/other"})
	var app orgRow
	for _, r := range o.Groups[0].Rows {
		if r.Name == "acme/app" {
			app = r
		}
	}
	if app.Going == goingNone {
		t.Errorf("acme/app has data but shows %+v", app)
	}
}

// On a server that isn't young, a repository with no numbers whose read
// Mergepace started still counts as loading: the tiles show "—" with the
// "Still getting the numbers" line and fill in when it ends (#3046). An
// idle one beside it still shows zeros.
func TestOrgLoadingWhileReadRunsNotYoung(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	now := s.started.Add(orgLoadingFor)
	s.Now = func() time.Time { return now }
	ctx := context.Background()
	s.mu.Lock()
	s.jobs["r"] = &job{ID: "r", Repo: "acme/app", Days: 7, Started: now}
	s.mu.Unlock()
	o := s.orgPage(ctx, []string{"acme/app"})
	body := renderOrg(t, s, o)
	if o.Loading != 1 || o.Refresh == 0 || !strings.Contains(body, "Still getting the numbers for 1 repository.") {
		t.Errorf("loading = %d, refresh = %d with a read running:\n%s", o.Loading, o.Refresh, body)
	}
	for _, label := range []string{"Agents working", "Waiting for you", "Tests failing on main"} {
		if got := orgTile(t, body, label); got != "—" {
			t.Errorf("%s tile = %q with a read running, want —", label, got)
		}
	}
	// Another repository with no read running is idle: not loading.
	o = s.orgPage(ctx, []string{"acme/other"})
	if o.Loading != 0 {
		t.Errorf("idle repository counted as loading: %d", o.Loading)
	}
	// The read ends: the numbers are real again.
	s.mu.Lock()
	s.jobs["r"].Done = true
	s.mu.Unlock()
	o = s.orgPage(ctx, []string{"acme/app"})
	body = renderOrg(t, s, o)
	if o.Loading != 0 || strings.Contains(body, "Still getting the numbers") {
		t.Errorf("still loading after the read ended:\n%s", body)
	}
	if got := orgTile(t, body, "Agents working"); got != "0" {
		t.Errorf("Agents working tile = %q after the read ended, want 0", got)
	}
}

// A repository whose numbers are held but whose 7-day report isn't isn't
// "Still getting the numbers" (#1916): only "Merged this week" and the
// group's merged count say they're partial, as "—" or "at least N".
func TestOrgMissingReportOnly(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	s.runReport = func(j *job) { j.Done, j.Err = true, "x" } // fails at once: nothing is being read
	now := s.started
	s.Now = func() time.Time { return now }
	ctx := context.Background()
	if _, err := s.Router.Status(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	o := s.orgPage(ctx, []string{"acme/app"})
	body := renderOrg(t, s, o)
	if o.Loading != 0 || o.MergedLoading != 1 || strings.Contains(body, "Still getting the numbers") {
		t.Errorf("loading = %d/%d with only the report missing:\n%s", o.Loading, o.MergedLoading, body)
	}
	if got := orgTile(t, body, "Merged this week"); got != "—" {
		t.Errorf("Merged this week tile = %q with no report held, want —", got)
	}
	// Its read failed: a later visit neither starts it again soon nor
	// keeps fetching (#1980).
	now = now.Add(orgReportGap)
	if o := s.orgPage(ctx, []string{"acme/app"}); o.Refresh != 0 {
		t.Errorf("refresh %d with only a failed report read", o.Refresh)
	}
	if got := o.Groups[0].Summary; got != "1 repository · — merged" {
		t.Errorf("group summary = %q with no report held", got)
	}

	// One report held, another repository still loading: a partial count.
	s.mu.Lock()
	s.jobs["a"] = &job{ID: "a", Repo: "acme/app", Days: 7, Done: true, Started: now, Report: &replay.Report{PullsMerged: 3}}
	s.mu.Unlock()
	o = s.orgPage(ctx, []string{"acme/app", "acme/other"})
	body = renderOrg(t, s, o)
	if got := orgTile(t, body, "Merged this week"); got != "at least 3" {
		t.Errorf("Merged this week tile = %q, want at least 3", got)
	}
	if got := o.Groups[0].Summary; got != "2 repositories · at least 3 merged" {
		t.Errorf("group summary = %q, want at least 3", got)
	}

	// Past the loading window the counts are real.
	now = now.Add(orgLoadingFor)
	o = s.orgPage(ctx, []string{"acme/app", "acme/other"})
	if got := o.Groups[0].Summary; got != "2 repositories · 3 merged" {
		t.Errorf("group summary = %q past the loading window", got)
	}
}

// The loading window runs from the copy's start, not from the first
// visit: a long-running copy's first visit shows an idle repository's
// zeros at once (#1897).
func TestOrgLoadingFromStart(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	if !s.young(s.started) || s.young(s.started.Add(orgLoadingFor)) {
		t.Fatalf("young isn't measured from the start (%v)", s.started)
	}
	later := s.started.Add(time.Hour)
	s.Now = func() time.Time { return later }
	o := s.orgPage(context.Background(), []string{"acme/idle"})
	if o.Loading != 0 || o.MergedLoading != 0 || o.LoadingText != "" || o.Refresh != 0 {
		t.Errorf("first visit an hour after the start shows loading: %+v", o)
	}
	if (&Server{}).young(time.Now()) {
		t.Error("a server not made by New counts as young")
	}
}

// While some repositories load, a total above 0 is "at least N" on every
// tile, never a partial count that looks whole (#1897, #1916).
func TestOrgTotalsFloorWhileLoading(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	body := renderOrg(t, s, orgData{Loading: 1, MergedLoading: 1, Agents: 2, Merged: 5, Needs: 3, Red: 1})
	for label, want := range map[string]string{"Agents working": "at least 2", "Merged this week": "at least 5", "Waiting for you": "at least 3", "Tests failing on main": "at least 1"} {
		if got := orgTile(t, body, label); got != want {
			t.Errorf("%s tile = %q, want %q", label, got, want)
		}
	}
	body = renderOrg(t, s, orgData{Agents: 2, Merged: 5, Needs: 3, Red: 1})
	for label, want := range map[string]string{"Agents working": "2", "Merged this week": "5", "Waiting for you": "3", "Tests failing on main": "1"} {
		if got := orgTile(t, body, label); got != want {
			t.Errorf("%s tile = %q with every number held, want %q", label, got, want)
		}
	}
}

func TestOrgOrderAndTotals(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	s.Now = func() time.Time { return overviewNow }
	// A stored report gives the merged count and the time to merge.
	s.mu.Lock()
	s.jobs["a"] = &job{ID: "a", Repo: "acme/app", Days: 7, Done: true, Started: overviewNow,
		Report: &replay.Report{PullsMerged: 4, MergeHoursMedian: 2}}
	s.mu.Unlock()
	var repos []string
	for i := 12; i >= 1; i-- {
		repos = append(repos, fmt.Sprintf("acme/r%02d", i))
	}
	repos = append(repos, "acme/app")
	o := s.orgPage(context.Background(), repos)
	if len(o.Groups) != 1 || !o.Groups[0].Plain {
		t.Fatalf("groups: %+v", o.Groups)
	}
	if g := o.Groups[0]; len(g.Rows) != 13 || g.Rows[0].Name != "acme/app" {
		t.Errorf("want all 13 in one list, slowest first: %d, first %q", len(g.Rows), g.Rows[0].Name)
	}
	if o.Merged != 4 {
		t.Errorf("merged = %d, want 4", o.Merged)
	}
	html := renderOrg(t, s, o)
	for _, want := range []string{"All repositories", "Numbers for the last 7 days, updated", "Slowest first · this week", "Agents working", "Merged this week",
		"Waiting for you", "Tests failing on main", "Time to merge", "2 h"} {
		if !strings.Contains(html, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

func TestOrgProblemsFirstAndOrganizations(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	o := s.orgPage(context.Background(), []string{"b/x", "a/y"})
	if len(o.Groups) != 2 || o.Groups[0].Name != "a" || o.Groups[1].Name != "b" {
		t.Errorf("with two organizations each gets its own group: %+v", o.Groups)
	}
	if orgRank(goingRed) >= orgRank(goingSetup) || orgRank(goingSetup) >= orgRank(goingPaused) || orgRank(goingPaused) != orgRank(goingNoStarts) || orgRank(goingPaused) >= orgRank(goingIdle) || orgRank(goingIdle) >= orgRank(goingOK) || orgRank(goingOK) >= orgRank(goingNone) {
		t.Error("problems must sort before everything else")
	}
}

// Once the router's snapshot of a repository expires, the page keeps its
// last row (and says how old it is) for orgKeptFor, reading nothing; after
// that it shows "—" again.
func TestOrgKeepsLastRow(t *testing.T) {
	t.Parallel()

	s, reads := orgSite(t)
	ctx := context.Background()
	var mu sync.Mutex
	now := time.Now()
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	s.Now, s.Router.Now = clock, clock
	if _, err := s.Router.Status(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	t0 := clock()
	row := func(o orgData) orgRow {
		t.Helper()
		for _, g := range o.Groups {
			for _, r := range g.Rows {
				if r.Name == "acme/app" {
					return r
				}
			}
		}
		t.Fatal("acme/app isn't listed")
		return orgRow{}
	}
	first := row(s.orgPage(ctx, []string{"acme/app"}))
	if first.Going == goingNone {
		t.Fatalf("with a snapshot: %+v", first)
	}
	advance(2 * time.Minute) // the snapshot expired
	before := reads.Load()
	o := s.orgPage(ctx, []string{"acme/app"})
	if got := row(o); got.Going != first.Going || got.Agents != first.Agents || got.Needs != first.Needs || got.Setup != first.Setup {
		t.Errorf("after the snapshot expired: %+v, want the last row %+v", got, first)
	}
	if !o.Updated.Equal(t0) {
		t.Errorf("updated %v, want when the kept row was made (%v)", o.Updated, t0)
	}
	if reads.Load() != before {
		t.Errorf("showing the kept row made %d host reads", reads.Load()-before)
	}
	advance(orgKeptFor)
	if got := row(s.orgPage(ctx, []string{"acme/app"})); got.Going != goingNone || got.Agents != "—" {
		t.Errorf("after orgKeptFor: %+v, want dashes", got)
	}
}

// The rows kept stay bounded: past orgKeptMax the oldest goes, and rows
// older than orgKeptFor go first.
func TestOrgKeptBounded(t *testing.T) {
	t.Parallel()

	var k orgKept
	now := time.Now()
	for i := 0; i < orgKeptMax; i++ {
		k.put(fmt.Sprintf("acme/r%d", i), orgRow{}, nil, now.Add(time.Duration(i)*time.Millisecond))
	}
	k.put("acme/new", orgRow{}, nil, now.Add(time.Hour))
	if len(k.m) != orgKeptMax {
		t.Fatalf("%d rows kept, want %d", len(k.m), orgKeptMax)
	}
	if _, ok := k.get("acme/r0", now.Add(time.Hour)); ok {
		t.Error("the oldest row wasn't dropped")
	}
	if _, ok := k.get("ACME/new", now.Add(time.Hour)); !ok {
		t.Error("the new row isn't kept")
	}
	k.put("acme/later", orgRow{}, nil, now.Add(orgKeptFor+time.Minute))
	if len(k.m) != 2 {
		t.Errorf("rows older than orgKeptFor weren't all dropped: %d left", len(k.m))
	}
}

// At most orgWorkers rows are built at once, and every row comes back in
// the repositories' order.
func TestOrgRowsBuiltAtMostWorkersAtOnce(t *testing.T) {
	t.Parallel()

	var repos []string
	for i := range 3*orgWorkers + 1 {
		repos = append(repos, fmt.Sprintf("acme/r%02d", i))
	}
	var mu sync.Mutex
	now, peak := 0, 0
	var rows []orgBuilt
	// On fake time every row's build is held for 2 ms, so all the workers
	// that can run are inside the build together.
	synctest.Test(t, func(t *testing.T) {
		rows = buildOrgRows(repos, func(repo string) orgBuilt {
			mu.Lock()
			now++
			peak = max(peak, now)
			mu.Unlock()
			time.Sleep(2 * time.Millisecond)
			mu.Lock()
			now--
			mu.Unlock()
			return orgBuilt{row: orgBlankRow(repo)}
		})
	})
	if peak > orgWorkers {
		t.Errorf("%d rows built at once, want at most %d", peak, orgWorkers)
	}
	for i, r := range rows {
		if r.row.Name != repos[i] {
			t.Fatalf("row %d is %q, want %q", i, r.row.Name, repos[i])
		}
	}
}

// A row whose building panics shows what is kept for it (or dashes), and
// the other rows and the server carry on.
func TestOrgRowPanicKeepsThePage(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	at := time.Now().Add(-time.Minute)
	s.orgLast.put("acme/kept", orgRow{Name: "acme/kept", Going: goingOK, Agents: "2"}, nil, at)
	boom := func(context.Context, string) (orgRow, []orgNeed, time.Time) { panic("boom") }
	rows := buildOrgRows([]string{"acme/kept", "acme/new", "acme/fine"}, func(repo string) orgBuilt {
		if repo == "acme/fine" {
			return s.orgRowSafe(context.Background(), repo, s.orgRowFor)
		}
		return s.orgRowSafe(context.Background(), repo, boom)
	})
	if r := rows[0]; r.row.Agents != "2" || !r.at.Equal(at) {
		t.Errorf("panicked row with a kept one: %+v, want the kept row", r)
	}
	if r := rows[1].row; r.Name != "acme/new" || r.Going != goingNone || r.Agents != "—" {
		t.Errorf("panicked row with nothing kept: %+v, want dashes", r)
	}
	if r := rows[2].row; r.Name != "acme/fine" {
		t.Errorf("the next row: %+v", r)
	}
}

// A visit whose context ends partway still shows every row: those built
// after the end show what is kept for them, and nothing reads the code
// host (repository IDs included).
func TestOrgContextEndsPartway(t *testing.T) {
	t.Parallel()

	s, reads := orgSite(t)
	if _, err := s.Router.Status(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	s.orgPage(context.Background(), []string{"acme/app"}) // keeps acme/app's row
	before := reads.Load()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	repos := []string{"acme/a1", "acme/a2", "acme/app", "acme/a3"}
	built := 0
	var mu sync.Mutex
	rows := buildOrgRows(repos, func(repo string) orgBuilt {
		mu.Lock()
		built++
		if built == 2 {
			cancel()
		}
		mu.Unlock()
		return s.orgRowSafe(keptIDsOnly(ctx), repo, s.orgRowFor)
	})
	if len(rows) != len(repos) {
		t.Fatalf("%d rows, want %d", len(rows), len(repos))
	}
	for i, r := range rows {
		if r.row.Name != repos[i] {
			t.Errorf("row %d: %q, want %q", i, r.row.Name, repos[i])
		}
	}
	if !rows[2].row.hasData {
		t.Errorf("acme/app after the end: %+v, want its kept row", rows[2].row)
	}
	if n := reads.Load() - before; n != 0 {
		t.Errorf("%d code host reads after the visit's context ended", n)
	}
}

// #4129: only the rows on the page shown are built for a visit; the others
// count with the row an earlier visit built (within orgFactsFresh), so the
// answer card still counts every repository.
func TestOrgBuildsOnlyThePageShown(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	s.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	repos := orgRepos("acme", 300)
	needy := map[string]bool{"acme/r299": true} // on the last page
	var builds atomic.Int64
	build := orgFakeBuild(s, needy, &builds)
	req := httptest.NewRequest("GET", "/", nil)
	visit := func(v orgView) (orgData, int64) {
		builds.Store(0)
		o := s.orgForView(context.Background(), req, repos, v, build)
		return o, builds.Load()
	}
	if _, n := visit(orgView{Show: orgShowAll, Page: 1}); n != 300 {
		t.Errorf("first visit built %d rows, want every one (300): none is kept yet", n)
	}
	for _, v := range []orgView{
		{Show: orgShowAll, Page: 2},
		{Show: orgShowAll, Page: 1},
		{Q: "r1", Show: orgShowAll, Page: 3},
		{Show: orgShowNeeds, Page: 1},
	} {
		o, n := visit(v)
		if n != int64(o.Shown) || n > orgPageSize {
			t.Errorf("%+v built %d rows, want the %d on the page", v, n, o.Shown)
		}
		if o.Answer.Lead != "1 repository needs you" || o.Answer.OpenRepo != "acme/r299" {
			t.Errorf("%+v: the answer card doesn't count the last page: %+v", v, o.Answer)
		}
	}
	// Past orgFactsFresh a row kept counts no more: it is built again.
	mu.Lock()
	now = now.Add(orgFactsFresh)
	mu.Unlock()
	if _, n := visit(orgView{Show: orgShowAll, Page: 2}); n != 300 {
		t.Errorf("past orgFactsFresh a visit built %d rows, want 300", n)
	}
}
