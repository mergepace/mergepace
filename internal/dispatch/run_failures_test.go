package dispatch

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/launcher"
)

// #373: a launcher that answered failed is backed off like a limited one,
// so it can't use the day's budget in minutes: the next run uses another
// launcher of the same role, and with no other, nothing starts.
func TestRunBacksOffFailedLaunchers(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder0000a", "acme/app", launcher.RoleBuilder)
	h.addLauncher("l-builder0000b", "acme/app", launcher.RoleBuilder)
	// Three failed answers in a row from A; B started more recently, so A
	// (the older last start) would go first if failing didn't count.
	for i, ago := range []time.Duration{3 * time.Minute, 2 * time.Minute, time.Minute} {
		h.addStart(fmt.Sprintf("s-00000000f%d", i), "l-builder0000a", launcher.RoleBuilder, ago, launcher.ResultFailed)
	}
	h.addStart("s-00000000b1", "l-builder0000b", launcher.RoleBuilder, 10*time.Minute, launcher.ResultSent)
	h.freeTask()
	h.run()
	if made := h.store.made(4); len(made) != 1 || made[0].LauncherID != "l-builder0000b" {
		t.Fatalf("picked: %+v, want B", made)
	}

	// A launcher that answers failed is tried again after a short, growing
	// wait (FailWait), not after the full hour, and its streak is read back
	// from the saved starts.
	h2 := newHarness(t)
	h2.addLauncher("l-builder0000c", "acme/app", launcher.RoleBuilder)
	h2.kind.answer("l-builder0000c", launcher.Outcome{Result: launcher.ResultFailed, Detail: "500"})
	h2.freeTask()
	h2.run()
	h2.clock.Add(time.Minute)
	h2.run()
	if n := len(h2.kind.Calls()); n != 1 {
		t.Fatalf("%d starts sent to a failing connection within its first wait, want 1", n)
	}
	for i, wait := range []time.Duration{FailWait(1), FailWait(2), FailWait(3), FailWait(4)} {
		// Just before the wait ends: still held. Then it ends: tried again.
		h2.clock.Add(wait - time.Minute - time.Second)
		h2.run()
		if n := len(h2.kind.Calls()); n != i+1 {
			t.Fatalf("after failure %d: %d starts before its wait of %v ended, want %d", i+1, n, wait, i+1)
		}
		h2.clock.Add(time.Second + time.Minute) // past the wait, counted from the answer
		h2.run()
		if n := len(h2.kind.Calls()); n != i+2 {
			t.Fatalf("after failure %d: %d starts once %v passed, want %d", i+1, n, wait, i+2)
		}
		h2.clock.Add(time.Minute)
	}
}

// The waits grow 2, 5, 15 minutes, then the full hour, and a failing
// launcher uses only four starts in its first half hour of failing.
func TestFailWaitGrows(t *testing.T) {
	t.Parallel()
	want := []time.Duration{2 * time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, time.Hour}
	for i, w := range want {
		if got := FailWait(i + 1); got != w {
			t.Errorf("FailWait(%d) = %v, want %v", i+1, got, w)
		}
	}
	if FailWait(1)+FailWait(2)+FailWait(3) > 30*time.Minute {
		t.Error("the first three waits are over half an hour")
	}
}

// A launcher failing for a day is tried once per wait, never faster: the
// day's start budget can't drain in minutes (fake clock).
func TestFailingLauncherDoesNotDrainTheBudget(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder0000d", "acme/app", launcher.RoleBuilder)
	h.kind.answer("l-builder0000d", launcher.Outcome{Result: launcher.ResultFailed, Detail: "500"})
	h.freeTask()
	h.run()
	for i := 0; i < 30; i++ { // every minute for half an hour
		h.clock.Add(time.Minute)
		h.run()
	}
	// At 0, 2, 7 and 22 minutes; the next is an hour after that.
	if n := len(h.kind.Calls()); n != 4 {
		t.Fatalf("%d starts in half an hour of failing, want 4", n)
	}
}

// A Test that passes lifts the hold at once: a sent start after the failed
// ones.
func TestPassingTestLiftsFailedHold(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder0000e", "acme/app", launcher.RoleBuilder)
	for i, ago := range []time.Duration{3 * time.Minute, 2 * time.Minute, time.Minute} {
		h.addStart(fmt.Sprintf("s-00000000e%d", i), "l-builder0000e", launcher.RoleBuilder, ago, launcher.ResultFailed)
	}
	now := h.clock.Now()
	p := h.runner.newPool("acme/app", h.store.launchers, h.store.starts, now)
	if p.slots[0].ok(launcher.RoleBuilder, now) {
		t.Fatal("a connection that just failed three times isn't held back")
	}
	h.addStart("s-00000000e9", "l-builder0000e", launcher.RoleBuilder, 0, launcher.ResultSent)
	p = h.runner.newPool("acme/app", h.store.launchers, h.store.starts, now)
	if !p.slots[0].ok(launcher.RoleBuilder, now) {
		t.Fatal("a passing start didn't lift the failed hold")
	}
}

