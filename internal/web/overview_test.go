package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/ui"
)

const overviewRepo = "acme/app"

var overviewNow = time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)

func overviewServer(t *testing.T) *Server {
	t.Helper()
	app, err := New(&github.Client{}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.pickerHost = &pickerFake{head: "h1"} // the found entries read no real host
	app.Now = func() time.Time { return overviewNow }
	app.Events = &events.Log{}
	return app
}

// seedDecision puts a merge decision in the cache, as decideMerge would
// have made it a few seconds ago.
func seedDecision(s *Server, n int, f mergerule.Facts, d mergerule.Decision, err error) {
	done := make(chan struct{})
	close(done)
	ans := mergeAnswer{Repo: overviewRepo, PR: n, Decision: d, facts: f, hasFacts: err == nil}
	s.mu.Lock()
	if s.merges == nil {
		s.merges = map[string]*mergeEntry{}
	}
	s.merges[strings.ToLower(overviewRepo)+"#"+ovNum(n)] = &mergeEntry{at: overviewNow, ans: ans, err: err, done: done}
	s.mu.Unlock()
}

func ovNum(n int) string { return strconv.Itoa(n) }

func pull(n int, title string) github.PullRequest {
	return github.PullRequest{Number: n, Title: title}
}

func TestOverviewStatesAndOrder(t *testing.T) {
	t.Parallel()

	s := overviewServer(t)
	pass := mergerule.Facts{CI: mergerule.Passing, CIState: "passing"}
	seedDecision(s, 10, mergerule.Facts{CIState: "pending"}, mergerule.Decision{}, nil)
	seedDecision(s, 11, mergerule.Facts{CIState: "failing"}, mergerule.Decision{}, nil)
	seedDecision(s, 12, pass, mergerule.Decision{Allowed: true}, nil)
	seedDecision(s, 13, pass, mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}, nil)
	changes := pass
	changes.ChangesAsked = true
	seedDecision(s, 14, changes, mergerule.Decision{}, nil)
	seedDecision(s, 15, pass, mergerule.Decision{Needs: "A person to look."}, nil)
	seedDecision(s, 16, mergerule.Facts{CIState: "passing", Draft: true}, mergerule.Decision{}, nil)
	seedDecision(s, 17, mergerule.Facts{}, mergerule.Decision{}, errors.New("host down"))

	open := []github.PullRequest{pull(10, "a"), pull(11, "b"), pull(12, "c"), pull(13, "d"), pull(14, "e"), pull(15, "f"), pull(16, "g"), pull(17, "h")}
	o := s.overviewOf(context.Background(), overviewRepo, neutral(open), false, nil)

	want := []struct {
		n     int
		phase string
		state string
		next  string
	}{
		{12, stats.PhaseReady, "Ready to merge", "The agent merges it on its next run, or you can merge it on GitHub now."},
		{13, stats.PhaseReviewAgent, "Waiting for the reviewer", "Tests passed. A reviewer agent reads it next."},
		// Opened by no agent: nobody is coming, so it is its author's turn.
		{14, stats.PhaseChangesAsked, "Changes asked", "Yours: the reviewer asks for changes, and no agent is coming to make them."},
		{11, stats.PhaseTestsFailed, "Tests failing", "Yours: its tests fail, and no agent is coming to fix them."},
		{10, stats.PhaseTests, "Tests running", ""},
		{15, stats.PhaseHeld, "Held by the rules", "A person to look."},
		{16, stats.PhaseDraft, "Draft", "It is still a draft."},
		{17, stateUnknown, "Couldn't check", "Mergepace couldn't check this one yet. Try again in a minute."},
	}
	if got := overviewNext(stats.PhaseReady, mergeAnswer{}, "", true); got != "It is ready. Mergepace merges it next." {
		t.Errorf("ready, where Mergepace merges: %q", got)
	}
	if len(o.Pulls) != len(want) {
		t.Fatalf("got %d pull requests, want %d: %+v", len(o.Pulls), len(want), o.Pulls)
	}
	for i, w := range want {
		g := o.Pulls[i]
		if g.Number != w.n || g.Phase != w.phase || g.State != w.state || g.Next != w.next {
			t.Errorf("row %d = #%d %s %q %q, want #%d %s %q %q", i, g.Number, g.Phase, g.State, g.Next, w.n, w.phase, w.state, w.next)
		}
		if g.Link != "https://github.com/acme/app/pull/"+ovNum(g.Number) {
			t.Errorf("row %d link = %q", i, g.Link)
		}
	}
	if len(o.ForYou) != 2 || o.ForYou[0].Number != 14 || o.ForYou[1].Number != 11 {
		t.Errorf("ForYou = %+v, want the two the author has to fix", o.ForYou)
	}
	if o.MainRed != nil {
		t.Errorf("MainRed = %+v while main is green", o.MainRed)
	}
}

// seedConflict is seedDecision for a head that conflicts with base.
func seedConflict(s *Server, n int, f mergerule.Facts, d mergerule.Decision, base string) {
	seedDecision(s, n, f, d, nil)
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.merges[strings.ToLower(overviewRepo)+"#"+ovNum(n)]
	e.ans.conflict, e.ans.base = true, base
}

