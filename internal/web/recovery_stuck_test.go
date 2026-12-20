package web

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// The Stuck panel's items become recovery items with their kind, a
// numbered ref and since only: an item with no since-time, a second
// main_red (recovery has its own) and a ref that isn't a number are left
// as the case would read them, and no Why or Fix is kept.
func TestRecoveryStuckItemsAreFacts(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	since := now.Add(-time.Hour)
	facts := recoveryFacts(dispatch.RepoFacts{MainRed: true}, nil, now)
	recoveryAddStuck(&facts, []stuck.Item{
		{Kind: stuck.MainRed, Ref: "main", Since: since, Why: "main fails"},
		{Kind: stuck.ReviewWaiting, Ref: "PR #12", Since: since, Why: "Secret title waits", Fix: "Ask alice"},
		{Kind: stuck.FlakyTest, Ref: "TestSecretName", Since: since},
		{Kind: stuck.ClaimQuiet, Ref: "#7"}, // no since-time
	})
	var got []string
	for _, it := range facts.Items {
		got = append(got, it.Kind+"@"+it.Ref+"@"+it.Since.Format(time.RFC3339))
	}
	want := []string{
		"main_red@main@0001-01-01T00:00:00Z", // recoveryNote sets its since
		"review_waiting@PR #12@" + since.Format(time.RFC3339),
		"flaky_test@@" + since.Format(time.RFC3339),
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("items %q, want %q", got, want)
	}
	// The dispatcher says main is green: Stuck now's main_red isn't added
	// either, so the case never says both.
	green := recoveryFacts(dispatch.RepoFacts{}, nil, now)
	recoveryAddStuck(&green, []stuck.Item{{Kind: stuck.MainRed, Ref: "main", Since: since}})
	if len(green.Items) != 0 {
		t.Fatalf("main_red added while main is green: %+v", green.Items)
	}
	c := recovery.BuildCase(facts).Render()
	for _, bad := range []string{"Secret", "alice", "TestSecretName"} {
		if strings.Contains(c, bad) {
			t.Fatalf("the case carries outside text %q:\n%s", bad, c)
		}
	}
}

// Through the dispatcher's own path: a stuck item from the Stuck panel
// opens a check at since + Recover after with nothing else happening but
// the timer's run, the helper sees its fixed words and ref, and the told
// line covers it while it stays stuck.
func TestRecoveryStuckItemBecomesDue(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: `{"cause":"Nobody reviews it.","action":"ask_person","sure":"low"}`}
	s, db := recoveryServer(t, &now, asker)
	s.Events = &events.Log{}
	s.Router = &route.Router{ConfigFor: func(string) (config.Config, error) { return dueCfg, nil }}
	repo := "acme/due-stuck"
	since := now.Add(-10 * time.Minute)
	items := []stuck.Item{{Kind: stuck.ReviewWaiting, Ref: "PR #12", Since: since, Why: "Secret title", Fix: "Ask alice"}}
	var f *dispatch.RepoFacts
	run := func() {
		f = &dispatch.RepoFacts{}
		s.recoveryNote(context.Background(), repo, f, nil, nil, nil, func() []stuck.Item { return items })
	}
	kicks := &kickLog{}
	s.Launch.Kick = func(r string) { kicks.kick(r); run() } // the dispatcher's run
	run()
	settleBackground(t, s)
	if len(db.checks) != 0 {
		t.Fatalf("a check opened before Recover after: %+v", db.checks)
	}
	m := s.recoveryMemory()
	m.mu.Lock()
	tm := m.timers[repo]
	m.mu.Unlock()
	if tm == nil || !tm.at.Equal(since.Add(30*time.Minute)) {
		t.Fatalf("timer %+v, want one at %v", tm, since.Add(30*time.Minute))
	}
	t.Cleanup(func() { tm.t.Stop() })
	now = tm.at
	s.recoveryFire(repo, tm)
	settleBackground(t, s)
	if len(kicks.list()) != 1 || len(db.checks) != 1 || len(asker.asked) != 1 {
		t.Fatalf("kicks %v, checks %d, asks %d: want one each", kicks.list(), len(db.checks), len(asker.asked))
	}
	asked := asker.asked[0]
	if !strings.Contains(asked, "waits for a review") || !strings.Contains(asked, "PR #12") {
		t.Fatalf("the case misses the stuck item:\n%s", asked)
	}
	if strings.Contains(asked, "Secret") || strings.Contains(asked, "alice") {
		t.Fatalf("the case carries outside text:\n%s", asked)
	}
	run() // the next dispatcher run shows the told line
	want := `Stuck. Suggested by the test model: "Nobody reviews it."`
	if len(f.WatchdogHolds) != 1 || f.WatchdogHolds[0] != want {
		t.Fatalf("held lines %q, want %q", f.WatchdogHolds, want)
	}
}

