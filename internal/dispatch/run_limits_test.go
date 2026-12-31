package dispatch

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
)

func TestRunLimitedLauncherWaitsAndAnotherIsUsed(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-reviewer000a", "acme/app", launcher.RoleReviewer)
	h.addLauncher("l-reviewer000b", "acme/app", launcher.RoleReviewer)
	h.facts = RepoFacts{WaitingReview: []PRHead{{PR: 7, Head: "abc123"}}}
	h.kind.answer("l-reviewer000a", launcher.Outcome{Result: launcher.ResultLimited, RetryAfter: 10 * time.Minute, Detail: "429"})

	// A starts first (both never started: the older one), and answers 429.
	h.run()
	made := h.store.made(0)
	if len(made) != 1 || made[0].LauncherID != "l-reviewer000a" || made[0].Result != launcher.ResultLimited {
		t.Fatalf("first run: %+v", made)
	}
	if want := start0.Add(10 * time.Minute); !made[0].RetryAt.Equal(want) {
		t.Fatalf("saved try-again time %v, want %v", made[0].RetryAt, want)
	}
	// The next run uses B for the same pull request: the limited start
	// started nothing.
	h.clock.Add(time.Minute)
	h.run()
	made = h.store.made(0)
	if len(made) != 2 || made[1].LauncherID != "l-reviewer000b" || made[1].Result != launcher.ResultSent || made[1].Head != "abc123" {
		t.Fatalf("second run: %+v", made)
	}
	// Before A's RetryAfter passed, only B is usable; after, A (its last
	// start is the older one) starts the next review.
	h.kind.answer("l-reviewer000a", launcher.Outcome{Result: launcher.ResultSent})
	h.clock.Add(CallInWindow + time.Second) // B's reviewer no longer counts as running
	h.facts = RepoFacts{WaitingReview: []PRHead{{PR: 8, Head: "def456"}}}
	h.run()
	made = h.store.made(0)
	if len(made) != 3 || made[2].LauncherID != "l-reviewer000a" {
		t.Fatalf("after RetryAfter: %+v", made)
	}

	// A Runner that never saw the 429 (a restart, another server copy)
	// holds A back for the hour after it.
	h2 := newHarness(t)
	h2.addLauncher("l-reviewer000a", "acme/app", launcher.RoleReviewer)
	h2.addLauncher("l-reviewer000b", "acme/app", launcher.RoleReviewer)
	h2.addStart("s-00000000a1", "l-reviewer000a", launcher.RoleReviewer, 30*time.Minute, launcher.ResultLimited)
	h2.addStart("s-00000000b1", "l-reviewer000b", launcher.RoleReviewer, 20*time.Minute, launcher.ResultSent)
	h2.facts = RepoFacts{WaitingReview: []PRHead{{PR: 9, Head: "aaa111"}}}
	h2.run()
	if made := h2.store.made(2); len(made) != 1 || made[0].LauncherID != "l-reviewer000b" {
		t.Fatalf("within the hour after a 429: %+v", made)
	}
	h2.clock.Add(31 * time.Minute)
	h2.facts = RepoFacts{WaitingReview: []PRHead{{PR: 10, Head: "bbb222"}}}
	h2.run()
	if made := h2.store.made(2); len(made) != 2 || made[1].LauncherID != "l-reviewer000a" {
		t.Fatalf("an hour after a 429: %+v", made)
	}
}

