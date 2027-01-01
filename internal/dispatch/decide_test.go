package dispatch

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) time.Time { return now.Add(-d) }

// base is a quiet repository: green main, both launchers working, budget left.
func base() Facts {
	return Facts{
		Now: now,
		RepoFacts: RepoFacts{
			Repo:       "acme/app",
			PaceTarget: 2,
			FreeTasks:  2, // as many as slots, so no "waiting for tasks" line (#5531)
			LastMerge:  ago(time.Hour),
		},
		StartFacts: StartFacts{
			Budget:      24,
			StartsToday: 3,
			Launchers:   map[Role]int{RoleBuilder: 1, RoleReviewer: 1},
		},
	}
}

type want struct {
	rules []Rule   // rules of the starts, in order
	held  []string // substrings expected in Held (in any entry)
	none  bool     // Held must be empty
	// notHeld are substrings no Held entry may contain.
	notHeld []string
}

type decideCase struct {
	name string
	edit func(*Facts)
	want want
}

// runDecideCases runs each case: the edit changes the base facts, then the
// starts and holds Decide gives must match the case's want.
func runDecideCases(t *testing.T, tests []decideCase) {
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := base()
			tc.edit(&f)
			got := Decide(f)
			if len(f.Down[RoleReviewer]) > 0 {
				for _, h := range got.Held {
					if h.Code != HoldNoLauncher {
						t.Errorf("held %+v: code is %q, want %q", h, h.Code, HoldNoLauncher)
					}
				}
			}

			var rules []Rule
			for _, s := range got.Starts {
				rules = append(rules, s.Rule)
			}
			if !equalRules(rules, tc.want.rules) {
				t.Errorf("starts = %v, want %v (held %+v)", rules, tc.want.rules, got.Held)
			}
			all := holdText(got.Held)
			for _, h := range tc.want.held {
				if !strings.Contains(all, h) {
					t.Errorf("held = %+v, want it to contain %q", got.Held, h)
				}
			}
			for _, h := range tc.want.notHeld {
				if strings.Contains(all, h) {
					t.Errorf("held = %+v, want it not to contain %q", got.Held, h)
				}
			}
			if tc.want.none && len(got.Held) > 0 {
				t.Errorf("held = %+v, want none", got.Held)
			}
			checkStarts(t, got)
		})
	}
}

// checkStarts checks what every start must carry.
func checkStarts(t *testing.T, d Decision) {
	t.Helper()
	for _, s := range d.Starts {
		if !strings.HasPrefix(s.Reason, "Mergepace started you: ") || !strings.HasSuffix(s.Reason, " "+hint) {
			t.Errorf("reason %q: want a plain hint ending with %q", s.Reason, hint)
		}
		if !strings.Contains(s.Reason, "acme/app") {
			t.Errorf("reason %q doesn't name the repository", s.Reason)
		}
		wantRole := RoleBuilder
		if s.Rule == RuleReview {
			wantRole = RoleReviewer
		}
		if s.Role != wantRole {
			t.Errorf("rule %s started a %s, want %s", s.Rule, s.Role, wantRole)
		}
	}
}

func equalRules(a, b []Rule) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// holdText joins the sentences of holds.
func holdText(holds []Hold) string {
	var out []string
	for _, h := range holds {
		out = append(out, h.Why)
	}
	return strings.Join(out, "\n")
}