// Every kind the Stuck panel shows (stuck.Kinds) reads in the case's
// fixed words, never as its bare token.
func TestRecoveryStuckKindsHaveWords(t *testing.T) {
	t.Parallel()
	if len(stuck.Kinds) < 30 {
		t.Fatalf("only %d kinds", len(stuck.Kinds))
	}
	for _, k := range stuck.Kinds {
		if w := recovery.Words(k); strings.HasPrefix(w, "stuck") {
			t.Errorf("%s reads %q", k, w)
		}
	}
}

// The dispatcher's list for recovery is Stuck now as the panel shows it,
// with the task queue (a question waiting for an answer is in it), worked
// out once however many ask. The CI hold alone reads no task source; when
// recovery will want the list, the hold shares that one.
func TestRecoveryStuckListsShareOneList(t *testing.T) {
	t.Parallel()
	_, app, _ := mergeSite(t)
	since := app.Now().Add(-3 * time.Hour).UTC().Truncate(time.Second)
	src := &countedAsked{askedSource: askedSource{list: []route.Question{{Ref: "#448", At: since}}}}
	app.Router.TaskSources = []route.TaskSource{src}
	ctx := context.Background()
	bare := &stuckLists{s: app, ctx: ctx, repo: "acme/app", q: &route.Queue{}}
	if items := bare.Any(); len(items) != 0 || src.reads() != 0 {
		t.Fatalf("the CI hold's list: %+v, %d question reads; want none", items, src.reads())
	}
	l := &stuckLists{s: app, ctx: ctx, repo: "acme/app", q: &route.Queue{}, full: true, readAsked: true} // the improver is on
	if src.reads() != 0 {
		t.Fatal("worked out before anyone asked")
	}
	l.Any() // the CI hold, first
	items := l.Full()
	if len(items) != 1 || items[0].Kind != stuck.NeedsAnswer || items[0].Ref != "#448" {
		t.Fatalf("items %+v, want the needs_answer for #448", items)
	}
	l.Full()
	if n := src.reads(); n != 1 {
		t.Fatalf("the questions were read %d times, want once", n)
	}
	facts := recoveryFacts(dispatch.RepoFacts{}, nil, app.Now())
	recoveryAddStuck(&facts, items)
	if len(facts.Items) != 1 || facts.Items[0].Kind != stuck.NeedsAnswer || facts.Items[0].Ref != "#448" {
		t.Fatalf("recovery items %+v", facts.Items)
	}
}

type countedAsked struct {
	askedSource
	mu sync.Mutex
	n  int
}

func (c *countedAsked) AskedSince(ctx context.Context, repo, label string) ([]route.Question, error) {
	c.mu.Lock()
	c.n++
	c.mu.Unlock()
	return c.askedSource.AskedSince(ctx, repo, label)
}

