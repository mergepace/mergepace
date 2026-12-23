package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// sweepListings runs a sweep round of repo every step from start for span on
// a fake clock and returns when it was listed (the pace remembers when).
func sweepListings(app *Server, now *time.Time, repo string, step, span time.Duration) []time.Time {
	var out []time.Time
	var last time.Time
	q := app.queue()
	q.mu.Lock()
	if p := q.paces[repo]; p != nil {
		last = p.listed
	}
	q.mu.Unlock()
	for end := now.Add(span); now.Before(end); *now = now.Add(step) {
		app.sweepOpenPulls(context.Background(), []string{repo}, 0, 0)
		q.mu.Lock()
		if p := q.paces[repo]; p != nil && !p.listed.Equal(last) {
			last = p.listed
			out = append(out, last)
		}
		q.mu.Unlock()
	}
	return out
}

// A quiet repository (no agent pull requests, no events) is listed at most
// every few hours, and not at all after a week; an event starts it again.
func TestSweepQuietRepoIsListedRarely(t *testing.T) {
	t.Parallel()

	app, _, _ := sweepFixture(t, map[string]int{"acme/quiet": 0})
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }

	// The first day: after its first hour of quiet, never twice within 30
	// minutes; after 6 hours, never twice within 3 hours.
	got := sweepListings(app, &now, "acme/quiet", 15*time.Minute, 24*time.Hour)
	if len(got) > 14 {
		t.Fatalf("a quiet repository was listed %d times in a day (every 15 minutes would be 96): %v", len(got), got)
	}
	var late []time.Time
	for _, at := range got {
		if at.Sub(time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)) >= 6*time.Hour {
			late = append(late, at)
		}
	}
	for i := 1; i < len(late); i++ {
		if d := late[i].Sub(late[i-1]); d < 2*time.Hour {
			t.Fatalf("after 6 hours of quiet it was listed again after %v, want hours", d)
		}
	}

	// After days with nothing, it stops.
	now = now.Add(7 * 24 * time.Hour)
	if got := sweepListings(app, &now, "acme/quiet", 15*time.Minute, 12*time.Hour); len(got) != 0 {
		t.Fatalf("listed %d times after a week of quiet, want none", len(got))
	}

	// The next event starts it again, at the busy pace.
	app.queueCheck("acme/quiet", 1)
	if got := sweepListings(app, &now, "acme/quiet", 15*time.Minute, 5*time.Minute); len(got) != 1 {
		t.Fatalf("listed %d times right after an event, want 1", len(got))
	}
}

// A repository with open agent pull requests is listed every round.
func TestSweepBusyRepoIsListedEveryRound(t *testing.T) {
	t.Parallel()

	app, taken, _ := sweepFixture(t, map[string]int{"acme/busy": 1})
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	got := sweepListings(app, &now, "acme/busy", 15*time.Minute, 24*time.Hour)
	if len(got) != 96 {
		t.Fatalf("listed %d times in a day, want 96 (every 15 minutes)", len(got))
	}
	taken()
}

// A pull request checked since its last event isn't checked again by the
// sweep until the check is older than the backstop; an event makes it due.
func TestSweepSkipsPullsCheckedSinceTheirLastEvent(t *testing.T) {
	t.Parallel()

	app, _, _ := sweepFixture(t, map[string]int{"acme/a": 1})
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.queueCheck("acme/a", 1) // an event
	pr := func() []int {
		prs, err := app.openPulls(context.Background(), "acme/a")
		if err != nil {
			t.Fatal(err)
		}
		due, _ := app.sweepDue("acme/a", prs)
		var out []int
		for _, p := range due {
			out = append(out, p.Number)
		}
		return out
	}
	post := func(at time.Time) {
		q := app.queue()
		q.mu.Lock()
		q.last[checkKey("acme/a", 1)] = postedCheck{repo: "acme/a", pr: 1, head: "s1", key: "s1|success||x", status: "success", at: at, decided: at}
		q.mu.Unlock()
	}
	now = now.Add(time.Minute)
	post(now) // checked after the event
	now = now.Add(time.Hour)
	if got := pr(); len(got) != 0 {
		t.Fatalf("queued %v an hour after a check that came after the last event", got)
	}
	now = now.Add(3 * time.Hour)
	if got := pr(); !slices.Equal(got, []int{1}) {
		t.Fatalf("queued %v, want [1]: the check is older than the backstop", got)
	}
	post(now)
	now = now.Add(time.Minute)
	app.queueCheck("acme/a", 1) // a new event, after the check
	now = now.Add(time.Minute)
	if got := pr(); !slices.Equal(got, []int{1}) {
		t.Fatalf("queued %v, want [1]: an event came after its last check", got)
	}
}