// A run that fails says what it couldn't do, then ": <cause>", with the
// cause kept for errors.Is.
func TestRunErrorNamesTheCause(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	cause := errors.New("rate limited")
	h.runner.RepoFacts = func(context.Context, string) (RepoFacts, error) { return RepoFacts{}, cause }
	err := h.runner.Run(context.Background(), "acme/app")
	if err == nil || err.Error() != "Couldn't read the facts of acme/app: rate limited" || !errors.Is(err, cause) {
		t.Fatalf("Run: %v; want \"Couldn't read the facts of acme/app: rate limited\" wrapping the cause", err)
	}
}

// creditStore is interrupted.AccountMemory with the stops a test adds
// (CreditStore).
type creditStore struct {
	interrupted.AccountMemory
	mu    sync.Mutex
	stops []interrupted.AccountHold
	reads int
}

func (c *creditStore) stop(h interrupted.AccountHold) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stops = append([]interrupted.AccountHold{h}, c.stops...)
}

func (c *creditStore) CreditStops(_ context.Context, repo string, since time.Time) ([]interrupted.AccountHold, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	var out []interrupted.AccountHold
	for _, h := range c.stops {
		if strings.EqualFold(h.Repo, repo) && !h.Since.Before(since) {
			out = append(out, h)
		}
	}
	return out, nil
}

// creditHarness is a harness whose launchers ids ran as account octo (a
// start of each that called in through the connector an hour ago), with a
// free task and a credit store.
func creditHarness(t *testing.T, ids ...string) (*harness, *creditStore) {
	t.Helper()
	h := newHarness(t)
	cs := &creditStore{}
	h.runner.Credits = cs
	for i, id := range ids {
		h.addLauncher(id, "acme/app", launcher.RoleBuilder)
		h.addStart(fmt.Sprintf("s-0000000c%02d", i), id, launcher.RoleBuilder, time.Hour, launcher.ResultSent)
		h.store.mu.Lock()
		h.store.starts[len(h.store.starts)-1].MCPLogin = "Octo"
		h.store.mu.Unlock()
	}
	h.freeTask()
	return h, cs
}

// sent is the starts made from before on, through each launcher.
func (h *harness) sentSince(before int) map[string]int {
	out := map[string]int{}
	for _, s := range h.store.made(before) {
		out[s.LauncherID]++
	}
	return out
}

// #1468: a stop for credits holds every launcher whose runs sign in as that
// account, and never marks one as stopped; a launcher of another account
// still starts.
func TestCreditsHoldTheAccountsLaunchers(t *testing.T) {
	h, cs := creditHarness(t, "l-octo000000a", "l-octo000000b")
	h.addLauncher("l-other00000c", "acme/app", launcher.RoleBuilder)
	h.addStart("s-0000000d01", "l-other00000c", launcher.RoleBuilder, 2*time.Hour, launcher.ResultSent)
	h.store.mu.Lock()
	h.store.starts[len(h.store.starts)-1].MCPLogin = "someone"
	h.store.mu.Unlock()
	cs.stop(interrupted.AccountHold{Account: "octo", Repo: "acme/app", Start: "s-0000000c00", Since: h.clock.Now()})
	before := len(h.store.made(0))
	h.run()
	if got := h.sentSince(before); got["l-octo000000a"]+got["l-octo000000b"] != 0 || got["l-other00000c"] != 1 {
		t.Fatalf("starts while octo is held: %v, want only l-other00000c", got)
	}
	if hold, ok := cs.Hold("octo"); !ok || hold.Freed() {
		t.Fatalf("hold: %+v, %v", hold, ok)
	}
	for _, l := range h.store.launchers {
		if l.Broken != "" {
			t.Fatalf("%s marked broken: %q", l.ID, l.Broken)
		}
	}
}