// A 429's Retry-After is saved with its start (#5014): a new Runner on the
// same database (a restart, another server copy) waits only that long,
// and the Agents page's hold (BackoffOf) says the same time.
func TestRunLimitedRetryAfterSurvivesRestart(t *testing.T) {
	t.Parallel()
	db := testStore(t)
	ctx := context.Background()
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	l := launcher.Launcher{ID: "l-reviewer000a", Repo: "acme/app", Kind: "fake", Role: launcher.RoleReviewer, URL: testURL,
		Sealed: sealer.Seal("l-reviewer000a", testSecret), Created: start0}
	if err := db.AddLauncher(ctx, l); err != nil {
		t.Fatal(err)
	}
	clk := &clock{t: start0}
	facts := RepoFacts{WaitingReview: []PRHead{{PR: 7, Head: "abc123"}}}
	newRunner := func(kind *launcher.Fake, st *dbStore) *Runner {
		kinds := new(launcher.Registry)
		kinds.Register(kind)
		return &Runner{
			RepoFacts: func(context.Context, string) (RepoFacts, error) {
				f := facts
				f.Repo = "acme/app"
				return f, nil
			},
			Store: st, Kinds: kinds, Sealer: sealer, Now: clk.Now,
			Log:          slog.New(slog.DiscardHandler),
			startTimeout: time.Minute,
		}
	}
	run := func(r *Runner) {
		t.Helper()
		if err := r.Run(ctx, "acme/app"); err != nil {
			t.Fatal(err)
		}
	}
	first := &launcher.Fake{}
	first.SetOutcome(launcher.Outcome{Result: launcher.ResultLimited, RetryAfter: 10 * time.Minute}, nil)
	firstStore := &dbStore{DB: db}
	run(newRunner(first, firstStore))
	starts, err := db.RecentStarts(ctx, "acme/app", start0.Add(-time.Hour))
	if err != nil || len(starts) != 1 || starts[0].Result != launcher.ResultLimited {
		t.Fatalf("after the 429: %+v, %v", starts, err)
	}
	if want := start0.Add(10 * time.Minute); !starts[0].RetryAt.Equal(want) {
		t.Fatalf("saved try-again time %v, want %v", starts[0].RetryAt, want)
	}
	if b, ok := BackoffOf(l.ID, false, starts, start0.Add(time.Minute)); !ok || !b.Limited || !b.Until.Equal(start0.Add(10*time.Minute)) {
		t.Fatalf("Team's hold: %+v, %v", b, ok)
	}

	// A restart: the first copy stops, and a new Runner that never saw
	// the 429 runs on the same database.
	firstStore.stop()
	again := &launcher.Fake{}
	again.SetOutcome(launcher.Outcome{Result: launcher.ResultSent}, nil)
	restarted := newRunner(again, &dbStore{DB: db})
	clk.Add(9 * time.Minute)
	run(restarted)
	if n := len(again.Calls()); n != 0 {
		t.Fatalf("%d starts before the Retry-After passed", n)
	}
	clk.Add(2 * time.Minute)
	run(restarted)
	if n := len(again.Calls()); n != 1 {
		t.Fatalf("%d starts after the Retry-After passed, want 1 (not the full hour)", n)
	}
}

