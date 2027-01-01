package dispatch

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/pace"
)

// codes lists the held entries that have a code, as "code role pr task".
func codes(held []Hold) map[string]bool {
	out := map[string]bool{}
	for _, h := range held {
		if h.Code != "" {
			out[h.Key()] = true
		}
	}
	return out
}

func TestDecideHoldCodes(t *testing.T) {
	newWork := func(f *Facts) { f.FreeTask = true; f.PaceTarget = 3 }
	cases := []struct {
		name string
		set  func(f *Facts)
		want Hold
	}{
		{"paused", func(f *Facts) { f.Paused = true }, Hold{Code: HoldPaused}},
		{"watch only", func(f *Facts) { f.Paused, f.WatchOnly = true, true }, Hold{Code: HoldWatchOnly}},
		{"budget 0", func(f *Facts) { f.Budget = 0 }, Hold{Code: HoldBudget}},
		{"budget used up", func(f *Facts) { f.StartsToday = 24 }, Hold{Code: HoldBudget}},
		{"budget used up by this run", func(f *Facts) { newWork(f); f.StartsToday = 23; f.MainRed = true },
			Hold{Code: HoldMainBroken}},
		{"main broken", func(f *Facts) { f.MainRed = true }, Hold{Code: HoldMainBroken}},
		{"no launcher", func(f *Facts) { newWork(f); f.Launchers = map[Role]int{} },
			Hold{Code: HoldNoLauncher, Role: RoleBuilder}},
		{"no launcher for a review", func(f *Facts) {
			f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
			f.Launchers = map[Role]int{RoleBuilder: 1}
		}, Hold{Code: HoldNoLauncher, Role: RoleReviewer, PR: 7}},
		{"no launcher of the tier", func(f *Facts) {
			f.WaitingReview = []PRHead{{PR: 8, Head: "bbb", Strong: true}}
			f.LauncherTiers = map[Role]map[Tier]int{RoleReviewer: {TierStandard: 1}}
		}, Hold{Code: HoldNoLauncher, Role: RoleReviewer, PR: 8}},
		{"hourly limit", func(f *Facts) {
			newWork(f)
			f.Launchers = map[Role]int{}
			f.NearLimit = map[Role]int{RoleBuilder: 1}
		}, Hold{Code: HoldHourlyLimit, Role: RoleBuilder}},
	}
	for _, c := range cases {
		f := base()
		c.set(&f)
		got := Decide(f)
		if !codes(got.Held)[c.want.Key()] {
			t.Errorf("%s: held %+v, want a hold %q", c.name, got.Held, c.want.Key())
		}
	}
	// Task: a hold about a task names it.
	f := base()
	f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
	f.Launchers = map[Role]int{RoleReviewer: 1}
	got := Decide(f)
	if !codes(got.Held)[Hold{Code: HoldNoLauncher, Role: RoleBuilder, PR: 9, Task: "#3"}.Key()] {
		t.Errorf("held %+v, want a no_launcher hold naming #9 and #3", got.Held)
	}
	// Entries that aren't a start held back keep no code.
	f = base()
	f.WaitingReview = []PRHead{{PR: 7, Head: "aaa", TaskHeld: true}}
	got = Decide(f)
	if len(got.Held) == 0 || len(codes(got.Held)) != 0 {
		t.Errorf("held %+v, want entries without a code", got.Held)
	}
}

// startHeldEvents collects the runner's start_held events.
type startHeldEvents struct {
	mu  sync.Mutex
	got []events.Event
}

func (s *startHeldEvents) add(e events.Event) {
	if e.Kind != events.StartHeld {
		return
	}
	s.mu.Lock()
	s.got = append(s.got, e)
	s.mu.Unlock()
}

func (s *startHeldEvents) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.got)
}