// A full event map drops its oldest entries only: the pull requests with the
// newest events are still known, so the sweep still skips the ones checked
// since and checks the ones with an event after their last check.
func TestSweepFullEventMapKeepsNewestEvents(t *testing.T) {
	t.Parallel()

	app, _, _ := sweepFixture(t, map[string]int{"acme/a": 1})
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	q := app.queue()
	q.mu.Lock()
	q.events = make(map[string]time.Time, repoSweepMax)
	for i := range repoSweepMax {
		// All recent (inside checkKeep); pull request 1000+i is older the lower i is.
		q.events[checkKey("acme/full", 1000+i)] = now.Add(-time.Duration(repoSweepMax-i) * time.Second)
	}
	q.mu.Unlock()

	now = now.Add(time.Minute)
	app.queueCheck("acme/a", 1) // one more event: the map is full

	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.events) > repoSweepMax {
		t.Fatalf("%d events kept, want at most %d", len(q.events), repoSweepMax)
	}
	if _, ok := q.events[checkKey("acme/a", 1)]; !ok {
		t.Fatal("the new event was forgotten")
	}
	if _, ok := q.events[checkKey("acme/full", 1000+repoSweepMax-1)]; !ok {
		t.Fatal("the newest earlier event was forgotten: the whole map was emptied")
	}
	if _, ok := q.events[checkKey("acme/full", 1000)]; ok {
		t.Fatal("the oldest event was kept, want it dropped")
	}
	if len(q.events) < repoSweepMax/2 {
		t.Fatalf("only %d events kept: most recent events were dropped", len(q.events))
	}
}

// newRound lets the next sweepOpenPulls list every repository again, as if
// a round had passed since the last (the repositories' pace is kept).
func newRound(app *Server) *Server {
	q := app.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, p := range q.paces {
		p.listed = time.Time{}
	}
	return app
}

// The server's own re-check loop (sweep) isn't an event: it neither makes a
// quiet repository busy nor makes a pull request checked since its last
// event due, and it leaves such a pull request alone until the backstop.
func TestSweepLoopIsNotAnEvent(t *testing.T) {
	t.Parallel()

	app, _, _ := sweepFixture(t, map[string]int{"acme/a": 0})
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.queueCheck("acme/a", 1) // the only event
	event := now
	q := app.queue()
	now = now.Add(time.Minute)
	q.mu.Lock()
	q.last[checkKey("acme/a", 1)] = postedCheck{repo: "acme/a", pr: 1, head: "s1", key: "s1|success||x", status: "success", at: now, decided: now}
	q.mu.Unlock()

	now = now.Add(2 * time.Hour)
	app.sweep()
	q.mu.Lock()
	ev, active := q.events[checkKey("acme/a", 1)], q.paces["acme/a"].active
	q.mu.Unlock()
	if !ev.Equal(event) || !active.Equal(event) {
		t.Fatalf("sweep counted as an event: pull request event %v, repository active %v; want both %v", ev, active, event)
	}
	if every, stopped := paceEvery(repoSweep{active: active}, now, app.checkRound()); stopped || every < time.Hour {
		t.Fatalf("2 hours of quiet: listed every %v (stopped %v), want hours", every, stopped)
	}

	// After the backstop it does re-queue, and still isn't an event.
	now = now.Add(2 * time.Hour)
	app.sweep()
	q.mu.Lock()
	ev = q.events[checkKey("acme/a", 1)]
	q.mu.Unlock()
	if !ev.Equal(event) {
		t.Fatalf("event moved to %v by the sweep after the backstop", ev)
	}
}