// A pull request that conflicts with its base branch says so: GitHub starts
// no pull request tests on it, so "Tests running" would stay for as long as it
// is open. What tests or a review already said of the head, and what waits for
// a person, stays.
func TestOverviewSaysAConflict(t *testing.T) {
	t.Parallel()

	s := overviewServer(t)
	pass := mergerule.Facts{CI: mergerule.Passing, CIState: "passing"}
	person := mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.People, People: 1}}
	changes := pass
	changes.ChangesAsked = true
	const next = "It can't merge until main is merged into its branch and the conflict is fixed."
	cases := []struct {
		f           mergerule.Facts
		d           mergerule.Decision
		phase, next string
		state       string
	}{
		{mergerule.Facts{CIState: "none"}, mergerule.Decision{}, stateConflict, next, "Conflicts with main"},
		{mergerule.Facts{CIState: "pending"}, mergerule.Decision{}, stateConflict, next, "Conflicts with main"},
		{pass, mergerule.Decision{Allowed: true}, stateConflict, next, "Conflicts with main"},
		{pass, mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}, stateConflict, next, "Conflicts with main"},
		{mergerule.Facts{CIState: "failing"}, mergerule.Decision{}, stats.PhaseTestsFailed, "Yours: its tests fail, and no agent is coming to fix them.", "Tests failing"},
		{changes, mergerule.Decision{}, stats.PhaseChangesAsked, "Yours: the reviewer asks for changes, and no agent is coming to make them.", "Changes asked"},
		{pass, person, stats.PhaseReviewPeople, "It needs 1 person to approve it on GitHub.", "Waiting for people"},
		{mergerule.Facts{CIState: "none", Draft: true}, mergerule.Decision{}, stats.PhaseDraft, "It is still a draft.", "Draft"},
	}
	var open []github.PullRequest
	for i, c := range cases {
		seedConflict(s, 30+i, c.f, c.d, "main")
		open = append(open, pull(30+i, "x"))
	}
	seedConflict(s, 50, mergerule.Facts{CIState: "none"}, mergerule.Decision{}, "") // its base branch isn't known
	seedDecision(s, 51, mergerule.Facts{CIState: "pending"}, mergerule.Decision{}, nil)
	o := s.overviewOf(context.Background(), overviewRepo, neutral(append(open, pull(50, "x"), pull(51, "x"))), false, nil)
	got := map[int]overviewPull{}
	var order []int
	for _, p := range o.Pulls {
		got[p.Number] = p
		order = append(order, p.Number)
	}
	for i, c := range cases {
		if g := got[30+i]; g.Phase != c.phase || g.State != c.state || g.Next != c.next || g.NextHref != "" || g.YouMerge {
			t.Errorf("case %d: %+v, want %s %q %q", i, g, c.phase, c.state, c.next)
		}
	}
	if g := got[50]; g.State != "Conflicts with its base branch" || g.Next != "It can't merge until its base branch is merged into its branch and the conflict is fixed." {
		t.Errorf("base not known: %q %q", g.State, g.Next)
	}
	// After failing tests, before what moves by itself.
	if slices.Index(order, 30) < slices.Index(order, 34) || slices.Index(order, 30) > slices.Index(order, 51) {
		t.Errorf("order %v: a conflict goes after failing tests and before running ones", order)
	}
	// The board and the pull request's page say the same words.
	if col, state, note := (liveData{}).pullPlace(got[30]); col != colPull || state != ui.StateHold || note != "conflicts with main" {
		t.Errorf("on Work: column %d, %q, %q", col, state, note)
	}
	if names := o.conflicts(); len(names) != 5 || names[0].Number != 30 {
		t.Errorf("conflicts: %+v", names)
	}
}

func TestOverviewWaitsForPeople(t *testing.T) {
	t.Parallel()

	s := overviewServer(t)
	f := mergerule.Facts{CI: mergerule.Passing, CIState: "passing", Reviewers: []string{"rev"}}
	d := mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.People, People: 2}}
	seedDecision(s, 20, f, d, nil)
	seedDecision(s, 21, f, mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.People, People: 1}}, nil)
	seedDecision(s, 22, mergerule.Facts{CIState: "pending"}, mergerule.Decision{}, nil)

	o := s.overviewOf(context.Background(), overviewRepo, neutral([]github.PullRequest{pull(22, "x"), pull(21, "y"), pull(20, "z")}), false, nil)
	if len(o.ForYou) != 2 || o.ForYou[0].Number != 20 || o.ForYou[1].Number != 21 {
		t.Fatalf("ForYou = %+v, want #20 and #21", o.ForYou)
	}
	if g := o.ForYou[0]; g.Needs != "needs 2 people to approve it" || g.People != 2 {
		t.Errorf("#20 needs = %q (%d)", g.Needs, g.People)
	}
	if g := o.ForYou[1]; g.Needs != "needs 1 person to approve it" {
		t.Errorf("#21 needs = %q", g.Needs)
	}
	if got, want := o.ForYou[0].Facts, "Tests pass and the reviewer agent approved."; got != want {
		t.Errorf("facts = %q, want %q", got, want)
	}
	if o.Pulls[2].Number != 22 {
		t.Errorf("tests running should come after people: %+v", o.Pulls)
	}
}