// #1474: a run of octo ran out of credits and left its task: another
// account's launcher takes it over at once, though a pull request is open and
// nothing merged since octo's builder started. With no launcher of another
// account the task waits for octo's credits, and a launcher that only
// reviews never takes it.
func TestAnotherAccountTakesOverStoppedWork(t *testing.T) {
	t.Parallel()
	for name, other := range map[string]launcher.Role{"another account builds": launcher.RoleBuilder, "another account only reviews": launcher.RoleReviewer, "no other account": ""} {
		h, cs := creditHarness(t, "l-octo000000a")
		if other != "" {
			h.addLauncher("l-other00000c", "acme/app", other)
			h.addStart("s-0000000d01", "l-other00000c", other, 5*time.Hour, launcher.ResultSent)
			h.store.mu.Lock()
			h.store.starts[len(h.store.starts)-1].MCPLogin = "someone"
			h.store.mu.Unlock()
		}
		h.facts.LastMerge = h.clock.Now().Add(-3 * time.Hour)
		h.facts.AgentPulls, h.facts.FreeTasks, h.facts.PaceTarget = 1, 1, 5
		h.facts.StoppedRuns = []string{"s-0000000c00"}
		cs.stop(interrupted.AccountHold{Account: "octo", Repo: "acme/app", Start: "s-0000000c00", Since: h.clock.Now()})
		before := len(h.store.made(0))
		h.run()
		want := map[string]int{}
		if other == launcher.RoleBuilder {
			want["l-other00000c"] = 1
		}
		if got := h.sentSince(before); !maps.Equal(got, want) {
			t.Errorf("%s: starts %v, want %v", name, got, want)
		}
	}
}

// #1468: with no reset time the hold tries one start 30 minutes after the
// stop, then every hour; each try is one start, marked so it never counts
// toward a stopped connection, and the platform's answer is kept. Once a
// run started after the stop calls in, the launchers follow, each at its
// own place in the next few minutes, never all at once (fake clock).
func TestCreditsTryThenFollow(t *testing.T) {
	ids := []string{"l-octo000000a", "l-octo000000b", "l-octo000000c"}
	h, cs := creditHarness(t, ids...)
	for _, id := range ids {
		// Sent, and its run never calls in: out of credits.
		h.kind.answer(id, launcher.Outcome{Result: launcher.ResultSent, Detail: "Claude Code answered 200: the task started."})
	}
	since := h.clock.Now()
	cs.stop(interrupted.AccountHold{Account: "octo", Repo: "acme/app", Since: since})
	before := len(h.store.made(0))
	runAt := func(at time.Duration) {
		t.Helper()
		h.clock.t = since.Add(at)
		h.run()
	}
	runAt(0)
	runAt(29 * time.Minute)
	if n := len(h.store.made(before)); n != 0 {
		t.Fatalf("%d starts before the first try", n)
	}
	runAt(30 * time.Minute)
	runAt(31 * time.Minute)
	runAt(89 * time.Minute)
	tries := h.store.made(before)
	if len(tries) != 1 || !strings.HasSuffix(tries[0].Reason, launcher.CreditsTryNote) || tries[0].Role != launcher.RoleBuilder {
		t.Fatalf("starts in the first 89 minutes: %+v, want one try", tries)
	}
	if hold, _ := cs.Hold("octo"); len(hold.Answers) != 1 || hold.Answers[0].Result != "sent" || hold.Answers[0].Start != tries[0].ID {
		t.Fatalf("answers kept: %+v", hold.Answers)
	}
	runAt(90 * time.Minute)
	if n := len(h.store.made(before)); n != 2 {
		t.Fatalf("%d starts an hour after the try, want 2", n)
	}
	// Three tries that never called in leave every launcher working.
	runAt(150 * time.Minute)
	runAt(150*time.Minute + launcher.CallInWindow)
	for _, l := range h.store.launchers {
		var mine []launcher.Start
		for _, st := range h.store.made(0) {
			if st.LauncherID == l.ID {
				mine = append(mine, st)
			}
		}
		if broken, _ := launcher.Broken(mine, h.clock.Now()); broken || l.Broken != "" {
			t.Fatalf("%s counts as stopped after its tries", l.ID)
		}
	}
	if n := len(h.store.made(before)); n != 3 {
		t.Fatalf("%d tries in 2.5 hours, want 3", n)
	}
	// The newest try's run calls in: the account is freed.
	h.store.mu.Lock()
	last := &h.store.starts[len(h.store.starts)-1]
	freed := last.At.Add(2 * time.Minute)
	last.Result, last.CalledIn, last.MCPLogin = launcher.ResultSent, freed, "octo"
	h.store.mu.Unlock()
	h.facts.FreeTasks, h.facts.PaceTarget = 20, 20
	first := map[string]time.Time{}
	mark := len(h.store.made(0))
	for at := freed; !at.After(freed.Add(2 * interrupted.FollowSpread)); at = at.Add(10 * time.Second) {
		h.clock.t = at
		h.run()
		for _, s := range h.store.made(mark) {
			if _, ok := first[s.LauncherID]; !ok {
				first[s.LauncherID] = s.At
			}
		}
		mark = len(h.store.made(0))
	}
	if hold, _ := cs.Hold("octo"); !hold.FreedAt.Equal(freed) {
		t.Fatalf("freed at %v, want %v", hold.FreedAt, freed)
	}
	at := map[time.Time]bool{}
	for _, id := range ids {
		got, ok := first[id]
		want := freed.Add(interrupted.FollowOffset(id))
		// Not before its place; the usual pace of new builders may put it
		// a little later.
		if !ok || got.Before(want) {
			t.Fatalf("%s started again at %v, want its place %v (freed %v; all %v)", id, got, want, freed, first)
		}
		at[got] = true
	}
	if len(at) < 2 {
		t.Fatal("the launchers all started again at once")
	}
}