// A repository with open agent pull requests stops being swept after a week
// with no event, agent call or page visit; each of the three starts it again
// (#3533).
func TestSweepStopsWhenQuietWhateverIsOpenAndWakesOnActivity(t *testing.T) {
	t.Parallel()

	wakes := map[string]func(app *Server){
		"event":      func(app *Server) { app.queueCheck("acme/busy", 1) },
		"agent call": func(app *Server) { app.noteRepoActive("acme/busy") },
		// Agents that use the HTTP API, not the connector (#3628): each call
		// that names the repository counts, refused or not.
		"API renew": func(app *Server) { sweepAPICall(app, "renew", `{"lease_id":"`+sweepAPIClaim(app)+`"}`, http.StatusOK) },
		"API release": func(app *Server) {
			sweepAPICall(app, "release", `{"lease_id":"`+sweepAPIClaim(app)+`"}`, http.StatusOK)
		},
		// No agent name: seen never runs, the call still counts.
		"API can-merge, no agent": func(app *Server) {
			sweepAPIClaim(app)
			sweepAPICall(app, "can-merge", `{"repo":"acme/busy","pr":1}`, 0)
		},
		// Refused after the scope check (a review that can't be recorded
		// for this key), still counts.
		"API approve, refused": func(app *Server) {
			sweepAPIClaim(app)
			sweepAPICall(app, "approve", `{"repo":"acme/busy","agent":"r1","pr":1,"head":"`+strings.Repeat("a", 40)+`"}`, -1)
		},
		"page visit": func(app *Server) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "http://localhost/r/acme/busy/today", nil)
			app.Handler().ServeHTTP(rec, req)
		},
	}
	for name, wake := range wakes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, _, _ := sweepFixture(t, map[string]int{"acme/busy": 1})
			now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
			app.Now = func() time.Time { return now }
			if got := sweepListings(app, &now, "acme/busy", time.Hour, 2*time.Hour); len(got) == 0 {
				t.Fatal("a repository with an open agent pull request wasn't listed")
			}
			now = now.Add(sweepStopAfter)
			if got := sweepListings(app, &now, "acme/busy", time.Hour, 6*time.Hour); len(got) != 0 {
				t.Fatalf("listed %d times after a week of quiet with a pull request open, want none", len(got))
			}
			wake(app)
			if got := sweepListings(app, &now, "acme/busy", 15*time.Minute, 5*time.Minute); len(got) != 1 {
				t.Fatalf("listed %d times right after the %s, want 1", len(got), name)
			}
		})
	}
}

// sweepAPIClaim gives app a claims store and the shared key "shared", and
// returns a claim of acme/busy's.
func sweepAPIClaim(app *Server) string {
	store, _ := lease.Open("")
	app.APIToken = "shared"
	app.Router = &route.Router{Leases: store, Config: config.Default(), Now: app.Now}
	held, err := store.Grant("acme/busy", "a1", "#5", []string{"x.go"}, time.Hour, app.Now())
	if err != nil {
		panic(err)
	}
	return held.ID
}

// sweepAPICall posts body to /api/v1/<path> with the shared key. want is
// the status it must answer: 0 for any, -1 for any refusal (4xx).
func sweepAPICall(app *Server, path, body string, want int) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "http://localhost/api/v1/"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer shared")
	app.Handler().ServeHTTP(rec, req)
	switch {
	case want > 0 && rec.Code != want, want < 0 && (rec.Code < 400 || rec.Code >= 500):
		panic(fmt.Sprintf("%s: %d %s", path, rec.Code, rec.Body))
	}
}