func TestRunRecordsStartHeldOnce(t *testing.T) {
	h := newHarness(t)
	seen := &startHeldEvents{}
	h.runner.Events = &events.Log{OnAdd: seen.add}
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	for i := 0; i < DefaultBudget; i++ {
		h.addStart("s-"+string(rune('a'+i%26))+string(rune('a'+i/26))+"00000000", "l-builder00001", launcher.RoleBuilder, 2*time.Hour, launcher.ResultSent)
	}
	// The hold lasts over several decisions: one event.
	for i := 0; i < 3; i++ {
		h.freeTask()
		h.run()
		h.clock.Add(time.Minute)
	}
	if seen.count() != 1 {
		t.Fatalf("%d start_held events over 3 decisions, want 1: %+v", seen.count(), seen.got)
	}
	if e := seen.got[0]; e.Repo != "acme/app" || e.Detail != string(HoldBudget) {
		t.Fatalf("event = %+v, want repo acme/app and detail budget", e)
	}
	// The hold ends, then comes back: recorded again.
	h.freeTask()
	h.facts.DailyStarts = 60
	h.run()
	h.clock.Add(time.Minute)
	h.freeTask()
	h.facts.DailyStarts = 0
	h.run()
	if seen.count() != 2 {
		t.Fatalf("%d start_held events after the hold came back, want 2: %+v", seen.count(), seen.got)
	}
}

// The codes are fixed: start_held events record them and Stuck now picks
// its fix by them (#795), so a code never changes.
func TestHoldCodeValues(t *testing.T) {
	for code, want := range map[HoldCode]string{
		HoldBudget:          "budget",
		HoldHourlyLimit:     "hourly_limit",
		HoldPaused:          "paused",
		HoldWatchOnly:       "watch_only",
		HoldMainBroken:      "main_broken",
		HoldNoLauncher:      "no_launcher",
		HoldCINotStarted:    "ci_not_started",
		HoldCodeHostLimit:   "code_host_limit",
		HeldFixMainStalled:  "fix_main_stalled",
		HeldFixMainRefused:  "fix_main_refused",
		HeldOpenQuestion:    "open_question",
		HeldSilentFixer:     "silent_fixer",
		HeldChangesNotFixed: "changes_not_fixed",
		HeldChangesAnswered: "changes_answered",
		HeldApprovedNoLine:  "approved_without_line",
		HoldReviewParallel:  "review_parallel",
		HeldBudgetNear:      "budget_near",
	} {
		if string(code) != want {
			t.Errorf("code %q, want %q", code, want)
		}
	}
}