func (c *countedAsked) reads() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// Each time all that is newly stuck only a person can clear, a check by
// the rules alone is due: no helper asked, no check counted, and the told
// line says a person must act. That holds after an earlier check too. A
// new person-only thing that comes with another new thing goes to the
// helper as usual.
func TestRecoveryPersonOnlyTakesTheRules(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	asker := &fakeAsker{answer: `{"cause":"Nobody reviews it.","action":"ask_person","sure":"low"}`}
	s, db := recoveryServer(t, &now, asker)
	s.Events = &events.Log{}
	s.Router = &route.Router{ConfigFor: func(string) (config.Config, error) { return dueCfg, nil }}
	repo := "acme/person-only"
	ctx := context.Background()
	var items []stuck.Item
	run := func() *dispatch.RepoFacts {
		f := &dispatch.RepoFacts{}
		s.recoveryNote(ctx, repo, f, nil, nil, nil, func() []stuck.Item { return items })
		settleBackground(t, s)
		return f
	}
	stuckFor := func(kind, ref string) stuck.Item {
		return stuck.Item{Kind: kind, Ref: ref, Since: now.Add(-time.Hour)}
	}
	counted := func() int {
		db.mu.Lock()
		defer db.mu.Unlock()
		n := 0
		for _, c := range db.counts {
			n += c
		}
		return n
	}
	helpers := func() []string {
		db.mu.Lock()
		defer db.mu.Unlock()
		var out []string
		for _, c := range db.checks {
			out = append(out, c.Helper)
		}
		return out
	}

	// Only a person-only thing, nothing checked yet.
	items = []stuck.Item{stuckFor(stuck.NeedsAnswer, "#9")}
	run()
	if len(asker.asked) != 0 || counted() != 0 || strings.Join(helpers(), ",") != "rules" {
		t.Fatalf("asked %d, counted %d, checks %v: want one by the rules, nothing asked or counted", len(asker.asked), counted(), helpers())
	}
	if f := run(); len(f.WatchdogHolds) != 1 || f.WatchdogHolds[0] != recoveryPersonLine {
		t.Fatalf("held lines %q, want %q", f.WatchdogHolds, recoveryPersonLine)
	}
	// The Needs-you item says only a person can clear it (#284).
	if n := s.recoveryNeedFor(ctx, repo); n == nil || n.Cause != "" || n.Person != strings.TrimPrefix(recoveryPersonLine, "Stuck. ") {
		t.Fatalf("Needs-you item %+v: want no cause and the person sentence", n)
	}

	// A thing the helper can help with: the helper is asked.
	now = now.Add(31 * time.Minute)
	items = append(items, stuckFor(stuck.ReviewWaiting, "PR #12"))
	run()
	if len(asker.asked) != 1 || counted() != 1 {
		t.Fatalf("asked %d, counted %d: want the helper once", len(asker.asked), counted())
	}

	// After that check, a new person-only thing alone: the rules again,
	// keeping the helper's cause for what is still stuck. A watchdog
	// finding not tried yet doesn't send it to the helper.
	now = now.Add(31 * time.Minute)
	items = append(items, stuckFor(stuck.PathsUnread, "#10"))
	f := &dispatch.RepoFacts{}
	s.recoveryNote(ctx, repo, f, []watchdog.Finding{{Invariant: watchdog.IdleTeam, Since: now.Add(-time.Hour)}}, nil, nil, func() []stuck.Item { return items })
	settleBackground(t, s)
	if len(asker.asked) != 1 || counted() != 1 || strings.Join(helpers(), ",") != "rules,hosted,rules" {
		t.Fatalf("asked %d, counted %d, checks %v: want a second check by the rules", len(asker.asked), counted(), helpers())
	}
	want := `Stuck. Suggested by the test model: "Nobody reviews it." ` + recoveryPersonRest
	f = &dispatch.RepoFacts{}
	s.recoveryNote(ctx, repo, f, []watchdog.Finding{{Invariant: watchdog.IdleTeam, Since: now.Add(-time.Hour)}}, nil, nil, func() []stuck.Item { return items })
	settleBackground(t, s)
	if len(f.WatchdogHolds) != 1 || f.WatchdogHolds[0] != want {
		t.Fatalf("held lines %q, want %q", f.WatchdogHolds, want)
	}
	// The Needs-you item keeps the helper's cause and who gave it, as
	// the told line does, with the person sentence among its details
	// (#284); nothing more is counted.
	n := s.recoveryNeedFor(ctx, repo)
	if n == nil || n.Cause != "Nobody reviews it." || n.Helper != "the test model" || n.Person != recoveryPersonRest || counted() != 1 {
		t.Fatalf("Needs-you item %+v, counted %d: want the earlier cause by the test model, the person sentence, nothing more counted", n, counted())
	}
	if row := (liveData{Repo: repo}).recoveryRow(*n); row.Title != "“Nobody reviews it.”" || !slices.Contains(row.Details, recoveryPersonRest) {
		t.Fatalf("row %q, details %q", row.Title, row.Details)
	}
	// Another person-only thing alone keeps it still.
	now = now.Add(31 * time.Minute)
	items = append(items, stuckFor(stuck.PathsUnread, "#13"))
	s.recoveryNote(ctx, repo, &dispatch.RepoFacts{}, []watchdog.Finding{{Invariant: watchdog.IdleTeam, Since: now.Add(-time.Hour)}}, nil, nil, func() []stuck.Item { return items })
	settleBackground(t, s)
	if n := s.recoveryNeedFor(ctx, repo); strings.Join(helpers(), ",") != "rules,hosted,rules,rules" || n == nil || n.Cause != "Nobody reviews it." || n.Helper != "the test model" {
		t.Fatalf("checks %v, Needs-you item %+v: want the cause kept again", helpers(), n)
	}

	// A new person-only thing with another new thing: the helper is asked.
	now = now.Add(31 * time.Minute)
	items = append(items, stuckFor(stuck.NeedsAnswer, "#11"), stuckFor(stuck.ClaimQuiet, "#7"))
	run()
	if len(asker.asked) != 2 || counted() != 2 {
		t.Fatalf("asked %d, counted %d: want the helper asked again", len(asker.asked), counted())
	}
}