// CI finishes, but its webhook is lost: the check left "Waiting for CI to
// finish" is decided again once nothing was heard of it for ciWaitRecheck,
// not hours later, and that re-check isn't an event (#3622).
func TestCheckWaitingForCIIsDecidedAgainWhenItsWebhookIsLost(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	app.App = ghapp.New(99, testAppKey(t), "http://unused.invalid")
	app.NoStartupChecks = true
	now := time.Date(2026, 11, 22, 4, 20, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	last := func() string {
		h.mu.Lock()
		defer h.mu.Unlock()
		if len(h.posted) == 0 {
			return ""
		}
		return h.posted[len(h.posted)-1]
	}
	queued := func() bool {
		q := app.queue()
		q.mu.Lock()
		defer q.mu.Unlock()
		_, ok := q.due[checkKey("acme/app", 42)]
		clear(q.due)
		return ok
	}

	// CI is running: the check waits for it.
	h.mu.Lock()
	h.statuses = `{"state":"pending","total_count":1}`
	h.mu.Unlock()
	app.queueCICheck("acme/app", 42) // the event that started the check
	queued()
	if app.runCheck(context.Background(), "acme/app", 42, 0) != 0 || !strings.HasSuffix(last(), "Waiting: tests are running") {
		t.Fatalf("CI running: posted %q", last())
	}
	q := app.queue()
	q.mu.Lock()
	event := q.events[checkKey("acme/app", 42)]
	q.mu.Unlock()

	// CI finishes; no webhook comes.
	h.mu.Lock()
	h.statuses = `{"state":"success","total_count":1}`
	h.mu.Unlock()
	now = now.Add(ciWaitRecheck - time.Minute)
	app.recheckCIWaits()
	if queued() {
		t.Fatal("queued again before ciWaitRecheck with no event")
	}
	now = now.Add(time.Minute)
	app.recheckCIWaits()
	if !queued() {
		t.Fatalf("not queued %v after a check left waiting for CI", ciWaitRecheck)
	}
	q.mu.Lock()
	ev, active := q.events[checkKey("acme/app", 42)], q.paces["acme/app"].active
	q.mu.Unlock()
	if !ev.Equal(event) || !active.Equal(event) {
		t.Fatalf("the re-check counted as an event: %v, %v; want %v", ev, active, event)
	}
	if app.runCheck(context.Background(), "acme/app", 42, 0) != 0 || strings.Contains(last(), "Waiting for CI") {
		t.Fatalf("after CI finished: posted %q, want CI no longer waited for", last())
	}
	// No longer waiting for CI: nothing more to look at.
	now = now.Add(time.Hour)
	app.recheckCIWaits()
	if queued() {
		t.Fatal("queued again though the check no longer waits for CI")
	}
}

// The open pull request sweep doesn't skip a check waiting for CI for the
// whole backstop: past ciWaitRecheck with no event it is due again; CI
// waited for longer is re-read less often (ciWaitEvery).
func TestSweepDueChecksWaitingForCIAfterTheirQuiet(t *testing.T) {
	t.Parallel()

	app, _, _ := sweepFixture(t, map[string]int{"acme/a": 1})
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.queueCheck("acme/a", 1) // an event
	due := func() bool {
		prs, err := app.openPulls(context.Background(), "acme/a")
		if err != nil {
			t.Fatal(err)
		}
		d, _ := app.sweepDue("acme/a", prs)
		return len(d) == 1
	}
	post := func(at, since time.Time) {
		q := app.queue()
		q.mu.Lock()
		q.last[checkKey("acme/a", 1)] = postedCheck{repo: "acme/a", pr: 1, head: "s1", key: "s1|in_progress||Waiting for CI to finish", status: "in_progress", at: at, decided: at, ciSince: since}
		q.mu.Unlock()
	}
	now = now.Add(time.Minute)
	post(now, now)
	now = now.Add(ciWaitRecheck - time.Minute)
	if due() {
		t.Fatal("due before ciWaitRecheck")
	}
	now = now.Add(time.Minute)
	if !due() {
		t.Fatalf("a check waiting for CI wasn't due %v after its last check with no event", ciWaitRecheck)
	}
	if got := ciWaitEvery(2 * time.Hour); got != 30*time.Minute {
		t.Fatalf("after 2 hours of waiting: every %v, want 30m", got)
	}
	// Waiting for 2 hours already: not due 10 minutes after its last check.
	post(now, now.Add(-2*time.Hour))
	now = now.Add(ciWaitRecheck)
	if due() {
		t.Fatal("CI waited for 2 hours: due again after 10 minutes, want 30")
	}
	now = now.Add(20 * time.Minute)
	if !due() {
		t.Fatal("CI waited for 2 hours: not due after 30 minutes")
	}
}

// After a restart the open pull requests are each queued once, spread
// over time, not all at once and not as events (#3622).
func TestStartupChecksAreSpreadOut(t *testing.T) {
	t.Parallel()

	app, _, _ := sweepFixture(t, map[string]int{"acme/a": 5})
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.queueRepoChecksFor("acme/a", true)
	q := app.queue()
	var ats []time.Time
	waitUntil(t, "the start's listing to end with 5 queued", func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		return len(q.due) == 5 && !q.listing["acme/a"]
	})
	q.mu.Lock()
	for _, j := range q.due {
		ats = append(ats, j.at)
	}
	q.mu.Unlock()
	if len(ats) != 5 {
		t.Fatal("the open pull requests weren't queued at start")
	}
	slices.SortFunc(ats, func(a, b time.Time) int { return a.Compare(b) })
	for i := 1; i < len(ats); i++ {
		if d := ats[i].Sub(ats[i-1]); d <= 0 || d != startupGap {
			t.Fatalf("queued at %v, want each one %v after the last", ats, startupGap)
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.events) != 0 {
		t.Fatalf("the start counted as events: %v", q.events)
	}
	if startupGap*startupSlots > ciWaitRecheck {
		t.Fatalf("startup spread over %v, longer than %v", startupGap*startupSlots, ciWaitRecheck)
	}
}

// fakeSweepFacts is the database's saved sweep facts (SweepFactStore) for
// tests, shared by server copies: it merges as store.SaveSweepFacts does
// (the later time wins). fail makes every call fail (the database is
// down); batches keeps each save.
type fakeSweepFacts struct {
	mu      sync.Mutex
	repos   map[string]store.SweepRepo
	pulls   map[string]map[int]store.SweepPull
	fail    bool
	reads   int
	batches []store.SweepBatch
}

func newFakeSweepFacts() *fakeSweepFacts {
	return &fakeSweepFacts{repos: map[string]store.SweepRepo{}, pulls: map[string]map[int]store.SweepPull{}}
}

func (f *fakeSweepFacts) SweepFacts(_ context.Context, repo string, most int) (store.SweepRepo, []store.SweepPull, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.fail {
		return store.SweepRepo{}, nil, errors.New("database down")
	}
	r, ok := f.repos[strings.ToLower(repo)]
	if !ok {
		return store.SweepRepo{}, nil, nil
	}
	var out []store.SweepPull
	for _, p := range f.pulls[strings.ToLower(repo)] {
		if len(out) < most {
			out = append(out, p)
		}
	}
	return r, out, nil
}

func (f *fakeSweepFacts) SaveSweepFacts(_ context.Context, b store.SweepBatch) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("database down")
	}
	f.batches = append(f.batches, b)
	if b.ForgetAllPulls {
		f.pulls = map[string]map[int]store.SweepPull{}
	}
	for _, s := range b.Saves {
		rk := strings.ToLower(s.Repo)
		r := f.repos[rk]
		r.Found = true
		if s.Active.After(r.Active) {
			r.Active = s.Active
		}
		if s.Listed.After(r.Listed) {
			r.Listed, r.Busy = s.Listed, s.Busy
		}
		f.repos[rk] = r
		if f.pulls[rk] == nil {
			f.pulls[rk] = map[int]store.SweepPull{}
		}
		for _, p := range s.Pulls {
			cur := f.pulls[rk][p.Number]
			cur.Number = p.Number
			if p.CheckedAt.After(cur.CheckedAt) {
				cur.Head, cur.CheckedAt, cur.CISince, cur.Failed = p.Head, p.CheckedAt, p.CISince, p.Failed
			}
			if p.EventAt.After(cur.EventAt) {
				cur.EventAt = p.EventAt
			}
			f.pulls[rk][p.Number] = cur
		}
		if s.OpenKnown {
			for n := range f.pulls[rk] {
				if !slices.Contains(s.Open, n) {
					delete(f.pulls[rk], n)
				}
			}
		}
	}
	return nil
}