func TestOverviewPeopleWithoutNumber(t *testing.T) {
	t.Parallel()

	s := overviewServer(t)
	f := mergerule.Facts{CI: mergerule.Passing, CIState: "passing"}
	seedDecision(s, 30, f, mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.People, People: 0}}, nil)

	o := s.overviewOf(context.Background(), overviewRepo, neutral([]github.PullRequest{pull(30, "x")}), false, nil)
	if len(o.ForYou) != 1 {
		t.Fatalf("ForYou = %+v, want #30", o.ForYou)
	}
	g := o.ForYou[0]
	if g.People != 1 || g.Needs != "needs 1 person to approve it" || g.Next != "It needs 1 person to approve it on GitHub." {
		t.Errorf("#30 = %d %q %q, want 1 person", g.People, g.Needs, g.Next)
	}
}

func TestOverviewMainRed(t *testing.T) {
	t.Parallel()

	s := overviewServer(t)
	at := overviewNow.Add(-90 * time.Minute)
	s.Events.Add(events.Event{At: overviewNow.Add(-5 * time.Hour), Repo: overviewRepo, Kind: events.MainRed, Detail: "aaaaaaaaaaaa"})
	s.Events.Add(events.Event{At: at, Repo: overviewRepo, Kind: events.MainRed, PR: 33, Detail: "bbbbbbbbbbbb"})
	called := 0
	link := func(context.Context) (string, []string) { called++; return "https://ci.example/run/9", nil }

	o := s.overviewOf(context.Background(), overviewRepo, nil, true, link)
	if o.MainRed == nil || !o.MainRed.Since.Equal(at) || o.MainRed.PR != 33 || o.MainRed.RunLink != "https://ci.example/run/9" {
		t.Fatalf("MainRed = %+v", o.MainRed)
	}

	// No pull request named, and no link known.
	s2 := overviewServer(t)
	s2.Events.Add(events.Event{At: at, Repo: overviewRepo, Kind: events.MainRed, Detail: "cccccccccccc"})
	o = s2.overviewOf(context.Background(), overviewRepo, nil, true, func(context.Context) (string, []string) { return "", nil })
	if o.MainRed == nil || o.MainRed.PR != 0 || o.MainRed.RunLink != "" || !o.MainRed.Since.Equal(at) {
		t.Fatalf("MainRed without a pull request = %+v", o.MainRed)
	}

	// Green: nothing, and the run isn't looked up.
	called = 0
	if o = s.overviewOf(context.Background(), overviewRepo, nil, false, link); o.MainRed != nil || called != 0 {
		t.Errorf("green main: MainRed = %+v, link read %d times", o.MainRed, called)
	}
}

// ovSource is a route.Source with main red (unless green) that counts its reads of the
// repository and of main's runs.
type ovSource struct {
	mu         sync.Mutex
	repos, run int
	green      bool // main's newest run passed
}

func (o *ovSource) DefaultBranch(context.Context, string, string) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.repos++
	return "main", nil
}
func (o *ovSource) OpenIssues(context.Context, string, string, string) ([]github.Issue, error) {
	return nil, nil
}
func (o *ovSource) OpenPulls(context.Context, string, string) ([]github.PullRequest, error) {
	return nil, nil
}

func (f *ovSource) OpenChanges(ctx context.Context, owner, name string) ([]codehost.Change, error) {
	return github.NeutralPulls(f.OpenPulls(ctx, owner, name))
}
func (o *ovSource) PullFiles(context.Context, string, string, int) ([]string, error) {
	return nil, nil
}
func (o *ovSource) PullsActiveSince(context.Context, string, string, time.Time) ([]github.PullRequest, error) {
	return nil, nil
}

func (f *ovSource) ChangesActiveSince(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, error) {
	return github.NeutralPulls(f.PullsActiveSince(ctx, owner, name, since))
}
func (o *ovSource) CIRuns(context.Context, string, string, string, int) ([]codehost.Run, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.run++
	if o.green {
		return []codehost.Run{{ID: "10", Name: "ci", Result: codehost.RunPassed, WebURL: "https://ci.example/run/10", Created: overviewNow.Add(-time.Minute)}}, nil
	}
	return []codehost.Run{
		{ID: "9", Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, WebURL: "https://ci.example/run/9", Created: overviewNow.Add(-time.Minute)},
		{ID: "8", Name: "ci", Result: codehost.RunPassed, WebURL: "https://ci.example/run/8", Created: overviewNow.Add(-time.Hour)},
	}, nil
}
func (o *ovSource) QueuedRuns(context.Context, string, string) (int, error) { return 0, nil }

func (o *ovSource) reads() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.repos + o.run
}