// The told line stays while every thing it was told for is still stuck,
// another one joining included, and goes once one of them clears.
func TestRecoveryToldLineKeptWhileItsThingsStay(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s, _ := recoveryServer(t, &now, &fakeAsker{})
	told := recovery.Facts{Now: now, Items: []recovery.Item{{Kind: "review_waiting", Ref: "PR #12"}}}
	key := recovery.StuckKey(told)
	s.recoveryRemember("acme/app", recoveryTold{key: key, line: "Stuck. told", at: now})
	ctx := context.Background()
	grown := told
	grown.Items = append(grown.Items, recovery.Item{Kind: "claim_quiet", Ref: "#7"})
	if got := s.recoveryHeldLine(ctx, "acme/app", recovery.StuckKey(grown), now); got != "Stuck. told" {
		t.Fatalf("with one more stuck thing: %q", got)
	}
	other := recovery.Facts{Now: now, Items: []recovery.Item{{Kind: "claim_quiet", Ref: "#7"}}}
	if got := s.recoveryHeldLine(ctx, "acme/app", recovery.StuckKey(other), now); got != "" {
		t.Fatalf("with the told thing cleared: %q", got)
	}
}

// With recovery on and the improver off, the dispatcher's run reads the
// questions waiting for an answer from nothing: a cold cache, then a stale
// one, make exactly the reads the run made before recovery used Stuck now.
func TestRecoveryDispatcherRunReadsNoQuestions(t *testing.T) {
	t.Parallel()
	reads := func(recoveryOn bool) []int {
		h := newDispatchHost(t)
		h.set(func() {
			h.issues = []string{`{"number":11,"title":"Asked","body":"Paths: x/**","labels":[{"name":"needs-answer"}]}`}
		})
		if recoveryOn {
			h.app.Recovery.Store = &fakeRecoveryStore{}
		}
		var out []int
		h.facts(t) // cold
		settleBackground(t, h.app)
		out = append(out, h.read("questions"))
		later := dispatchNow.Add(2 * time.Minute) // past the questions' minute: stale
		h.clock = func() time.Time { return later }
		h.app.Now, h.app.Router.Now = h.clock, h.clock
		h.facts(t)
		settleBackground(t, h.app)
		return append(out, h.read("questions"))
	}
	off, on := reads(false), reads(true)
	if !slices.Equal(off, on) {
		t.Fatalf("question reads with recovery on %v, off %v: want the same", on, off)
	}
}