func (f *fakeSweepFacts) pull(repo string, n int) (store.SweepPull, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.pulls[repo][n]
	return p, ok
}

// decidedHere notes a check decided on pull request pr of repo at at, as
// runCheck does.
func decidedHere(app *Server, repo string, pr int, head, status string, at time.Time) {
	q := app.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	q.last[checkKey(repo, pr)] = postedCheck{repo: repo, pr: pr, head: head, key: head + "|" + status + "||x", status: status, at: at, decided: at}
	q.noteCheckLocked(repo, pr)
}

// startupQueued runs the checks queued at start for repo (as after a
// restart) and returns the pull requests they queued, once its listing
// ended.
func startupQueued(t *testing.T, app *Server, taken func() []int, repo string) []int {
	t.Helper()
	app.queueRepoChecksFor(repo, true)
	q := app.queue()
	waitUntil(t, "the start's listing to end", func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		return !q.listing[strings.ToLower(repo)]
	})
	return taken()
}

// A second server copy with the same database starts from the first one's
// facts: in its first round it reads no pull request checked on the same
// head within its pace, neither at start nor in the sweep; a new head or
// an event after the check is still checked at once (#3697).
func TestSweepFactsSecondCopySkipsPullsCheckedOnTheSameHead(t *testing.T) {
	t.Parallel()

	db := newFakeSweepFacts()
	open := map[string]int{"acme/a": 3}
	t0 := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	now := t0
	clock := func() time.Time { return now }

	first, taken, _ := sweepFixture(t, open)
	first.Now = clock
	first.KeepSweepFacts(db)
	q := first.queue()
	q.mu.Lock()
	q.facts.start = func(time.Duration) time.Duration { return 0 } // nothing saved: listed at once
	q.mu.Unlock()
	first.sweepOpenPulls(context.Background(), []string{"acme/a"}, 0, 0)
	if got := taken(); !slices.Equal(got, []int{1, 2, 3}) {
		t.Fatalf("first copy queued %v, want [1 2 3]", got)
	}
	for pr := 1; pr <= 3; pr++ {
		decidedHere(first, "acme/a", pr, fmt.Sprintf("s%d", pr), "in_progress", now)
	}
	if err := first.SaveSweepFacts(context.Background()); err != nil {
		t.Fatal(err)
	}

	// A new copy, minutes later: nothing changed.
	now = now.Add(5 * time.Minute)
	second, taken2, _ := sweepFixture(t, open)
	second.Now = clock
	second.KeepSweepFacts(db)
	if got := startupQueued(t, second, taken2, "acme/a"); len(got) != 0 {
		t.Fatalf("the new copy's start queued %v, want none: each was checked on its head 5 minutes ago", got)
	}
	for range 4 { // its whole first round, and the next
		second.sweepOpenPulls(context.Background(), []string{"acme/a"}, 0, 0)
		if got := taken2(); len(got) != 0 {
			t.Fatalf("the new copy's sweep queued %v at %v, want none", got, now.Sub(t0))
		}
		now = now.Add(5 * time.Minute)
	}

	// An event on #2 after its check (on the first copy, saved), and a new
	// head on #3: a third copy checks those two at once, at start and in
	// its sweep, not #1.
	now = now.Add(time.Minute)
	first.queueCheck("acme/a", 2)
	taken()
	if err := first.SaveSweepFacts(context.Background()); err != nil {
		t.Fatal(err)
	}
	third, taken3, setHead := sweepFixture(t, open)
	third.Now = clock
	third.KeepSweepFacts(db)
	setHead("acme/a#3", "s3-new")
	if got := startupQueued(t, third, taken3, "acme/a"); !slices.Equal(got, []int{2, 3}) {
		t.Fatalf("the third copy's start queued %v, want [2 3]", got)
	}
	third.sweepOpenPulls(context.Background(), []string{"acme/a"}, 0, 0)
	if got := taken3(); !slices.Equal(got, []int{2, 3}) {
		t.Fatalf("the third copy's first sweep queued %v, want [2 3]: listed at once, a saved pull request was due", got)
	}
	// An event here is checked at once, saved check or not.
	third.queueCheck("acme/a", 1)
	if got := taken3(); !slices.Equal(got, []int{1}) {
		t.Fatalf("an event queued %v, want [1]", got)
	}

	// Past its pace (the backstop) a saved check is due again.
	now = now.Add(sweepBackstop)
	fourth, taken4, _ := sweepFixture(t, open)
	fourth.Now = clock
	fourth.KeepSweepFacts(db)
	if got := startupQueued(t, fourth, taken4, "acme/a"); !slices.Equal(got, []int{1, 2, 3}) {
		t.Fatalf("after the backstop the start queued %v, want [1 2 3]", got)
	}
}