// limitEnd counts a saved try-again time only inside the hour after the
// 429; none, or one outside it, waits the full hour (fail closed).
func TestLimitEnd(t *testing.T) {
	t.Parallel()
	hour := start0.Add(LimitWindow)
	for _, c := range []struct {
		name  string
		retry time.Time
		want  time.Time
	}{
		{"none saved", time.Time{}, hour},
		{"ten minutes", start0.Add(10 * time.Minute), start0.Add(10 * time.Minute)},
		{"before the answer", start0.Add(-time.Minute), hour},
		{"at the answer", start0, hour},
		{"past the hour", start0.Add(2 * time.Hour), hour},
	} {
		if got := limitEnd(launcher.Start{At: start0, RetryAt: c.retry}); !got.Equal(c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// BackoffOf holds a launcher until its saved try-again time, and of
// several 429s, until the one whose wait ends last, as a run does.
func TestBackoffOfUsesSavedRetryAt(t *testing.T) {
	t.Parallel()
	id := "l-reviewer000a"
	short := launcher.Start{ID: "s-0000000002", LauncherID: id, At: start0.Add(5 * time.Minute), Result: launcher.ResultLimited, RetryAt: start0.Add(6 * time.Minute)}
	long := launcher.Start{ID: "s-0000000001", LauncherID: id, At: start0, Result: launcher.ResultLimited}
	b, ok := BackoffOf(id, false, []launcher.Start{short}, start0.Add(5*time.Minute))
	if !ok || !b.Until.Equal(short.RetryAt) || b.StartID != short.ID {
		t.Fatalf("one 429: %+v, %v", b, ok)
	}
	if _, ok := BackoffOf(id, false, []launcher.Start{short}, short.RetryAt); ok {
		t.Fatal("still held once the saved time passed")
	}
	b, ok = BackoffOf(id, false, []launcher.Start{short, long}, start0.Add(7*time.Minute))
	if !ok || !b.Until.Equal(start0.Add(LimitWindow)) || b.StartID != long.ID {
		t.Fatalf("two 429s: %+v, %v", b, ok)
	}
}

func TestStartsUsed(t *testing.T) {
	starts := []launcher.Start{
		{LauncherID: "l-1", Result: launcher.ResultSent},
		{LauncherID: "l-1", Result: launcher.ResultFailed},
		{LauncherID: "l-w", Result: launcher.ResultFailed},
		{LauncherID: "l-w", Result: launcher.ResultSent},
	}
	if n := StartsUsed(starts, nil); n != 4 {
		t.Fatalf("no waiting connections: %d, want 4", n)
	}
	if n := StartsUsed(starts, func(id string) bool { return id == "l-w" }); n != 3 {
		t.Fatalf("a waiting connection's failed start: %d, want 3", n)
	}
}

// A launcher's test start never counts against the day's starts (#2584),
// whether it was sent or failed.
func TestStartsUsedLeavesOutTestStarts(t *testing.T) {
	t.Parallel()

	starts := []launcher.Start{
		{LauncherID: "l-1", Result: launcher.ResultSent},
		{LauncherID: "l-1", Rule: RuleTest, Result: launcher.ResultSent},
		{LauncherID: "l-1", Rule: RuleTest, Result: launcher.ResultFailed},
	}
	if n := StartsUsed(starts, nil); n != 1 {
		t.Fatalf("%d starts counted, want 1 (test starts left out)", n)
	}
}

// The budget the dispatcher enforces leaves test starts out too: a day's
// worth of real starts minus one, plus test starts, still leaves room for
// one more start.
func TestRunBudgetLeavesOutTestStarts(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	for i := 0; i < DefaultBudget-1; i++ {
		h.addStart(fmt.Sprintf("s-%010x", i), "l-builder00001", launcher.RoleBuilder, time.Duration(i)*time.Hour+30*time.Minute, launcher.ResultSent)
	}
	for i := 0; i < 3; i++ {
		h.addStart(fmt.Sprintf("s-%010x", 0xf0+i), "l-builder00001", launcher.RoleBuilder, time.Duration(i)*time.Hour+45*time.Minute, launcher.ResultSent)
		h.store.mu.Lock()
		h.store.starts[len(h.store.starts)-1].Rule = RuleTest
		h.store.mu.Unlock()
	}
	h.freeTask()
	h.run()
	if n := len(h.kind.Calls()); n != 1 {
		t.Fatalf("%d starts, want 1: test starts used the budget\n%s", n, h.logs.String())
	}
}

func TestRunBudgetStopsStarts(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	// 24 starts in the last 24 hours (failed ones count too), and older
	// ones that don't. None failed in the last hour (that would hold the
	// launcher back on its own).
	for i := 0; i < DefaultBudget; i++ {
		result := launcher.ResultSent
		if i%3 == 1 {
			result = launcher.ResultFailed
		}
		h.addStart(fmt.Sprintf("s-%010x", i), "l-builder00001", launcher.RoleBuilder, time.Duration(i)*time.Hour+30*time.Minute, result)
	}
	h.addStart("s-00000000ff", "l-builder00001", launcher.RoleBuilder, 25*time.Hour, launcher.ResultSent)
	h.freeTask()
	h.run()
	if n := len(h.kind.Calls()); n != 0 {
		t.Fatalf("%d starts past the budget", n)
	}
	if !strings.Contains(h.logs.String(), "agent starts of the last 24 hours are used") {
		t.Fatalf("no reason logged:\n%s", h.logs.String())
	}
	// Once the oldest leaves the 24 hours, one more is allowed.
	h.clock.Add(2 * time.Hour)
	h.run()
	if n := len(h.kind.Calls()); n != 1 {
		t.Fatalf("%d starts once the budget had room, want 1", n)
	}
}

// #373: a whole run has a time limit, so a hung RepoFacts can't keep a
// slot and the repository's lock.
func TestRunTimeLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t)
		h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
		h.runner.runTimeout = 50 * time.Millisecond
		h.runner.RepoFacts = func(ctx context.Context, _ string) (RepoFacts, error) {
			<-ctx.Done() // hangs until the run's time is up
			return RepoFacts{}, ctx.Err()
		}
		start := time.Now()
		err := h.runner.Run(context.Background(), "acme/app")
		if err == nil {
			t.Fatal("a hung run ended without an error")
		}
		if took := time.Since(start); took > 2*time.Second {
			t.Fatalf("a hung run took %v", took)
		}
		h.store.mu.Lock()
		locked := len(h.store.locked)
		h.store.mu.Unlock()
		if locked != 0 {
			t.Fatal("the repository's lock is still held after the run's time was up")
		}
	})
}