// #2292: the failing run's link comes from the router's snapshot: the
// Overview reads nothing of the code host for it.
func TestOverviewFailingLinkReadsNothing(t *testing.T) {
	t.Parallel()
	s := overviewServer(t)
	src := &ovSource{}
	store, _ := lease.Open("")
	s.Router = &route.Router{Src: src, Leases: store, Config: s.Config, Now: time.Now}
	ctx := context.Background()
	if _, err := s.Router.Status(ctx, overviewRepo); err != nil { // the router's own read, as for its signals
		t.Fatal(err)
	}
	before := src.reads()
	for i := 0; i < 3; i++ {
		o, err := s.overviewFor(ctx, overviewRepo)
		if err != nil {
			t.Fatal(err)
		}
		if o.MainRed == nil || o.MainRed.RunLink != "https://ci.example/run/9" {
			t.Fatalf("view %d: MainRed = %+v, want the failing run's link", i, o.MainRed)
		}
	}
	if n := src.reads() - before; n != 0 {
		t.Errorf("%d code host reads for 3 Overview views, want none", n)
	}
}

// forgetLive drops every repository's cached Overview cards, after the
// reads in flight end: a test that changes state and reads /live again at
// once wants cards computed after the change, not the last ones.
func (s *Server) forgetLive() {
	s.live.WG.Wait()
	s.live.Mu.Lock()
	s.live.M = nil
	s.live.Mu.Unlock()
}

// /live answers from the cards kept per repository: a request inside
// liveFresh starts no read; a later one gets the last cards at once and
// starts one read, whose result the next request shows (#2773). The clock
// is fake: nothing here depends on how long a read takes.
func TestLiveAnswersFromCache(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	now := time.Now()
	app.Now = func() time.Time { return now }
	live := srv.URL + "/r/acme/app/live"
	if _, body := get(t, noFollow(), live); !strings.Contains(body, "No agent is working here") {
		t.Fatalf("first read:\n%s", body)
	}
	app.Router.Next(context.Background(), "acme/app", "builder-1")

	// Fresh: the same cards, nothing recomputed.
	now = now.Add(liveFresh - time.Second)
	if _, body := get(t, noFollow(), live); strings.Contains(body, "builder-1") {
		t.Fatalf("a request inside liveFresh computed again:\n%s", body)
	}
	// Stale: the last cards answer at once, and one read starts.
	now = now.Add(2 * time.Second)
	if _, body := get(t, noFollow(), live); strings.Contains(body, "builder-1") {
		t.Fatalf("a stale request waited for a new read:\n%s", body)
	}
	app.live.WG.Wait()
	if _, body := get(t, noFollow(), live); !strings.Contains(body, "builder-1") {
		t.Fatalf("the background read's cards aren't shown:\n%s", body)
	}
}

// The page itself carries the last computed cards, so the first paint has
// real numbers and no placeholder; before any are computed it shows the
// placeholders and starts the read (#2773).
func TestRepoPageShowsLastCardsAtFirstPaint(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	page := srv.URL + "/r/acme/app/today"
	// inLive is the live part as first painted: from its div to the
	// first card's text, or to the end when no cards are there.
	inLive := func(body string) (string, bool) {
		i := strings.Index(body, `id="live"`) // the live part, then Right now and its lists
		j := strings.Index(body, "No agent is working here")
		if i < 0 {
			t.Fatalf("no live part\n%s", body)
		}
		if j < i {
			return body[i:], false
		}
		return body[i:j], true
	}
	if seg, cards := inLive(func() string { _, b := get(t, noFollow(), page); return b }()); cards || !strings.Contains(seg, `class="skeleton"`) {
		t.Fatalf("no cards yet: want the placeholders\n%s", seg)
	}
	app.live.WG.Wait()
	_, body := get(t, noFollow(), page)
	if seg, cards := inLive(body); !cards || strings.Contains(seg, `class="skeleton"`) {
		t.Fatalf("cards computed: want them in the first paint, no placeholder\n%s", seg)
	}
}

// The cache keeps at most liveMaxRepos repositories, the least recently
// asked for going first.
func TestLiveCacheIsBounded(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	now := time.Now()
	app.Now = func() time.Time { return now }
	for i := 0; i < liveMaxRepos+20; i++ {
		now = now.Add(time.Second)
		app.livePeek("acme/r" + strconv.Itoa(i))
		app.live.WG.Wait()
	}
	app.live.Mu.Lock()
	n, kept := len(app.live.M), app.live.M["acme/r"+strconv.Itoa(liveMaxRepos+19)]
	_, oldest := app.live.M["acme/r0"]
	app.live.Mu.Unlock()
	if n > liveMaxRepos || kept == nil || oldest {
		t.Fatalf("%d kept, newest kept %v, oldest kept %v", n, kept != nil, oldest)
	}
}