// A saved check counts only on the same head, after the last event and
// within its pace: a different or unknown head never (#3697).
func TestSavedPullFreshOnlyOnTheSameHead(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	round := 15 * time.Minute
	v := savedPull{head: "s1", checked: t0}
	for _, c := range []struct {
		name  string
		v     savedPull
		head  string
		event time.Time
		at    time.Time
		want  bool
	}{
		{"same head, within its pace", v, "s1", time.Time{}, t0.Add(time.Hour), true},
		{"another head", v, "s2", time.Time{}, t0.Add(time.Minute), false},
		{"head unknown", v, "", time.Time{}, t0.Add(time.Minute), false},
		{"no check saved", savedPull{head: "", event: t0}, "", time.Time{}, t0.Add(time.Minute), false},
		{"an event here after it", v, "s1", t0.Add(time.Second), t0.Add(time.Minute), false},
		{"a saved event after it", savedPull{head: "s1", checked: t0, event: t0.Add(time.Second)}, "s1", time.Time{}, t0.Add(time.Minute), false},
		{"past the backstop", v, "s1", time.Time{}, t0.Add(sweepBackstop), false},
		{"in the future", v, "s1", time.Time{}, t0.Add(-time.Minute), false},
		{"waiting for CI, within ciWaitRecheck", savedPull{head: "s1", checked: t0, ciSince: t0}, "s1", time.Time{}, t0.Add(ciWaitRecheck - time.Second), true},
		{"waiting for CI, past ciWaitRecheck", savedPull{head: "s1", checked: t0, ciSince: t0}, "s1", time.Time{}, t0.Add(ciWaitRecheck), false},
		{"failed, within a round", savedPull{head: "s1", checked: t0, failed: true}, "s1", time.Time{}, t0.Add(round - time.Second), true},
		{"failed, past a round", savedPull{head: "s1", checked: t0, failed: true}, "s1", time.Time{}, t0.Add(round), false},
	} {
		if got := c.v.fresh(c.head, c.event, c.at, round); got != c.want {
			t.Errorf("%s: fresh %v, want %v", c.name, got, c.want)
		}
	}
}