// #4089: a builder from an earlier run still waiting for its task counts
// only against free tasks of the tier saved with its start; one saved
// without a tier counts against every tier (the strict side).
func TestDecideNewWorkPromisedByTier(t *testing.T) {
	t.Parallel()
	free := func(f *Facts, tier Tier) {
		f.FreeTask, f.FreeTasks = true, 2
		f.FreeTiers = map[Tier]int{TierLight: 1, TierStrong: 1}
		f.FreeTaskTier = TierStrong
		f.LauncherTiers = map[Role]map[Tier]int{RoleBuilder: {TierLight: 1, TierStrong: 1}}
		f.PaceTarget = 5
		f.LastMerge = ago(30 * time.Second)
		f.Starts = []Start{{ID: "s-00000000b1", Role: RoleBuilder, Rule: RuleNewWork, At: ago(2 * time.Minute), Tier: tier}}
	}
	runDecideCases(t, []decideCase{
		{
			name: "a light builder on its way doesn't hold off a builder for a free strong task",
			edit: func(f *Facts) { free(f, TierLight) },
			want: want{rules: []Rule{RuleNewWork}},
		},
		{
			name: "a strong builder on its way holds off another for the one free strong task",
			edit: func(f *Facts) { free(f, TierStrong) },
			want: want{held: []string{"A builder already started for the free tasks hasn't taken one yet"}},
		},
		{
			name: "a builder saved without a tier still holds off every tier",
			edit: func(f *Facts) { free(f, "") },
			want: want{held: []string{"A builder already started for the free tasks hasn't taken one yet"}},
		},
	})
}

func TestStartTier(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]Tier{"": "", "light": TierLight, "standard": TierStandard, "strong": TierStrong, "other": TierStandard} {
		if got := StartTier(in); got != want {
			t.Errorf("StartTier(%q) = %q, want %q", in, got, want)
		}
	}
}

// #4203: both holds waitsForFiles makes carry a code, so Stuck gives them a
// fix, and the codes are in HoldCodes.
func TestWaitsForFilesHoldCodes(t *testing.T) {
	t.Parallel()
	d := &decider{f: Facts{RepoFacts: RepoFacts{FilesHeld: map[int]string{9: "PR #20"}, FilesUnread: map[int]bool{11: true}}}, filesHeld: map[int]bool{}}
	if !d.waitsForFiles(9) || !d.waitsForFiles(11) || d.waitsForFiles(12) {
		t.Fatal("waitsForFiles: wrong answers")
	}
	got := d.out.Held
	if len(got) != 2 || got[0].Reason != HeldFilesHeld || got[0].PR != 9 || got[0].Why != FilesHeldWhy("PR #20", 9) ||
		got[1].Reason != HeldFilesUnread || got[1].PR != 11 || got[1].Why != FilesUnreadWhy(11) {
		t.Fatalf("holds: %+v", got)
	}
	for _, c := range []HoldCode{HeldFilesHeld, HeldFilesUnread} {
		if !slices.Contains(HoldCodes, c) {
			t.Errorf("%s missing from HoldCodes", c)
		}
	}
}

// #316: a task whose pull requests got "Most review rounds" requests for
// changes is set aside: the requested-changes rule starts no builder for it
// (review_rounds hold naming the task); below the limit, or with rounds not
// kept, a builder starts as before; rounds that can't be read start none.
func TestDecideReviewRoundsSetAside(t *testing.T) {
	t.Parallel()
	facts := func(c func(*ChangeRequest)) Facts {
		f := base()
		cr := ChangeRequest{PR: 9, ReviewID: "r3", ReviewAt: ago(10 * time.Minute), Task: "#3", Writer: true, Rounds: 3, MaxRounds: 3}
		c(&cr)
		f.ChangesRequested = []ChangeRequest{cr}
		return f
	}
	d := Decide(facts(func(*ChangeRequest) {}))
	if len(d.Starts) != 0 || !heldReason(d, HeldReviewRounds, 9) {
		t.Fatalf("3 of 3 rounds: starts %+v held %+v", d.Starts, d.Held)
	}
	for _, h := range d.Held {
		if h.Reason == HeldReviewRounds && (h.Task != "#3" || h.Why != ReviewRoundsWhy("#3", 3, 9)) {
			t.Fatalf("hold %+v", h)
		}
	}
	for name, c := range map[string]func(*ChangeRequest){
		"2 of 3":          func(c *ChangeRequest) { c.Rounds = 2 },
		"rounds not kept": func(c *ChangeRequest) { c.MaxRounds = 0 },
	} {
		if d := Decide(facts(c)); len(d.Starts) != 1 || d.Starts[0].Rule != RuleChanges {
			t.Fatalf("%s: starts %+v held %+v, want a builder", name, d.Starts, d.Held)
		}
	}
	d = Decide(facts(func(c *ChangeRequest) { c.Rounds, c.RoundsUnread = 0, true }))
	if len(d.Starts) != 0 || !heldReason(d, HeldFactsUnread, 9) {
		t.Fatalf("rounds unread: starts %+v held %+v", d.Starts, d.Held)
	}
}