// The Overview shows one typical time to merge, with its period in the
// label, and it is the same as the Report's for that period, from the same
// merges; "1 in 10 took over" is the only other time to merge, named as the
// different measure it is (#3223).
func TestOverviewOneTimeToMerge(t *testing.T) {
	t.Parallel()

	// The period ends now: a report that ended long ago isn't shown as
	// current (#104).
	from := time.Now().UTC().Truncate(24 * time.Hour).Add(-7 * 24 * time.Hour)
	to := from.Add(7 * 24 * time.Hour)
	at := func(h float64) time.Time {
		return from.Add(24*time.Hour + time.Duration(h*float64(time.Hour)))
	}
	var pulls []replay.Pull
	// Merged after 10 min, 30 min, 1 h, 2 h and 10 h: typical 1 h, 1 in 10 over 10 h.
	for i, h := range []float64{1.0 / 6, 0.5, 1, 2, 10} {
		pulls = append(pulls, replay.Pull{Change: codehost.Change{Number: i + 1, Created: from.Add(24 * time.Hour), Merged: at(h)}})
	}
	rep := replay.Analyze(replay.Data{Repo: overviewRepo, DefaultBranch: "main", From: from, To: to, Pulls: pulls}, config.Default(), to)
	base, _ := reportSite(t, readyJob(&rep))
	c := noFollow()

	_, part := get(t, c, base+"/r/acme/app/report/part?days=7")
	num := func(body, before string) string {
		t.Helper()
		_, rest, ok := strings.Cut(body, before)
		if !ok {
			t.Fatalf("no %q in:\n%s", before, body)
		}
		_, rest, _ = strings.Cut(rest, `<span class="num">`)
		n, _, _ := strings.Cut(rest, "</span>")
		return n
	}
	over := num(part, `id="time-to-merge"`)
	if over != "1 h" {
		t.Errorf("Overview %q: want 1 h", over)
	}
	if n := strings.Count(strings.ToLower(part), "time to merge"); n != 1 {
		t.Errorf("time to merge named %d times, want once:\n%s", n, part)
	}
	for _, want := range []string{"typical time to merge, last 7 days", "1 in 10 took over 10 h.", "Goal: under 2 h."} {
		if !strings.Contains(part, want) {
			t.Errorf("no %q in:\n%s", want, part)
		}
	}

	// No merges in the period: a dash and why, not "0 min".
	empty := replay.Analyze(replay.Data{Repo: overviewRepo, DefaultBranch: "main", From: from, To: to}, config.Default(), to)
	base, _ = reportSite(t, readyJob(&empty))
	_, part = get(t, c, base+"/r/acme/app/report/part?days=7")
	if num(part, `id="time-to-merge"`) != "–" || !strings.Contains(part, "No merges in the last 7 days.") || strings.Contains(part, "1 in 10") {
		t.Errorf("no merges:\n%s", part)
	}
}

// riskyLine is the built-in rules' risky-files line number (1-based).
func riskyLine(t *testing.T) int {
	t.Helper()
	for i, r := range config.Default().Merge.Rules {
		if r.Name == mergerule.LineRisky {
			return i + 1
		}
	}
	t.Fatal("the built-in rules have no risky-files line")
	return 0
}

// On the server's built-in rules with nothing saved, a risky pull request
// where nobody besides its opener can approve waits for a reviewer agent on
// the Overview, as its decision does (soloRules), with the design's
// sentence, and isn't listed as waiting for people or flagged as stuck,
// even when its decision was made while someone else could approve. Once
// someone can, the count can't be read, or the rules are saved, it needs 1
// person (#3405).
func TestOverviewRiskyWhereNobodyElseCanApprove(t *testing.T) {
	t.Parallel()
	line := riskyLine(t)
	risky := mergerule.Facts{CI: mergerule.Passing, CIState: "passing", Files: []string{"internal/auth/login.go"}}
	open := []github.PullRequest{pull(40, "risky")}
	open[0].User.Login = "octo"
	for _, c := range []struct {
		name    string
		list    []string
		fail    error
		written bool
		kind    string // the decision kept
		why     string
		phase   string
		next    string
	}{
		{"decided by a reviewer agent", []string{"octo"}, nil, false, mergerule.ReviewerAgent, "Risky files. " + soloAgentWhy, stats.PhaseReviewAgent, soloRiskyNext},
		{"decided for 1 person, nobody else can now", []string{"octo"}, nil, false, mergerule.People, "", stats.PhaseReviewAgent, soloRiskyNext},
		{"someone else can", []string{"octo", "alice"}, nil, false, mergerule.People, "", stats.PhaseReviewPeople, "It needs 1 person to approve it on GitHub."},
		{"count can't be read", nil, errors.New("down"), false, mergerule.People, "", stats.PhaseReviewPeople, "It needs 1 person to approve it on GitHub."},
		{"rules in the server's file", []string{"octo"}, nil, true, mergerule.People, "", stats.PhaseReviewPeople, "It needs 1 person to approve it on GitHub."},
		{"the server's minimum asks a person", []string{"octo"}, nil, false, mergerule.People, "", stats.PhaseReviewPeople, "It needs 1 person to approve it on GitHub."},
	} {
		s := overviewServer(t)
		s.Config.MergeWritten = c.written
		if c.name == "the server's minimum asks a person" {
			s.Config.Lock = config.Lock{Merge: config.MergeLock{Mode: config.LockStricter, Floor: mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.People, People: 1}}}}
		}
		s.approversFn = func(context.Context, string, string) ([]string, error) { return c.list, c.fail }
		out := mergerule.Outcome{Kind: c.kind}
		if c.kind == mergerule.People {
			out.People = 1
		}
		seedDecision(s, 40, risky, mergerule.Decision{Rule: line, Outcome: out}, nil)
		s.mu.Lock()
		s.merges[strings.ToLower(overviewRepo)+"#40"].ans.Why = c.why
		s.mu.Unlock()
		o := s.overviewOf(context.Background(), overviewRepo, neutral(open), false, nil)
		s.markShort(context.Background(), overviewRepo, &o)
		g := o.Pulls[0]
		if g.Phase != c.phase || g.Next != c.next {
			t.Errorf("%s: %s %q, want %s %q", c.name, g.Phase, g.Next, c.phase, c.next)
		}
		if waits := c.phase == stats.PhaseReviewPeople; (len(o.ForYou) == 1) != waits {
			t.Errorf("%s: waiting for people %v, want %v", c.name, o.ForYou, waits)
		}
		// Saved rules aren't changed: with nobody else to approve, the
		// pull request is stuck, as before.
		if short := c.written || c.name == "the server's minimum asks a person"; g.Short != short || len(o.ForYou) == 1 && o.ForYou[0].Short != short {
			t.Errorf("%s: flagged as stuck %v, want %v", c.name, g.Short, short)
		}
	}
}