// A repository with nothing saved is listed at a random point of the
// first round (injected here), not at once; one with saved facts follows
// its saved pace (#3697).
func TestSweepFactsNothingSavedIsSpreadOverTheFirstRound(t *testing.T) {
	t.Parallel()

	app, _, _ := sweepFixture(t, map[string]int{"acme/new": 1, "acme/old": 1})
	t0 := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	now := t0
	app.Now = func() time.Time { return now }
	db := newFakeSweepFacts()
	db.repos["acme/old"] = store.SweepRepo{Found: true, Active: t0.Add(-time.Minute), Listed: t0.Add(-time.Minute), Busy: true}
	app.KeepSweepFacts(db)
	var asked []time.Duration
	q := app.queue()
	q.mu.Lock()
	q.facts.start = func(n time.Duration) time.Duration { asked = append(asked, n); return 6 * time.Minute }
	q.mu.Unlock()

	got := sweepListings(app, &now, "acme/new", time.Minute, 10*time.Minute)
	if len(got) == 0 || !got[0].Equal(t0.Add(6*time.Minute)) {
		t.Fatalf("nothing saved: listed at %v, want first at %v (the injected start)", got, t0.Add(6*time.Minute))
	}
	if len(asked) != 1 || asked[0] != app.checkRound() {
		t.Fatalf("start asked %v, want once below one round (%v)", asked, app.checkRound())
	}
	now = t0
	got = sweepListings(app, &now, "acme/old", 30*time.Second, 10*time.Minute)
	if len(got) > 0 && got[0].Before(t0) {
		got = got[1:] // its saved listing, read back
	}
	if len(got) == 0 || !got[0].Equal(t0.Add(-time.Minute+app.checkRound()/2)) {
		t.Fatalf("saved pace: listed at %v, want first half a round after its saved listing", got)
	}
	if len(asked) != 1 {
		t.Fatal("a repository with saved facts was given a random start")
	}
}

// With the database down the sweep works as today: every repository at
// the busy pace, every pull request checked; the changes it couldn't save
// are saved once the database is back (#3697).
func TestSweepFactsDatabaseDown(t *testing.T) {
	t.Parallel()

	db := newFakeSweepFacts()
	db.fail = true
	app, taken, _ := sweepFixture(t, map[string]int{"acme/a": 2})
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.KeepSweepFacts(db)
	app.sweepOpenPulls(context.Background(), []string{"acme/a"}, 0, 0)
	if got := taken(); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("database down: queued %v, want [1 2] at once", got)
	}
	decidedHere(app, "acme/a", 1, "s1", "success", now)
	if err := app.SaveSweepFacts(context.Background()); err == nil {
		t.Fatal("saved with the database down")
	}
	// Read again next round, still down: still as today.
	app = newRound(app)
	app.sweepOpenPulls(context.Background(), []string{"acme/a"}, 0, 0)
	if got := taken(); !slices.Equal(got, []int{2}) {
		t.Fatalf("database down, next round: queued %v, want [2] (#1 checked here)", got)
	}
	db.mu.Lock()
	reads := db.reads
	db.fail = false
	db.mu.Unlock()
	if reads != 2 {
		t.Fatalf("%d reads of the saved facts, want one a round while they fail", reads)
	}
	if err := app.SaveSweepFacts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if p, ok := db.pull("acme/a", 1); !ok || p.Head != "s1" || !p.CheckedAt.Equal(now) {
		t.Fatalf("after the database came back: %+v %v, want #1's check saved", p, ok)
	}
}