// #4393: a fixer refused its claim because another agent's claim held a
// file its fix needed, or because its task was held for a person, never
// tried: it isn't counted toward ChangesTries, and no other fixer starts
// for that pull request while the reason stands (what can't be read counts
// as standing). The hold names the pull request and the reason; once the
// claim ends, or the task is allowed, the next run starts the fixer.
func TestDecideFixerRefusedForClaimOrPerson(t *testing.T) {
	t.Parallel()
	refused := func(id string, rule Rule, at time.Duration, claim string, person bool) Start {
		s := Start{ID: id, Role: RoleBuilder, Rule: rule, PR: 9, Task: "#3", At: ago(at), CalledIn: true, LastSeen: ago(at - time.Minute), Ended: true,
			HeldClaim: claim, HeldPerson: person}
		if claim != "" {
			s.HeldFile = "internal/store/repoids.go"
		}
		if rule == RuleChanges {
			s.ReviewID = "r1"
		} else {
			s.Head = "ccc"
		}
		return s
	}
	changes := func(starts ...Start) Facts {
		f := base()
		f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(90 * time.Minute), Task: "#3", Writer: true, AnsweredAt: ago(40 * time.Minute)}}
		f.Starts = starts
		return f
	}
	ciFailing := func(starts ...Start) Facts {
		f := base()
		f.CIFailing = []CIFailure{{PR: 9, Head: "ccc", Task: "#3"}}
		f.Starts = starts
		return f
	}
	fixers := func(d Decision) int {
		n := 0
		for _, s := range d.Starts {
			if s.Role == RoleBuilder && s.PR == 9 {
				n++
			}
		}
		return n
	}
	hold := func(d Decision, why string) *Hold {
		for i, h := range d.Held {
			if h.Why == why {
				return &d.Held[i]
			}
		}
		return nil
	}
	claimWhy := ClaimHoldsWhy("#46", "internal/store/repoids.go", 9)
	personWhy := PersonHoldsWhy("#3", 9)
	if !strings.HasPrefix(claimWhy, "Waiting for the agent on #46: it holds files #9") {
		t.Fatalf("claim hold %q doesn't read as FilesHeldWhy, so Stuck can't name the claim", claimWhy)
	}
	if !strings.Contains(personWhy, "#9") || !strings.Contains(personWhy, "a person has to allow #3 on Today") {
		t.Fatalf("person hold %q doesn't name the pull request and the reason", personWhy)
	}

	for _, rule := range []Rule{RuleChanges, RuleCIFailing} {
		facts := changes
		if rule == RuleCIFailing {
			facts = ciFailing
		}
		// Twice refused for the claim on #46, which is still live.
		f := facts(refused("s-00000000a1", rule, 60*time.Minute, "#46", false), refused("s-00000000a2", rule, 50*time.Minute, "#46", false))
		f.Claimed = map[string]bool{"#46": true}
		d := Decide(f)
		if h := hold(d, claimWhy); fixers(d) != 0 || h == nil || h.PR != 9 || (h.Code != HeldFilesHeld && h.Reason != HeldFilesHeld) {
			t.Errorf("%s, claim live: starts %+v, held %+v; want none and %q", rule, d.Starts, d.Held, claimWhy)
		}
		f.Claimed = nil
		if d = Decide(f); fixers(d) != 0 || hold(d, claimWhy) == nil {
			t.Errorf("%s, claims unread: starts %+v, held %+v; want none (fail closed)", rule, d.Starts, d.Held)
		}
		// The claim ended (another task's claim stays): the fixer starts,
		// and neither refusal counts as a try.
		f.Claimed = map[string]bool{"#47": true}
		if d = Decide(f); fixers(d) != 1 || hold(d, claimWhy) != nil {
			t.Errorf("%s, claim ended: starts %+v, held %+v; want one fixer", rule, d.Starts, d.Held)
		}

		// Refused because #3 is held for a person.
		f = facts(refused("s-00000000b1", rule, 60*time.Minute, "", true))
		f.ForPerson = map[string]bool{"#3": true}
		d = Decide(f)
		// Only a person ends it, so it isn't filed as waiting for something
		// that ends by itself: Stuck gives it its own fix.
		if h := hold(d, personWhy); fixers(d) != 0 || h == nil || h.PR != 9 || h.Task != "#3" || h.Reason != HeldNeedsPerson {
			t.Errorf("%s, held for a person: starts %+v, held %+v; want none and %q", rule, d.Starts, d.Held, personWhy)
		}
		f.ForPerson = nil
		if d = Decide(f); fixers(d) != 0 || hold(d, personWhy) == nil {
			t.Errorf("%s, unread: starts %+v, held %+v; want none (fail closed)", rule, d.Starts, d.Held)
		}
		f.ForPerson = map[string]bool{}
		if d = Decide(f); fixers(d) != 1 || hold(d, personWhy) != nil {
			t.Errorf("%s, allowed: starts %+v, held %+v; want one fixer", rule, d.Starts, d.Held)
		}
	}
}