// An event marks a repository's cards stale: the next request starts a
// read even inside liveFresh, so the page learns of a change at once
// without polling (#3503).
func TestLiveReadsAgainAfterAnEvent(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	now := time.Now()
	app.Now = func() time.Time { return now }
	live := srv.URL + "/r/acme/app/live"
	get(t, noFollow(), live)
	app.live.WG.Wait()
	app.Router.Next(context.Background(), "acme/app", "builder-1")
	app.eventChanged(events.Event{Repo: "acme/app", Kind: events.ClaimGranted})
	get(t, noFollow(), live)
	app.live.WG.Wait()
	if _, body := get(t, noFollow(), live); !strings.Contains(body, "builder-1") {
		t.Fatalf("no read followed the event:\n%s", body)
	}
}

// #3920: a pull request no tests ran on says so in one wording, with a
// link to Rules › More › Needs no tests; one that "Needs no tests" covers
// never shows it, and the merge rules check's held reason is the same
// sentence.
func TestOverviewNoTestsReason(t *testing.T) {
	t.Parallel()

	s := overviewServer(t)
	s.Config.Lock.Merge = config.MergeLock{Mode: config.LockOpen}
	none := mergerule.Facts{CIState: "none", HeadAge: 20 * time.Minute}
	young := mergerule.Facts{CIState: "none", HeadAge: 5 * time.Minute}
	seedDecision(s, 20, none, mergerule.Decision{}, nil)
	seedDecision(s, 21, young, mergerule.Decision{}, nil)
	open := []github.PullRequest{pull(20, "a"), pull(21, "b")}
	o := s.overviewOf(context.Background(), overviewRepo, neutral(open), false, nil)
	got := map[int]overviewPull{}
	for _, p := range o.Pulls {
		got[p.Number] = p
	}
	old := got[20]
	if old.Phase != stats.PhaseNoTests || old.Next != setupcheck.NoTestsReason(true) || old.NextHref != "/r/acme/app/merging?open=notests" {
		t.Errorf("old: %+v", old)
	}
	if y := got[21]; y.NextHref != "" || strings.Contains(y.Next, "Needs no tests") {
		t.Errorf("pushed 5 minutes ago must not point at Needs no tests yet: %+v", y)
	}
	if !strings.Contains(old.Next, "No tests ran on this change") || !strings.Contains(old.Next, `"Folders that need no tests"`) {
		t.Errorf("the reason must say what ran and where to go: %q", old.Next)
	}
	if why := s.noTestsHeld(t.Context(), overviewRepo, mergerule.Default(), none, overviewNow); why != setupcheck.NoTestsReason(true) {
		t.Errorf("held reason = %q", why)
	}
	s.Config.Lock = config.DefaultLock() // no folder may go without tests: nobody is sent to that list
	if next, href, _ := noTestsNext(t.Context(), s, overviewRepo, none); next != setupcheck.NoTestsReason(false) || href != "" {
		t.Errorf("a server that needs tests everywhere sends to %q: %q", href, next)
	}
	if why := s.noTestsHeld(t.Context(), overviewRepo, mergerule.Default(), young, overviewNow); why != "" {
		t.Errorf("held reason within 15 minutes = %q", why)
	}
}