// The repository's "Starts a day" setting (RepoFacts.DailyStarts) replaces
// DefaultBudget, both ways; and Held says why work was held, for
// repo_status.
func TestRunDailyStartsSettingAndHeld(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	for i := 0; i < DefaultBudget; i++ {
		h.addStart(fmt.Sprintf("s-%010x", i), "l-builder00001", launcher.RoleBuilder, 2*time.Hour, launcher.ResultSent)
	}
	h.freeTask()
	h.run()
	if n := len(h.kind.Calls()); n != 0 {
		t.Fatalf("%d starts past the default budget", n)
	}
	if got := h.runner.Held("ACME/app"); len(got) != 1 || got[0].Why != "All 24 agent starts of the last 24 hours are used." {
		t.Fatalf("held: %+v", got)
	}
	// A bigger budget lets work start again; nothing is held then.
	h.freeTask()
	h.facts.DailyStarts = 60
	h.run()
	if n := len(h.kind.Calls()); n != 1 {
		t.Fatalf("%d starts with room in a budget of 60, want 1", n)
	}
	if got := h.runner.Held("acme/app"); got != nil {
		t.Fatalf("held after a start: %+v", got)
	}
	// A smaller one holds work back sooner.
	h.clock.Add(time.Hour)
	h.freeTask()
	h.facts.DailyStarts = 5
	h.run()
	if n := len(h.kind.Calls()); n != 1 {
		t.Fatalf("%d starts past a budget of 5", n)
	}
	if got := h.runner.Held("acme/app"); len(got) != 1 || got[0].Why != "All 5 agent starts of the last 24 hours are used." {
		t.Fatalf("held with a budget of 5: %+v", got)
	}
	if got := h.runner.Held("other/repo"); got != nil {
		t.Fatalf("held for a repository that never ran: %+v", got)
	}
}

// A start whose run sent its final report (launcher.Start.Ended) reaches
// Decide as ended, so it stops counting as running at once (#1939); one
// with no end known counts as before.
func TestDecideStartsCarriesTheEnd(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 14, 6, 0, 0, 0, time.UTC)
	starts := []launcher.Start{
		{ID: "s-a", Role: launcher.RoleBuilder, Rule: string(RuleFixMain), At: now.Add(-3 * time.Minute), CalledIn: now.Add(-2 * time.Minute), Ended: now.Add(-time.Minute), Result: launcher.ResultSent},
		{ID: "s-b", Role: launcher.RoleBuilder, Rule: string(RuleFixMain), At: now.Add(-3 * time.Minute), CalledIn: now.Add(-2 * time.Minute), Result: launcher.ResultSent},
	}
	got := decideStarts(starts, nil)
	if len(got) != 2 || !got[0].Ended || got[1].Ended {
		t.Fatalf("decideStarts: %+v", got)
	}
	if StartRunning(got[0], now) || !StartRunning(got[1], now) {
		t.Fatalf("running: ended %v, not ended %v; want false, true", StartRunning(got[0], now), StartRunning(got[1], now))
	}
}