// A red main stops merges, not work (#3939): the fixer starts first, then
// reviewers and builders by the usual rules (the fix-main pull request's
// review first), but no merger for another pull request, and no builder
// for new work beyond a pace target that doesn't grow (PaceTarget, from
// pace.Next, stays at the agents working while main is red).
func TestDecideMainRedKeepsWorkGoing(t *testing.T) {
	t.Parallel()
	f := base()
	f.MainRed = true
	f.FreeTask, f.FreeTasks = true, 3
	f.ActiveAgents, f.PaceTarget = 0, 2
	f.WaitingReview = []PRHead{{PR: 7, Head: "aaa", WaitingSince: ago(time.Hour)}}
	f.ReadyToMerge = []PRHead{{PR: 8, Head: "bbb"}}
	f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
	f.Conflicts = []Conflict{{PR: 11, Head: "ddd", Task: "#5"}}
	got := Decide(f)
	var rules []Rule
	for _, s := range got.Starts {
		rules = append(rules, s.Rule)
	}
	want := []Rule{RuleFixMain, RuleReview, RuleChanges, RuleConflict}
	if !equalRules(rules, want) {
		t.Fatalf("starts = %v, want %v (held %+v)", rules, want, got.Held)
	}
	if !strings.Contains(holdText(got.Held), "Main is broken: merges wait for the fix. Agents keep working.") {
		t.Errorf("held %+v, want the main_broken hold saying merges wait", got.Held)
	}

	// The fix-main task is held: no fixer; with agents below the target,
	// new work still starts by the usual rules, and the fix-main pull
	// request's review goes before an older one's.
	f = base()
	f.MainRed, f.FixMainHeld = true, true
	f.FreeTask, f.FreeTasks = true, 3
	f.ActiveAgents, f.PaceTarget = 1, 2
	f.WaitingReview = []PRHead{{PR: 7, Head: "aaa", WaitingSince: ago(time.Hour)}, {PR: 12, Head: "fff", FixMain: true, WaitingSince: ago(time.Minute)}}
	got = Decide(f)
	if len(got.Starts) != 2 || got.Starts[0].Rule != RuleReview || got.Starts[0].PR != 12 || got.Starts[1].Rule != RuleNewWork {
		t.Fatalf("starts = %+v, want #12's review, then a builder for new work", got.Starts)
	}

	// The target doesn't grow while main is red: at it, no new builder.
	f.ActiveAgents, f.PaceTarget = 2, 2
	f.WaitingReview = nil
	if got = Decide(f); len(got.Starts) != 0 {
		t.Fatalf("starts = %+v at the pace target, want none", got.Starts)
	}
}