// #1468: with a reset time the try comes at that time, not before; a reset
// more than a day away is tried once a day until then.
func TestCreditsTryAtTheReset(t *testing.T) {
	for _, c := range []struct {
		name    string
		resets  time.Duration
		firstAt time.Duration
	}{
		{"reset in 3 hours", 3 * time.Hour, 3 * time.Hour},
		{"reset in 3 days", 72 * time.Hour, 24 * time.Hour},
	} {
		h, cs := creditHarness(t, "l-octo000000a")
		h.kind.answer("l-octo000000a", launcher.Outcome{Result: launcher.ResultFailed, Detail: "Claude Code answered 402.\n" + testSecret})
		since := h.clock.Now()
		cs.stop(interrupted.AccountHold{Account: "octo", Repo: "acme/app", Since: since, ResetsAt: since.Add(c.resets)})
		before := len(h.store.made(0))
		for _, at := range []time.Duration{0, 30 * time.Minute, 90 * time.Minute, c.firstAt - time.Second} {
			h.clock.t = since.Add(at)
			h.run()
		}
		if n := len(h.store.made(before)); n != 0 {
			t.Fatalf("%s: %d starts before %v: %+v", c.name, n, c.firstAt, h.store.made(before))
		}
		h.clock.t = since.Add(c.firstAt)
		h.run()
		if n := len(h.store.made(before)); n != 1 {
			t.Fatalf("%s: %d starts at %v, want the try", c.name, n, c.firstAt)
		}
		// A refused try keeps the platform's answer, cleaned.
		if hold, _ := cs.Hold("octo"); len(hold.Answers) != 1 || hold.Answers[0].Result != "failed" || !strings.HasPrefix(hold.Answers[0].Detail, "Claude Code answered 402.") || strings.Contains(hold.Answers[0].Detail, "\n") {
			t.Fatalf("%s: answers kept: %+v", c.name, hold.Answers)
		}
		if c.resets > interrupted.TryDaily {
			h.clock.t = since.Add(c.firstAt + 23*time.Hour)
			h.run()
			h.clock.t = since.Add(c.firstAt + 24*time.Hour)
			h.run()
			if n := len(h.store.made(before)); n != 2 {
				t.Fatalf("%s: %d starts a day after the first try, want 2", c.name, n)
			}
		}
	}
}

// #1468: nothing gets looser: a pause, Watch only, the starts a day and the
// pace still hold the try, and none of them uses it up: a try is taken only
// by the start it makes.
func TestCreditsTryKeepsTheLimits(t *testing.T) {
	for _, c := range []struct {
		name  string
		set   func(h *harness)
		taken bool // whether the try is used up
	}{
		{"paused", func(h *harness) {
			h.runner.Hold = func(string) (string, HoldCode) { return "paused by an admin", HoldPaused }
		}, false},
		{"watch only", func(h *harness) {
			h.runner.Hold = func(string) (string, HoldCode) { return "Watch only", HoldWatchOnly }
		}, false},
		{"no starts left today", func(h *harness) { h.facts.DailyStarts = 1 }, false},
		{"pace reached", func(h *harness) { h.facts.FreeTasks, h.facts.PaceTarget = 0, 0; h.facts.FreeTask = false }, false},
	} {
		h, cs := creditHarness(t, "l-octo000000a")
		since := h.clock.Now()
		cs.stop(interrupted.AccountHold{Account: "octo", Repo: "acme/app", Since: since})
		h.run() // keeps the stop
		c.set(h)
		before := len(h.store.made(0))
		h.clock.t = since.Add(interrupted.FirstTry)
		h.run()
		if n := len(h.store.made(before)); n != 0 {
			t.Fatalf("%s: %d starts", c.name, n)
		}
		if hold, _ := cs.Hold("octo"); hold.TriedAt.IsZero() == c.taken {
			t.Fatalf("%s: try taken %v, want %v", c.name, !hold.TriedAt.IsZero(), c.taken)
		}
	}
}