// Each reason Stuck now has a fix for carries its code, whatever its words.
func TestDecideHeldReasonCodes(t *testing.T) {
	newWork := func(f *Facts) { f.FreeTask = true; f.PaceTarget = 3 }
	cases := []struct {
		name      string
		set       func(f *Facts)
		code      HoldCode
		reason    bool // in Hold.Reason, not a start held back
		whyPrefix string
	}{
		{"budget used up", func(f *Facts) { f.StartsToday = 24 }, HoldBudget, false, "All 24 agent starts of the last 24 hours are used."},
		{"budget used up by this run", func(f *Facts) { newWork(f); f.StartsToday = 23; f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}} }, HoldBudget, false, "All 24 agent starts of the last 24 hours are used."},
		{"hourly limit", func(f *Facts) {
			newWork(f)
			f.Launchers = map[Role]int{}
			f.NearLimit = map[Role]int{RoleBuilder: 1}
		}, HoldHourlyLimit, false, "No builder can be started"},
		{"no launcher", func(f *Facts) { newWork(f); f.Launchers = map[Role]int{} }, HoldNoLauncher, false, "No builder can be started"},
		{"CI not started", func(f *Facts) { newWork(f); f.CIHold = "CI hasn't started." }, HoldCINotStarted, false, "CI hasn't started."},
		{"code host budget low", func(f *Facts) { newWork(f); f.CodeHostLow = f.Now.Add(time.Minute) }, HoldCodeHostLimit, false, "The code host is limiting Mergepace's requests until"},
		{"fix-main pull request stalled", func(f *Facts) {
			f.LastMerge = ago(4 * time.Hour) // the base hasn't moved since the tries
			f.MainRed = true
			f.FixMainHeld = true
			f.CIFailing = []CIFailure{{PR: 12, Head: "fff", Task: "fix-main-branch", FixMain: true}}
			f.Starts = []Start{
				{Role: RoleBuilder, Rule: RuleCIFailing, PR: 12, Head: "fff", At: ago(3 * time.Hour), CalledIn: true, ClaimGranted: true, LastSeen: ago(170 * time.Minute)},
				{Role: RoleBuilder, Rule: RuleCIFailing, PR: 12, Head: "fff", At: ago(time.Hour), CalledIn: true, ClaimGranted: true, LastSeen: ago(50 * time.Minute)},
			}
		}, HeldFixMainStalled, true, FixMainStalledPrefix + "12"},
		{"task waits for an answer", func(f *Facts) {
			f.QuestionLabel = "needs-answer"
			f.Asked = map[string]bool{"#3": true}
			f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
		}, HeldOpenQuestion, true, "Waiting for an answer on #3"},
		{"fixer never called in", func(f *Facts) {
			f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
			f.Starts = []Start{{Role: RoleBuilder, Rule: RuleChanges, PR: 9, ReviewID: "r1", Task: "#3", At: ago(3 * time.Hour)}}
		}, HeldSilentFixer, true, "The builder started for #9's requested changes never called Mergepace"},
		{"changes not fixed", func(f *Facts) {
			askChanges(f, changesBuilder("", 5*time.Hour, 4*time.Hour), changesBuilder("", 3*time.Hour, 2*time.Hour))
		}, HeldChangesNotFixed, true, "2 builders started for #9's requested changes stopped without pushing a fix"},
		{"builder answered the review", func(f *Facts) {
			answeredChanges(f, "r1", changesBuilder("s-00000000c1", 50*time.Minute, 31*time.Minute))
		}, HeldChangesAnswered, true, "#9's builder answered the review without pushing a change"},
		{"approved without the Approve line, reviewer ran", func(f *Facts) {
			f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(3 * time.Hour), Task: "#3", Writer: true, AnsweredAt: ago(150 * time.Minute)}}
			f.ReviewEvents = []events.Event{{Kind: events.Approved, PR: 9, Detail: "f6c720e", At: ago(2 * time.Hour)}}
			f.Starts = []Start{{ID: "s-00000000r2", Role: RoleReviewer, Rule: RuleReview, PR: 9, Head: "f6c720e", At: ago(time.Hour), CalledIn: true, LastSeen: ago(50 * time.Minute), Ended: true}}
		}, HeldApprovedNoLine, true, "The request for changes on #9 stays until a reviewer posts `Review on f6c720e: Approve`"},
	}
	for _, c := range cases {
		f := base()
		c.set(&f)
		var found bool
		for _, h := range Decide(f).Held {
			got := h.Code
			if c.reason {
				got = h.Reason
				if h.Reason != "" && h.Code != "" {
					t.Errorf("%s: %+v has both a code and a reason", c.name, h)
				}
			}
			if got == c.code && strings.HasPrefix(h.Why, c.whyPrefix) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: held %+v, want %q on a reason starting %q", c.name, Decide(f).Held, c.code, c.whyPrefix)
		}
	}
}

// A reason with a Hold.Reason code reaches Held with that code, and no
// start_held event records it: it isn't a start held back.
func TestHeldReasonCodeNotRecorded(t *testing.T) {
	seen := &startHeldEvents{}
	r := &Runner{Events: &events.Log{OnAdd: seen.add}}
	run := r.heldLog("acme/app")
	run.addHold(Hold{Why: FixMainStalledPrefix + "12, isn't moving.", Reason: HeldFixMainStalled, PR: 12})
	run.done(context.Background(), true)
	got := r.Held("acme/app")
	if len(got) != 1 || got[0].Code != HeldFixMainStalled {
		t.Fatalf("held %+v, want one fix_main_stalled reason", got)
	}
	if seen.count() != 0 {
		t.Fatalf("start_held events %+v, want none", seen.got)
	}
}

// savedHolds is a database's saved hold starts (store.DB.KeepHolds),
// shared by runners as server copies or a restart share the database.
type savedHolds struct {
	mu    sync.Mutex
	since map[string]time.Time // repo|why → start
	fail  error
}