// A pull request that blocks more tasks gets its reviewer first, unless it
// already asks for changes (#4698).
func TestBlockingPullsFirst(t *testing.T) {
	t.Parallel()
	f := base()
	f.Launchers[RoleReviewer] = 2
	f.ReviewParallel = 2
	f.WaitingReview = []PRHead{
		{PR: 7, Head: "aaa", WaitingSince: ago(2 * time.Hour), Blocks: 1},
		{PR: 8, Head: "bbb", WaitingSince: ago(time.Hour), Blocks: 3},
	}
	got := Decide(f)
	if len(got.Starts) == 0 || got.Starts[0].Rule != RuleReview || got.Starts[0].PR != 8 {
		t.Fatalf("starts = %+v, want #8's review (blocks 3 tasks) first", got.Starts)
	}

	// One that already asks for changes keeps the older-first order (#3847).
	if r := (PRHead{Blocks: 3, ChangesAsked: true}).rank(); r != 0 {
		t.Fatalf("rank = %d for a pull request asking for changes, want 0", r)
	}
	// Two that share files keep older-first, even when the newer blocks more
	// (#3847).
	g := base()
	g.Launchers[RoleReviewer] = 2
	g.ReviewParallel = 2
	g.WaitingReview = []PRHead{
		{PR: 7, Head: "aaa", WaitingSince: ago(2 * time.Hour), Blocks: 1, SharesFiles: true},
		{PR: 8, Head: "bbb", WaitingSince: ago(time.Hour), Blocks: 3, SharesFiles: true},
	}
	if got := Decide(g); len(got.Starts) == 0 || got.Starts[0].PR != 7 {
		t.Fatalf("starts = %+v, want #7's review (older) first when the two share files", got.Starts)
	}
	if r := (PRHead{Blocks: 3}).rank(); r != 3 {
		t.Fatalf("rank = %d, want 3", r)
	}
}

func TestStartClaimRefused(t *testing.T) {
	t.Parallel()
	for name, s := range map[string]Start{
		"held by":     {HeldBy: 3},
		"held main":   {HeldMain: true},
		"held claim":  {HeldClaim: "a"},
		"held person": {HeldPerson: true},
	} {
		if !s.ClaimRefused() {
			t.Errorf("%s: ClaimRefused() = false, want true", name)
		}
	}
	if (Start{}).ClaimRefused() {
		t.Error("a plain start: ClaimRefused() = true, want false")
	}
}