func TestNoTestsCoveredNeverShowsTheReason(t *testing.T) {
	t.Parallel()

	s := overviewServer(t)
	p := mergerule.Default()
	p.NeedsNoTests = []string{"docs/**"}
	f := mergerule.Facts{Number: 9, Head: "abc", Files: []string{"docs/a.md"}, Lines: 3, CI: mergerule.NotPassing, CIState: "none", HeadAge: 20 * time.Minute, ByAgent: true}
	if !noTestsCovered(p, f) {
		t.Fatal("a docs-only change with no tests should be covered")
	}
	if why := s.noTestsHeld(t.Context(), overviewRepo, p, f, overviewNow); why != "" {
		t.Errorf("covered pull request got the reason: %q", why)
	}
	f.Files = []string{"docs/a.md", "main.go"}
	if noTestsCovered(p, f) || s.noTestsHeld(t.Context(), overviewRepo, p, f, overviewNow) == "" {
		t.Error("a change outside the folder is not covered")
	}
	f.HeadAge = 5 * time.Minute
	f.Files = []string{"docs/a.md"}
	if noTestsCovered(p, f) {
		t.Error("not covered before 15 minutes")
	}
}

// tokenSeen records the token each read of a repository on the fake git
// host was made with, so a test can tell the signed-in person's reads
// (personToken, the token the fake sign-in hands out) from the
// installation's (#4243). With limited set, the fake answers the person's
// reads as if their own hourly limit were used up.
type tokenSeen struct {
	next    http.RoundTripper
	mu      sync.Mutex
	reads   map[string][]string // path → "person" or "installation", in order
	limited bool
}

const personToken = "ghu_user"

func seeTokens(t *testing.T, app *Server) *tokenSeen {
	t.Helper()
	ts := &tokenSeen{next: app.GitHub.HTTP.Transport, reads: map[string][]string{}}
	if ts.next == nil {
		ts.next = http.DefaultTransport
	}
	app.GitHub.HTTP.Transport = ts
	return ts
}

func (ts *tokenSeen) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasPrefix(r.URL.Path, "/repos/") {
		return ts.next.RoundTrip(r)
	}
	who := "installation"
	if strings.HasSuffix(r.Header.Get("Authorization"), " "+personToken) {
		who = "person"
	}
	ts.mu.Lock()
	ts.reads[r.URL.Path] = append(ts.reads[r.URL.Path], who)
	limited := ts.limited
	ts.mu.Unlock()
	if who == "person" && limited {
		h := http.Header{}
		h.Set("X-RateLimit-Limit", "5000")
		h.Set("X-RateLimit-Remaining", "0")
		h.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		return &http.Response{StatusCode: http.StatusForbidden, Header: h, Request: r,
			Body: io.NopCloser(strings.NewReader(`{"message":"API rate limit exceeded"}`))}, nil
	}
	return ts.next.RoundTrip(r)
}

// reset forgets the reads seen so far, and sets whether the person's own
// limit is used up from now on.
func (ts *tokenSeen) reset(limited bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	ts.reads = map[string][]string{}
	ts.limited = limited
}

// seen is the reads since the last reset, path by path.
func (ts *tokenSeen) seen() map[string][]string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	out := make(map[string][]string, len(ts.reads))
	for p, w := range ts.reads {
		out[p] = slices.Clone(w)
	}
	return out
}

// whoRead says which tokens read path since the last reset: person and
// installation are true when that one read it at least once.
func (ts *tokenSeen) whoRead(path string) (person, installation bool) {
	for _, w := range ts.seen()[path] {
		person = person || w == "person"
		installation = installation || w == "installation"
	}
	return person, installation
}

// personSite is a signed-in site (signedInMergeSite) whose fake git host
// records whose token reads (seeTokens), and a request of the signed-in
// browser that a recent check found may open acme/app, as a page's would
// be. The reads seen start empty.
func personSite(t *testing.T) (*httptest.Server, *Server, *http.Client, *tokenSeen, *http.Request) {
	t.Helper()
	site, app, _, browser := signedInMergeSite(t)
	ts := seeTokens(t, app)
	req := httptest.NewRequest(http.MethodGet, "/r/acme/app/today", nil)
	for _, c := range browser.Jar.Cookies(mustURL(t, site.URL)) {
		req.AddCookie(c)
	}
	if ok, err := app.Auth.CanSee(context.Background(), req, "acme/app"); !ok || err != nil {
		t.Fatalf("CanSee = %v %v", ok, err)
	}
	ts.reset(false)
	return site, app, browser, ts, req
}

// readBy is how many reads since the last reset each token made.
func readBy(ts *tokenSeen) (person, installation int) {
	for _, who := range ts.seen() {
		for _, w := range who {
			if w == "person" {
				person++
			} else {
				installation++
			}
		}
	}
	return person, installation
}