func (s *savedHolds) keep(_ context.Context, repo string, reasons []string, now time.Time) (map[string]time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail != nil {
		return nil, s.fail
	}
	if s.since == nil {
		s.since = map[string]time.Time{}
	}
	cur := map[string]time.Time{}
	for _, why := range reasons {
		k := strings.ToLower(repo) + "|" + why
		at, ok := s.since[k]
		if !ok {
			at = now
		}
		cur[k] = at
	}
	for k := range s.since {
		if strings.HasPrefix(k, strings.ToLower(repo)+"|") {
			delete(s.since, k)
		}
	}
	out := map[string]time.Time{}
	for k, at := range cur {
		s.since[k] = at
		out[strings.SplitN(k, "|", 2)[1]] = at
	}
	return out, nil
}

// A hold counts from its first start after a restart and in another server
// copy, from the saved start (#1457): a new runner over the same database
// gives the same Since, so the limit notice's key stays the same. A save
// that fails keeps the copy's own start.
func TestHeldSinceSurvivesRestartAndCopies(t *testing.T) {
	saved := &savedHolds{}
	paused := func(string) (string, HoldCode) { return "Starting agents is paused for acme/app.", HoldPaused }
	copyAt := func(clk *clock) *harness {
		h := newHarness(t)
		h.clock = clk
		h.runner.Now = clk.Now
		h.runner.KeepHolds = saved.keep
		h.runner.Hold = paused
		h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
		return h
	}
	clk := &clock{t: start0}
	first := copyAt(clk)
	first.run()
	if held := first.runner.Held("acme/app"); len(held) != 1 || !held[0].Since.Equal(start0) {
		t.Fatalf("first run: %+v", held)
	}
	clk.Add(40 * time.Minute)
	for name, h := range map[string]*harness{"restart": copyAt(clk), "another copy": copyAt(clk)} {
		h.run()
		if held := h.runner.Held("acme/app"); len(held) != 1 || !held[0].Since.Equal(start0) {
			t.Fatalf("%s: held %+v, want since %v", name, held, start0)
		}
	}
	// The hold ended: the next one starts again.
	first.runner.Hold = nil
	first.run()
	clk.Add(time.Minute)
	restarted := copyAt(clk)
	restarted.run()
	if held := restarted.runner.Held("acme/app"); len(held) != 1 || !held[0].Since.Equal(clk.Now()) {
		t.Fatalf("after the hold ended: %+v", held)
	}
	// The database can't answer: the copy counts from its own memory.
	saved.fail = errors.New("connection refused")
	clk.Add(time.Minute)
	alone := copyAt(clk)
	alone.run()
	if held := alone.runner.Held("acme/app"); len(held) != 1 || !held[0].Since.Equal(clk.Now()) {
		t.Fatalf("save failed: %+v", held)
	}
}

// A copy whose runs keep losing the repository's lock to another copy shows
// no holds once its last run is older than heldStale; a run brings them back.
func TestHeldStaleWhenNotRunHere(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.runner.Hold = func(string) (string, HoldCode) { return "Starting agents is paused for acme/app.", HoldPaused }
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	h.run()
	if len(h.runner.Held("acme/app")) != 1 {
		t.Fatal("no hold after a run")
	}
	h.clock.Add(heldStale)
	if len(h.runner.Held("acme/app")) != 1 {
		t.Fatal("the hold went at exactly heldStale")
	}
	h.clock.Add(time.Second)
	if held := h.runner.Held("acme/app"); held != nil {
		t.Fatalf("a hold from a run %v old: %+v", heldStale+time.Second, held)
	}
	h.run()
	if len(h.runner.Held("acme/app")) != 1 {
		t.Fatal("no hold after a new run")
	}
}

// A repository with no holds costs no database statement after its first
// run, until a hold comes and once more when it ends.
func TestKeepHoldsSkippedWithoutHolds(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	calls := 0
	h.runner.KeepHolds = func(_ context.Context, _ string, reasons []string, now time.Time) (map[string]time.Time, error) {
		calls++
		out := map[string]time.Time{}
		for _, r := range reasons {
			out[r] = now
		}
		return out, nil
	}
	hold := true
	h.runner.Hold = func(string) (string, HoldCode) {
		if hold {
			return "Starting agents is paused for acme/app.", HoldPaused
		}
		return "", ""
	}
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	steps := []struct {
		hold  bool
		calls int
	}{{false, 1}, {false, 1}, {false, 1}, {true, 2}, {true, 3}, {false, 4}, {false, 4}}
	for i, st := range steps {
		hold = st.hold
		h.run()
		h.clock.Add(time.Minute)
		if calls != st.calls {
			t.Fatalf("run %d: %d database calls, want %d", i+1, calls, st.calls)
		}
	}
}