// #5002: "Reviewers at once" counts the reviewers at work. Two run with a
// hand-out; two more called in, hold no hand-out and went quiet longer than
// IdleGrace. The next pull request gets a reviewer. A reviewer quiet for less
// than IdleGrace, or one with an open hand-out, still counts.
func TestDecideReviewParallelIdleReviewersCountOnlyForIdleGrace(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		seen     time.Duration
		handout  bool
		wantHold bool
	}{
		{"quiet past IdleGrace, no hand-out", IdleGrace + time.Minute, false, false},
		{"quiet within IdleGrace, no hand-out", IdleGrace - time.Minute, false, true},
		{"quiet past IdleGrace, open hand-out", IdleGrace + time.Minute, true, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := base()
			f.ReviewParallel = 4
			at := ago(CallInWindow - time.Minute)
			for i, pr := range []int{1, 2, 3, 4} {
				id := fmt.Sprintf("s-00000000b%d", i)
				head := fmt.Sprintf("head%d11222233", pr)
				seen := ago(time.Minute)
				holds := true
				if pr > 2 { // #3 and #4: the two under test
					seen = ago(c.seen)
					holds = c.handout
				}
				if holds {
					f.ReviewEvents = append(f.ReviewEvents, HandoutEvent("acme/app", Handout{PR: pr, Head: head, StartID: id, At: at}))
				}
				f.Starts = append(f.Starts, Start{ID: id, Role: RoleReviewer, Rule: RuleReview, PR: pr, Head: head, At: at, CalledIn: true, LastSeen: seen})
				f.WaitingReview = append(f.WaitingReview, PRHead{PR: pr, Head: head, WaitingSince: ago(time.Hour)})
			}
			f.WaitingReview = append(f.WaitingReview, PRHead{PR: 5, Head: "head5112222333", WaitingSince: ago(30 * time.Minute)})
			f.Handouts = LiveHandouts(f.ReviewEvents, now)
			d := Decide(f)
			held := false
			for _, h := range d.Held {
				if h.Code == HoldReviewParallel {
					held = true
				}
			}
			started := len(d.Starts) == 1 && d.Starts[0].Role == RoleReviewer && d.Starts[0].PR == 5
			if held != c.wantHold || started == c.wantHold {
				t.Fatalf("starts = %+v, held = %+v; want hold %v", d.Starts, d.Held, c.wantHold)
			}
		})
	}
}

// docs/design/launch/README.md, "A red main stops merges, not work"
// (#4738): a pull request's failure counts as main's only when every test
// failing on it also fails on main, by test name in any of main's jobs
// (pull requests and main may split CI into different jobs); anything not
// known counts as its own.
func TestFailsAsMain(t *testing.T) {
	t.Parallel()

	main := []FailedJob{{Name: "test", Tests: []string{"TestA", "TestB"}}, {Name: "lint", Tests: []string{"vet"}}}
	many := make([]string, FailedTestsCut)
	for i := range many {
		many[i] = fmt.Sprintf("Test%d", i)
	}
	for _, c := range []struct {
		name         string
		failed, main []FailedJob
		want         bool
	}{
		{"same tests", []FailedJob{{Name: "test", Tests: []string{"TestA"}}}, main, true},
		{"two jobs, all on main", []FailedJob{{Name: "test", Tests: []string{"TestB", "TestA"}}, {Name: "lint", Tests: []string{"vet"}}}, main, true},
		{"one test main doesn't fail", []FailedJob{{Name: "test", Tests: []string{"TestA", "TestC"}}}, main, false},
		{"same test in another job", []FailedJob{{Name: "race", Tests: []string{"TestA"}}}, main, true},
		{"one job on the pull request, parts on main", []FailedJob{{Name: "test (all)", Tests: []string{"TestA", "TestW"}}}, []FailedJob{{Name: "test (web-1)", Tests: []string{"TestA"}}, {Name: "test (web-2)", Tests: []string{"TestW"}}}, true},
		{"another of main's jobs without test names", []FailedJob{{Name: "test", Tests: []string{"TestA"}}}, []FailedJob{{Name: "test", Tests: []string{"TestA"}}, {Name: "build"}}, false},
		{"pull request's tests not read", []FailedJob{{Name: "test"}}, main, false},
		{"pull request's failures not read", nil, main, false},
		{"main's failures not read", []FailedJob{{Name: "test", Tests: []string{"TestA"}}}, nil, false},
		{"main's job without test names", []FailedJob{{Name: "test", Tests: []string{"TestA"}}}, []FailedJob{{Name: "test"}}, false},
		{"as many tests as the code host names: maybe more", []FailedJob{{Name: "test", Tests: many}}, []FailedJob{{Name: "test", Tests: append(slices.Clone(many), "TestZ")}}, false},
	} {
		if got := FailsAsMain(c.failed, c.main); got != c.want {
			t.Errorf("%s: FailsAsMain = %v, want %v", c.name, got, c.want)
		}
	}
}