// #1468: a try is used up only by the start it makes. At the reset, a run
// with no builder work leaves the try due; the next run with work makes it
// (fake clock).
func TestCreditsTryWaitsForWork(t *testing.T) {
	t.Parallel()
	h, cs := creditHarness(t, "l-octo000000a")
	since := h.clock.Now()
	resets := since.Add(3 * time.Hour)
	cs.stop(interrupted.AccountHold{Account: "octo", Repo: "acme/app", Since: since, ResetsAt: resets})
	h.run()
	work := h.facts
	h.facts = RepoFacts{LastMerge: h.clock.Now()}
	before := len(h.store.made(0))
	h.clock.t = resets
	h.run()
	if n := len(h.store.made(before)); n != 0 {
		t.Fatalf("%d starts with no builder work", n)
	}
	if hold, _ := cs.Hold("octo"); !hold.TriedAt.IsZero() || !hold.TryDue(h.clock.Now()) {
		t.Fatalf("the try was used up with no start: %+v", hold)
	}
	h.facts = work
	h.clock.t = resets.Add(10 * time.Minute)
	h.run()
	tries := h.store.made(before)
	if len(tries) != 1 || !strings.HasSuffix(tries[0].Reason, launcher.CreditsTryNote) {
		t.Fatalf("starts once there is work: %+v, want the try", tries)
	}
	if hold, _ := cs.Hold("octo"); !hold.TriedAt.Equal(h.clock.Now()) {
		t.Fatalf("tried at %v, want %v", hold.TriedAt, h.clock.Now())
	}
}

// #1468: a hold made by a repository with no launcher that can start a
// builder doesn't wait for good: after the head start another repository
// whose launchers sign in as the account takes the try, and the hold is
// freed when that run calls in.
func TestCreditsTryFromAnotherRepository(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	cs := &creditStore{}
	h.runner.Credits = cs
	h.addLauncher("l-octo000000a", "acme/app", launcher.RoleReviewer)
	h.addLauncher("l-octo000000b", "acme/web", launcher.RoleBuilder)
	h.addStart("s-0000000c01", "l-octo000000b", launcher.RoleBuilder, time.Hour, launcher.ResultSent)
	h.store.mu.Lock()
	h.store.starts[len(h.store.starts)-1].Repo = "acme/web"
	h.store.starts[len(h.store.starts)-1].MCPLogin = "octo"
	h.store.mu.Unlock()
	h.freeTask()
	since := h.clock.Now()
	cs.stop(interrupted.AccountHold{Account: "octo", Repo: "acme/app", Since: since})
	runs := func(at time.Duration) {
		t.Helper()
		h.clock.t = since.Add(at)
		for _, repo := range []string{"acme/app", "acme/web"} {
			if err := h.runner.Run(context.Background(), repo); err != nil {
				t.Fatal(err)
			}
		}
	}
	before := len(h.store.made(0))
	runs(0)
	hold, _ := cs.Hold("octo")
	other := hold.TryAt("acme/web")
	if want := since.Add(interrupted.FirstTry + interrupted.TryHeadStart); other.Before(want) || hold.TryAt("acme/app") != since.Add(interrupted.FirstTry) {
		t.Fatalf("try at %v for acme/web, %v for acme/app", other, hold.TryAt("acme/app"))
	}
	runs(interrupted.FirstTry)
	runs(other.Sub(since) - time.Second)
	if n := len(h.store.made(before)); n != 0 {
		t.Fatalf("%d starts before acme/web's head start passed", n)
	}
	runs(other.Sub(since))
	tries := h.store.made(before)
	if len(tries) != 1 || tries[0].LauncherID != "l-octo000000b" || tries[0].Repo != "acme/web" || !strings.HasSuffix(tries[0].Reason, launcher.CreditsTryNote) {
		t.Fatalf("starts: %+v, want acme/web's try", tries)
	}
	h.store.mu.Lock()
	last := &h.store.starts[len(h.store.starts)-1]
	freed := last.At.Add(time.Minute)
	last.Result, last.CalledIn, last.MCPLogin = launcher.ResultSent, freed, "octo"
	h.store.mu.Unlock()
	runs(other.Sub(since) + 2*time.Minute)
	if hold, _ := cs.Hold("octo"); !hold.FreedAt.Equal(freed) {
		t.Fatalf("freed at %v, want %v", hold.FreedAt, freed)
	}
}