func TestPoolDownNamesEachLauncherInPlainWords(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 13, 11, 0, 0, 0, time.UTC)
	failed := now.Add(-48 * time.Minute)
	p := &pool{slots: []*slot{
		{l: launcher.Launcher{Role: launcher.RoleReviewer, Tier: "strong"}, failedAt: failed, failures: 4, limitedUntil: failed.Add(LimitWindow)},
		{l: launcher.Launcher{Role: launcher.RoleReviewer, Paused: true}},
		{l: launcher.Launcher{Role: launcher.RoleReviewer, Broken: "secret-token-in-an-error"}},
	}}
	got := strings.Join(p.down(now)[RoleReviewer], "; ")
	want := "Reviewer (strong) is failing since 10:12 UTC; Reviewer is paused; Reviewer is broken"
	if got != want {
		t.Fatalf("down:\n got %q\nwant %q", got, want)
	}
	if strings.Contains(got, "secret") {
		t.Fatal("a launcher's own text leaked into the hold")
	}
}

// #4245: the holds that used to carry no code now carry one, so Stuck gives
// each a fix; every code they use is in HoldCodes.
func TestHoldsWithoutCodeAreGone(t *testing.T) {
	t.Parallel()
	d := &decider{f: base()}
	d.holdReason(HeldAgentWorking, 0, "", "x")
	d.holdReason(HeldDailyLimit, 0, "", "x")
	d.holdReason(HeldWaiting, 0, "", "x")
	for _, h := range d.out.Held {
		if !slices.Contains(HoldCodes, h.Reason) {
			t.Errorf("%s missing from HoldCodes", h.Reason)
		}
	}
	// A main whose CI still runs holds the fixer with a code.
	f := base()
	f.MainRed, f.MainCIRunning = true, true
	got := Decide(f)
	ok := false
	for _, h := range got.Held {
		ok = ok || h.Reason == HeldWaiting
		if h.Code == "" && h.Reason == "" {
			t.Errorf("hold %q has no code", h.Why)
		}
	}
	if !ok {
		t.Errorf("held %+v, want a waiting hold", got.Held)
	}
}

// At or over the open pull request limit no builder starts for new work,
// even with the pace target above the agents working; a reviewer and a
// merger still start. One under the limit, the builder starts.
func TestDecideOpenLimitStopsNewWorkOnly(t *testing.T) {
	f := base()
	f.FreeTask, f.PaceTarget = true, 3
	f.OpenLimit = pace.OpenLimit{Limit: 4, PerHour: 2, Open: 30}
	f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
	f.ReadyToMerge = []PRHead{{PR: 8, Head: "bbb"}}
	got := Decide(f)
	rules := map[Rule]bool{}
	for _, s := range got.Starts {
		rules[s.Rule] = true
	}
	if rules[RuleNewWork] || !rules[RuleReview] || !rules[RuleMerge] {
		t.Fatalf("starts %+v, want the reviewer and merger but no builder for new work", got.Starts)
	}
	want := "Landing is the limit: 30 pull requests open, about 4 can merge in 2 hours. New work waits until fewer are open."
	found := false
	for _, h := range got.Held {
		found = found || h.Why == want && h.Reason == HeldMergeLimit && h.Role == RoleBuilder
	}
	if !found {
		t.Fatalf("held %+v, want %q", got.Held, want)
	}
	f = base()
	f.FreeTask, f.PaceTarget = true, 3
	f.OpenLimit = pace.OpenLimit{Limit: 4, PerHour: 2, Open: 3}
	started := false
	for _, s := range Decide(f).Starts {
		started = started || s.Rule == RuleNewWork
	}
	if !started {
		t.Fatal("no builder one under the limit")
	}
}