// #4738: while main is red, a pull request whose failing tests all fail on
// main starts no failing-CI builder and waits for main to be fixed; one
// failing a test main doesn't, or whose failures can't be read, gets its
// builder as on a green main.
func TestDecideMainRedWaitsForMain(t *testing.T) {
	t.Parallel()

	mains := []FailedJob{{Name: "test", Tests: []string{"TestA"}}}
	run := func(failed []FailedJob, mainFailed []FailedJob, red bool) Decision {
		f := base()
		f.MainRed = red
		f.FixMainHeld = true // no fixer: only rule 6 can start
		f.MainFailed = mainFailed
		f.CIFailing = []CIFailure{{PR: 10, Head: "ccc", Task: "#4", Failed: failed}}
		return Decide(f)
	}
	waits := func(d Decision) []Hold {
		var out []Hold
		for _, h := range d.Held {
			if h.Reason == HeldWaitsForMain {
				out = append(out, h)
			}
		}
		return out
	}
	ciStarts := func(d Decision) int {
		n := 0
		for _, s := range d.Starts {
			if s.Rule == RuleCIFailing && s.PR == 10 {
				n++
			}
		}
		return n
	}

	d := run(mains, mains, true)
	if n := ciStarts(d); n != 0 {
		t.Fatalf("main's own failure: %d failing-CI builders started, want none: %+v", n, d.Starts)
	}
	if w := waits(d); len(w) != 1 || w[0].PR != 10 || w[0].Task != "#4" || w[0].Why != WaitsForMainWhy(10) || !strings.HasPrefix(w[0].Why, "Waits for main to be fixed") {
		t.Fatalf("held %+v, want one waits_for_main hold for #10", d.Held)
	}

	for _, c := range []struct {
		name               string
		failed, mainFailed []FailedJob
		red                bool
	}{
		{"a test main doesn't fail", []FailedJob{{Name: "test", Tests: []string{"TestA", "TestB"}}}, mains, true},
		{"the pull request's failing tests can't be read", []FailedJob{{Name: "test"}}, mains, true},
		{"the pull request's failures can't be read", nil, mains, true},
		{"main's failures can't be read", mains, nil, true},
		{"main is green", mains, mains, false},
	} {
		d := run(c.failed, c.mainFailed, c.red)
		if n := ciStarts(d); n != 1 {
			t.Errorf("%s: %d failing-CI builders started, want 1: %+v", c.name, n, d)
		}
		if w := waits(d); len(w) != 0 {
			t.Errorf("%s: held %+v, want no waits_for_main hold", c.name, w)
		}
	}

	// The fix-main pull request's failure is never main's: it gets its
	// builder (#740).
	f := base()
	f.MainRed, f.FixMainHeld, f.MainFailed = true, true, mains
	f.CIFailing = []CIFailure{{PR: 12, Head: "fff", Task: "fix-main-branch", FixMain: true, Failed: mains}}
	if d := Decide(f); len(d.Starts) != 1 || d.Starts[0].Rule != RuleCIFailing || d.Starts[0].PR != 12 || len(waits(d)) != 0 {
		t.Fatalf("fix-main pull request: starts %+v, held %+v, want its failing-CI builder", d.Starts, d.Held)
	}
}

// #5512: fixers count against "Most agents at once" like any builder, and
// the starts of one run are capped together: with room for 2, three pull
// requests that each need a fixer start 2, and the hold is said once.
func TestDecideMostAgentsCapsFixers(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		max     int
		working int
		starts  int
	}{
		{"room for 2", 2, 0, 2},
		{"one already working", 2, 1, 1},
		{"full", 2, 2, 0},
		{"the most not known", 0, 0, 3},
	} {
		f := base()
		f.MaxAgents, f.ActiveAgents = c.max, c.working
		f.PaceTarget = 5
		f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
		f.CIFailing = []CIFailure{{PR: 10, Head: "ccc", Task: "#4"}}
		f.Conflicts = []Conflict{{PR: 11, Head: "ddd", Task: "#5"}}
		d := Decide(f)
		if len(d.Starts) != c.starts {
			t.Errorf("%s: %d starts %v, want %d", c.name, len(d.Starts), d.Starts, c.starts)
		}
		held := 0
		for _, h := range d.Held {
			if h.Reason == HeldMostAgents {
				held++
			}
		}
		if (c.starts < 3) != (held == 1) || held > 1 {
			t.Errorf("%s: %d most-agents holds in %+v", c.name, held, d.Held)
		}
	}
}