// #4243: the live cards' read, started for a viewer, is made with the
// signed-in person's own token; one started with no viewer (an event, or a
// page that sends none) stays the installation's, and a person whose own
// limit is used up still gets the cards, from the installation.
func TestLiveCardsReadWithPersonToken(t *testing.T) {
	t.Parallel()
	read := func(t *testing.T, limited, viewer bool) (*Server, *tokenSeen, liveResult, bool) {
		_, app, _, ts, req := personSite(t)
		ts.reset(limited)
		if !viewer {
			req = nil
		}
		app.livePeekFor(req, "acme/app")
		app.live.WG.Wait()
		res, has, _, _ := app.livePeek("acme/app")
		return app, ts, res, has
	}
	t.Run("signed in", func(t *testing.T) {
		t.Parallel()
		_, ts, res, has := read(t, false, true)
		if !has || res.unreadable {
			t.Fatalf("no cards: %v %+v", has, res)
		}
		if p, _ := ts.whoRead("/repos/acme/app/pulls"); !p {
			t.Fatalf("the open pull requests weren't read with the person's token: %v", ts.seen())
		}
	})
	t.Run("no viewer", func(t *testing.T) {
		t.Parallel()
		_, ts, res, has := read(t, false, false)
		if !has || res.unreadable {
			t.Fatalf("no cards: %v %+v", has, res)
		}
		if p, i := readBy(ts); p != 0 || i == 0 {
			t.Fatalf("person reads %d, installation reads %d, want the installation's only: %v", p, i, ts.seen())
		}
	})
	t.Run("person's limit used up", func(t *testing.T) {
		t.Parallel()
		_, ts, res, has := read(t, true, true)
		if !has || res.unreadable {
			t.Fatalf("no cards with the person's limit used up: %v %+v", has, res)
		}
		if _, i := ts.whoRead("/repos/acme/app/pulls"); !i {
			t.Fatalf("the installation didn't read for the person: %v", ts.seen())
		}
	})
	t.Run("refreshed after an action", func(t *testing.T) {
		t.Parallel()
		_, app, _, ts, req := personSite(t)
		if _, ok := app.liveRefreshed(context.Background(), req, "acme/app"); !ok {
			t.Fatal("no cards")
		}
		app.live.WG.Wait()
		if p, _ := ts.whoRead("/repos/acme/app/pulls"); !p {
			t.Fatalf("the refresh didn't read with the person's token: %v", ts.seen())
		}
	})
}

// The needs-a-person row names the files, as many as the check's reason
// does, and counts the rest (#4708).
func TestNeedsPersonFilesText(t *testing.T) {
	t.Parallel()
	if got := needsPersonFilesText(nil); got != "" {
		t.Errorf("no files: %q", got)
	}
	if got := needsPersonFilesText([]string{"AGENTS.md", ".mergepace.yml"}); got != " Files: AGENTS.md, .mergepace.yml." {
		t.Errorf("two files: %q", got)
	}
	var many []string
	for i := range needsPersonShown + 3 {
		many = append(many, "f"+strconv.Itoa(i))
	}
	if got := needsPersonFilesText(many); !strings.HasSuffix(got, "f9 and 3 more.") || strings.Contains(got, "f10") {
		t.Errorf("capped: %q", got)
	}
}

// A pull request's own tasks are the ones its description closes or is part
// of, and the one its branch names, so its task never has a second row.
func TestOverviewPullKnowsItsTasks(t *testing.T) {
	t.Parallel()
	s := overviewServer(t)
	p := pull(20, "x")
	p.Head.Ref = "fix/30-a-title"
	p.Closes, p.PartOf = []int{31}, []int{32}
	seedDecision(s, 20, mergerule.Facts{CIState: "pending"}, mergerule.Decision{}, nil)
	o := s.overviewOf(context.Background(), overviewRepo, neutral([]github.PullRequest{p}), false, nil)
	got := slices.Sorted(slices.Values(o.Pulls[0].Tasks))
	if !slices.Equal(got, []int{30, 31, 32}) {
		t.Fatalf("tasks = %v", got)
	}
	d := liveData{Repo: "acme/app", Over: o, Working: []working{{Lease: lease.Lease{Agent: "octo/a", Task: "#30"}}}}
	if rows := d.line(overviewNow, time.UTC).Rows; len(rows) != 1 {
		t.Errorf("one change has %d rows: %+v", len(rows), rows)
	}
}

// A fix that no builder will make says who acts next, from the same hold as
// Needs you; with no such hold, or in another phase, the card keeps its
// sentence (#6).
func TestNoBuilderNext(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	holds := []dispatch.HeldReason{
		{Code: dispatch.HeldPersonPushes, PR: 7, Why: "person pushes"},
		{Code: dispatch.HeldFilesHeld, PR: 8, Why: "files held"},
	}
	for _, phase := range []string{stats.PhaseChangesAsked, stats.PhaseTestsFailed, stateConflict} {
		if got := noBuilderNext(phase, holds, 7, now); got == "" || strings.Contains(got, "next run") {
			t.Errorf("%s: %q", phase, got)
		}
		if got := noBuilderNext(phase, holds, 8, now); got != "" {
			t.Errorf("%s: a builder is on its way for #8, got %q", phase, got)
		}
		if got := noBuilderNext(phase, holds, 9, now); got != "" {
			t.Errorf("%s: no hold for #9, got %q", phase, got)
		}
	}
	if got := noBuilderNext(stats.PhaseReady, holds, 7, now); got != "" {
		t.Errorf("ready: %q", got)
	}
}
