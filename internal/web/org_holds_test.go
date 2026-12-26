package web

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/route"
)

// A visit to a copy of the server that holds no numbers yet shows "—" in
// the totals, says the numbers are coming and fetches them again by
// itself, never a 0 that looks real (#1880, #1897). Once the copy isn't
// young, a repository still not held is idle: the totals are real and
// the line doesn't show.
func TestOrgTotalsWithNoNumbersHeld(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	now := s.started
	s.Now = func() time.Time { return now }
	ctx := context.Background()
	o := s.orgPage(ctx, []string{"acme/app", "acme/other"})
	if o.Loading != 2 || o.MergedLoading != 2 {
		t.Fatalf("loading = %d, merged loading = %d, want 2 and 2", o.Loading, o.MergedLoading)
	}
	body := renderOrg(t, s, o)
	for _, label := range []string{"Agents working", "Merged this week", "Waiting for you", "Tests failing on main"} {
		if got := orgTile(t, body, label); got != "—" {
			t.Errorf("%s tile = %q, want —", label, got)
		}
	}
	if !strings.Contains(body, "Still getting the numbers for 2 repositories.") || strings.Contains(body, "eload") {
		t.Errorf("page doesn't say the numbers are coming, or asks to reload:\n%s", body)
	}
	if want := `hx-get="/home/part" hx-trigger="load delay:` + strconv.Itoa(orgRefreshAfter) + `s"`; !strings.Contains(body, want) {
		t.Errorf("page doesn't fetch its numbers again by itself (%s):\n%s", want, body)
	}

	// Once every repository's numbers and 7-day report are held, the
	// totals are real and the page stops fetching.
	if _, err := s.Router.Status(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.jobs["a"] = &job{ID: "a", Repo: "acme/app", Days: 7, Done: true, Started: now, Report: &replay.Report{}}
	s.mu.Unlock()
	o = s.orgPage(ctx, []string{"acme/app"})
	body = renderOrg(t, s, o)
	if o.Loading != 0 || o.MergedLoading != 0 || o.Refresh != 0 || strings.Contains(body, "Still getting the numbers") || strings.Contains(body, `hx-trigger="load delay`) {
		t.Errorf("loading = %d/%d with every number held:\n%s", o.Loading, o.MergedLoading, body)
	}
	if got := orgTile(t, body, "Agents working"); got != strconv.Itoa(o.Agents) {
		t.Errorf("Agents working tile = %q, want %d", got, o.Agents)
	}
	if got := orgTile(t, body, "Merged this week"); got != "0" {
		t.Errorf("Merged this week tile = %q with a report of 0 held, want 0", got)
	}

	// An idle repository stays unheld past the loading window: its
	// zeros are real, and fetching again would never bring other numbers.
	now = now.Add(orgLoadingFor)
	o = s.orgPage(ctx, []string{"acme/app", "acme/other"})
	body = renderOrg(t, s, o)
	if o.Loading != 0 || o.MergedLoading != 0 || o.Refresh != 0 || strings.Contains(body, "Still getting the numbers") {
		t.Errorf("loading = %d/%d past the loading window:\n%s", o.Loading, o.MergedLoading, body)
	}
	for label, want := range map[string]int{"Agents working": o.Agents, "Merged this week": o.Merged, "Waiting for you": o.Needs, "Tests failing on main": o.Red} {
		if got := orgTile(t, body, label); got != strconv.Itoa(want) {
			t.Errorf("%s tile = %q past the loading window, want %d", label, got, want)
		}
	}
}

// All repositories reuses only the merge decisions held for the
// repository ID kept now. When the kept ID ran out, a decision made from
// it would say "ID unknown" and take the place of the fresh one the merge
// check holds: none is reused, and the held ones stay as they are.
func TestOrgKeepsHeldDecisionsWhenTheIDIsntKept(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	ctx := context.Background()
	if _, err := s.Router.Status(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	open, err := s.Router.OpenPulls(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if len(open) == 0 {
		t.Fatal("the fake code host has no open pull request")
	}
	idKey := s.GitHub.Host() + "/42"
	now := s.Now()
	held := map[string]*mergeEntry{}
	s.mu.Lock()
	s.merges = map[string]*mergeEntry{}
	for _, p := range open {
		e := &mergeEntry{at: now, repoID: idKey, done: make(chan struct{})}
		close(e.done)
		k := "acme/app#" + strconv.Itoa(p.Number)
		s.merges[k], held[k] = e, e
	}
	s.mu.Unlock()

	kctx := keptIDsOnly(ctx)
	if got := s.withKeptCheckHeld(kctx, "acme/app", open); len(got) != 0 {
		t.Fatalf("ID not kept: reused %d decisions, want none", len(got))
	}
	s.orgPage(ctx, []string{"acme/app"})
	s.mu.Lock()
	for k, e := range held {
		if s.merges[k] != e {
			t.Errorf("%s: the held decision was replaced", k)
		}
	}
	s.mu.Unlock()

	// Once the ID is kept, the decisions held for it are reused; one for
	// another ID, or about to run out, isn't.
	if _, err := s.RepoIDs.Current(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	if got := s.withKeptCheckHeld(kctx, "acme/app", open); len(got) != len(open) {
		t.Fatalf("ID kept: reused %d of %d decisions", len(got), len(open))
	}
	first := "acme/app#" + strconv.Itoa(open[0].Number)
	s.mu.Lock()
	s.merges[first] = &mergeEntry{at: now, repoID: s.GitHub.Host() + "/41", done: held[first].done}
	s.mu.Unlock()
	if got := s.withKeptCheckHeld(kctx, "acme/app", open[:1]); len(got) != 0 {
		t.Fatal("a decision for another ID reused")
	}
	s.mu.Lock()
	s.merges[first] = &mergeEntry{at: now.Add(-mergeCacheFor + heldMargin/2), repoID: idKey, done: held[first].done}
	s.mu.Unlock()
	if got := s.withKeptCheckHeld(kctx, "acme/app", open[:1]); len(got) != 0 {
		t.Fatal("a decision about to run out reused")
	}
}

// A repository whose only waiting item is a task held for a person counts
// it in its needs on All repositories, one line per task, linking to the
// Overview; with nothing cached it reads nothing more from the code host
// (#2680).
func TestOrgCountsHeldTasks(t *testing.T) {
	t.Parallel()

	_, app, _, _ := heldSite(t, "write")
	ctx := context.Background()
	if len(app.heldNow(ctx, "acme/app", false)) != 0 {
		t.Fatal("held tasks read without a cached task list")
	}
	waitsFor(t, app, "#50") // the queue is now cached
	_, needs, _ := app.orgSnapshotRow(ctx, "acme/app", orgRow{})
	var held []orgNeed
	for _, n := range needs {
		if strings.Contains(n.Text, "task #") {
			held = append(held, n)
		}
	}
	if len(held) != 3 {
		t.Fatalf("want 3 held lines (#50, #51, #52), got %+v", needs)
	}
	if want := "acme/app: task #50 CI tweak waits for you to allow it"; held[0].Text != want || held[0].Link != "/r/acme/app" {
		t.Errorf("got %+v, want %q linking to the Overview", held[0], want)
	}
	if !strings.Contains(held[2].Text, "needs its Paths line corrected") {
		t.Errorf("an unreadable Paths line says so: %q", held[2].Text)
	}
}

// A task given back twice with no pull request stays in All repositories'
// held lines, with its own wording and one next action (#5339), not "waits
// for you to allow it".
func TestOrgHeldLineGivenBack(t *testing.T) {
	t.Parallel()
	rows := heldRowsWith(changeLinks{Web: "https://example.test"}, "acme/app", []route.Queued{
		{Ref: "#60", Title: "Tidy", Number: 60, WaitsFor: route.GivenBackWaits},
		{Ref: "#61", Title: "CI tweak", Number: 61, WaitsFor: route.NeedsPersonWaits, Paths: []string{"a/x.go"}},
	}, nil)
	if len(rows) != 2 {
		t.Fatalf("want both rows, got %+v", rows)
	}
	got := heldWaits(rows[0])
	if want := "was given back twice with no pull request: hand it out again on Today, or close it"; got != want {
		t.Errorf("given back: %q, want %q", got, want)
	}
	if got := heldWaits(rows[1]); got != "waits for you to allow it" {
		t.Errorf("allow wording changed: %q", got)
	}
}