// Changes that pile up past sweepDirtyMax (the database failing for long)
// are dropped, and the next save deletes every saved pull request's row:
// no copy skips a check on a row that may miss an event (#3697).
func TestSweepFactsTooManyChangesForgetSavedPulls(t *testing.T) {
	t.Parallel()

	db := newFakeSweepFacts()
	db.pulls["acme/a"] = map[int]store.SweepPull{1: {Number: 1, Head: "s1", CheckedAt: time.Now()}}
	app, _, _ := sweepFixture(t, map[string]int{"acme/a": 0})
	app.KeepSweepFacts(db)
	q := app.queue()
	q.mu.Lock()
	for i := range sweepDirtyMax + 1 {
		q.markPullLocked("acme/a", i+1)
	}
	q.mu.Unlock()
	if err := app.SaveSweepFacts(context.Background()); err != nil {
		t.Fatal(err)
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	if len(db.batches) != 1 || !db.batches[0].ForgetAllPulls {
		t.Fatalf("saves %d, want one deleting every saved pull request's row", len(db.batches))
	}
	if len(db.pulls["acme/a"]) > 1 {
		t.Fatalf("%d rows kept", len(db.pulls["acme/a"]))
	}
}

// The merge check's own result is what gets saved: the head it decided on,
// when, and since when it waits for CI; an event after it is saved too
// (#3697).
func TestSweepFactsSaveTheChecksDecided(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	app.App = ghapp.New(99, testAppKey(t), "http://unused.invalid")
	app.NoStartupChecks = true
	now := time.Date(2026, 11, 22, 4, 20, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	db := newFakeSweepFacts()
	app.KeepSweepFacts(db)
	h.mu.Lock()
	h.statuses = `{"state":"pending","total_count":1}`
	h.mu.Unlock()
	app.queueCICheck("acme/app", 42)
	now = now.Add(time.Minute)
	if app.runCheck(context.Background(), "acme/app", 42, 0) != 0 {
		t.Fatal("the check didn't run")
	}
	if err := app.SaveSweepFacts(context.Background()); err != nil {
		t.Fatal(err)
	}
	q := app.queue()
	q.mu.Lock()
	l := q.last[checkKey("acme/app", 42)]
	q.mu.Unlock()
	p, ok := db.pull("acme/app", 42)
	if !ok || p.Head == "" || p.Head != l.head || !p.CheckedAt.Equal(now) || !p.CISince.Equal(now) || p.Failed || !p.EventAt.Equal(now.Add(-time.Minute)) {
		t.Fatalf("saved %+v (found %v), want the check on %q at %v waiting for CI since then, its event a minute before", p, ok, l.head, now)
	}
	db.mu.Lock()
	r := db.repos["acme/app"]
	db.mu.Unlock()
	if !r.Found || !r.Active.Equal(now.Add(-time.Minute)) {
		t.Fatalf("repository saved %+v, want active at its event", r)
	}
	// Nothing changed since: no write.
	if err := app.SaveSweepFacts(context.Background()); err != nil {
		t.Fatal(err)
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	if len(db.batches) != 1 {
		t.Fatalf("%d saves, want 1: nothing changed after the first", len(db.batches))
	}
}

// The sweep never looks again at a check that ended when its pull request
// was merged or closed: nothing there can change, so it reads nothing for
// it; a waiting one of the same age is queued (#366).
func TestSweepSkipsEndedChecks(t *testing.T) {
	t.Parallel()

	app := &Server{Now: time.Now}
	old := app.Now().Add(-6 * time.Hour)
	decidedHere(app, "acme/app", 1, "s1", checkEndedMerged, old)
	decidedHere(app, "acme/app", 2, "s2", checkEndedClosed, old)
	decidedHere(app, "acme/app", 3, "s3", "in_progress", old)
	app.sweep()
	q := app.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	var due []string
	for k := range q.due {
		due = append(due, k)
	}
	if len(due) != 1 || due[0] != checkKey("acme/app", 3) {
		t.Errorf("queued %v, want only the waiting acme/app#3", due)
	}
}