// The "Agents are waiting for tasks" line (#5531): shown when free tasks
// are fewer than the builder slots free, and not otherwise.
func TestDecideAgentsWaitingForTasks(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Facts)
		want string // "" = no line
	}{
		{name: "fewer tasks than slots", edit: func(f *Facts) {}, want: "Agents are waiting for tasks: 1 ready, 3 agents free."},
		{name: "a working agent takes a slot", edit: func(f *Facts) { f.ActiveAgents = 1 }, want: "Agents are waiting for tasks: 1 ready, 2 agents free."},
		{name: "enough tasks", edit: func(f *Facts) { f.FreeTasks = 3 }},
		{name: "as many tasks as slots", edit: func(f *Facts) { f.ActiveAgents = 1; f.FreeTasks = 2 }},
		{name: "no pace target", edit: func(f *Facts) { f.PaceTarget = 0 }},
		{name: "no slot free", edit: func(f *Facts) { f.ActiveAgents = 3 }},
		{name: "paused", edit: func(f *Facts) { f.Paused = true }},
		{name: "budget used up", edit: func(f *Facts) { f.Budget = 5; f.StartsToday = 5 }},
		{name: "quiet hours", edit: func(f *Facts) { f.Usage.QuietUntil = f.Now.Add(time.Hour) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := plannerBase()
			f.Questions, f.PaceTarget, f.FreeTasks = nil, 3, 1
			tc.edit(&f)
			got := ""
			for _, h := range Decide(f).Held {
				if strings.HasPrefix(h.Why, "Agents are waiting for tasks") {
					if h.Reason != HeldWaiting {
						t.Errorf("code = %q, want %q", h.Reason, HeldWaiting)
					}
					got = strings.SplitAfter(h.Why, ".")[0]
				}
			}
			if got != tc.want {
				t.Errorf("line = %q, want %q", got, tc.want)
			}
		})
	}
}

// #5536: the fixer is started through the launcher that started the agent
// whose change broke main, while that launcher works; otherwise any builder
// launcher is used, as before.
func TestDecideFixerThroughTheLauncherOfTheAgentThatBrokeMain(t *testing.T) {
	t.Parallel()
	refs := []LauncherRef{{ID: "l-a", Tier: TierStandard}, {ID: "l-b", Tier: TierStrong}}
	for name, c := range map[string]struct {
		launcher, via string
		tier          Tier
	}{
		"its launcher works":        {"l-b", "l-b", TierStrong},
		"matched without case":      {"L-B", "l-b", TierStrong},
		"its launcher isn't usable": {"l-gone", "", ""},
		"no launcher known":         {"", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := base()
			f.MainRed = true
			f.FixMainLauncher = c.launcher
			f.BuilderLaunchers = refs
			got := Decide(f)
			if len(got.Starts) != 1 || got.Starts[0].Rule != RuleFixMain {
				t.Fatalf("starts %+v, want one fix_main start", got.Starts)
			}
			if s := got.Starts[0]; (c.via != "" && !strings.EqualFold(s.Launcher, c.via)) || (c.via == "" && s.Launcher != "") || (c.via != "" && s.LauncherTier != c.tier) {
				t.Errorf("launcher %q tier %q, want %q %q", s.Launcher, s.LauncherTier, c.via, c.tier)
			}
		})
	}
}
