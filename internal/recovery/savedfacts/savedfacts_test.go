package savedfacts

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/watchdog"
)

func fastStart(l string, at time.Time) launcher.Start {
	return launcher.Start{LauncherID: l, At: at, Ended: at.Add(30 * time.Second), Result: launcher.ResultSent}
}

func okStart(l string, at time.Time) launcher.Start {
	return launcher.Start{LauncherID: l, At: at, CalledIn: at.Add(time.Minute), Ended: at.Add(20 * time.Minute), Result: launcher.ResultSent}
}

func safeOffered(facts recovery.Facts, a recovery.Action, target string) bool {
	for _, c := range recovery.SafeActions(facts) {
		if c.Action == a && c.Target == target {
			return true
		}
	}
	return false
}

// The Stuck panel's items become recovery items with their kind, a
// numbered ref and since only: an item with no since-time, a second
// main_red (recovery has its own) and a ref that isn't a number are left
// as the case would read them, and no Why or Fix is kept.
func TestRecoveryStuckItemsAreFacts(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	since := now.Add(-time.Hour)
	facts := From(dispatch.RepoFacts{MainRed: true}, nil, now)
	AddStuck(&facts, []stuck.Item{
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
	green := From(dispatch.RepoFacts{}, nil, now)
	AddStuck(&green, []stuck.Item{{Kind: stuck.MainRed, Ref: "main", Since: since}})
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

// Targets come only from saved facts: tasks the dispatcher holds for
// rounds or a person, failing pull requests with no fixer whose self-heal
// was tried (with their head), and a fixer try left on each such head.
func TestRecoveryTargetsFromSavedFacts(t *testing.T) {
	t.Parallel()
	held := []dispatch.HeldReason{
		{Code: dispatch.HeldReviewRounds, Task: "T-3"},
		{Code: dispatch.HeldWaiting, Task: "T-4"},
		{Code: dispatch.HeldNeedsPerson, PR: 7},
	}
	findings := []watchdog.Finding{
		{Invariant: watchdog.FailingNoFixer, PR: 5, Head: "abc", NeedsYou: "x"},
		{Invariant: watchdog.FailingNoFixer, PR: 6, Head: "def"},
	}
	facts := recovery.Facts{}
	refs := Targets(&facts, Inputs{Held: held, Findings: findings}, nil)
	if len(facts.SetAside) != 1 || facts.SetAside[0] != "T-3" {
		t.Fatalf("set aside %v", facts.SetAside)
	}
	if len(facts.Behind) != 1 || facts.Behind[0] != "PR #5" || refs.Heads["PR #5"] != "abc" || facts.Conds["PR #5"] != "abc" {
		t.Fatalf("behind %v heads %v", facts.Behind, refs.Heads)
	}
	// With no starts saved, the head of PR #5 has a fixer try left.
	if !facts.FixerLeft["PR #5"] || facts.FixerLeft["PR #6"] {
		t.Fatalf("fixer left %v", facts.FixerLeft)
	}
}

func TestStartEnd(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		st   launcher.Start
		now  time.Time
		want recovery.End
	}{
		"failed":                     {launcher.Start{At: at, Result: launcher.ResultFailed}, at.Add(time.Minute), recovery.EndRefused},
		"limited":                    {launcher.Start{At: at, Result: launcher.ResultLimited}, at.Add(time.Minute), recovery.EndRefused},
		"no call-in at 9m":           {launcher.Start{At: at, Result: launcher.ResultSent}, at.Add(9 * time.Minute), recovery.EndRunning},
		"no call-in at 11m":          {launcher.Start{At: at, Result: launcher.ResultSent}, at.Add(11 * time.Minute), recovery.EndNoCallIn},
		"called in, running":         {launcher.Start{At: at, CalledIn: at.Add(time.Minute), Result: launcher.ResultSent}, at.Add(time.Hour), recovery.EndRunning},
		"ended in 90s":               {launcher.Start{At: at, Ended: at.Add(90 * time.Second), Result: launcher.ResultSent}, at.Add(time.Hour), recovery.EndFast},
		"quick, called in, no claim": {launcher.Start{At: at, CalledIn: at.Add(time.Second), Ended: at.Add(90 * time.Second), Result: launcher.ResultSent}, at.Add(time.Hour), recovery.EndDone},
		"quick, claim granted":       {launcher.Start{At: at, CalledIn: at.Add(time.Second), ClaimGranted: true, Ended: at.Add(90 * time.Second), Result: launcher.ResultSent}, at.Add(time.Hour), recovery.EndFast},
		"quick, worker's start":      {launcher.Start{At: at, CalledIn: at.Add(time.Second), Offer: launcher.OfferState("answered"), Ended: at.Add(90 * time.Second), Result: launcher.ResultSent}, at.Add(time.Hour), recovery.EndFast},
		"ended in 10m, no call-in":   {launcher.Start{At: at, Ended: at.Add(10 * time.Minute), Result: launcher.ResultSent}, at.Add(time.Hour), recovery.EndNoCallIn},
		"ended in 10m":               {launcher.Start{At: at, CalledIn: at.Add(time.Minute), Ended: at.Add(10 * time.Minute), Result: launcher.ResultSent}, at.Add(time.Hour), recovery.EndDone},
	} {
		if got := startEnd(tc.st, tc.now); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestRecoveryConnectionsFromStarts(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	at := now.Add(-time.Hour)
	ls := []launcher.Launcher{{ID: "b-2", Kind: "webhook", Paused: true}, {ID: "a-1", Kind: "Web Hook!"}, {ID: "c-3", Kind: "webhook"}}
	starts := []launcher.Start{
		fastStart("a-1", at), fastStart("a-1", at.Add(-time.Minute)), fastStart("a-1", at.Add(-2*time.Minute)),
		fastStart("b-2", at), fastStart("b-2", at.Add(-time.Minute)), fastStart("b-2", at.Add(-2*time.Minute)),
		fastStart("c-3", at), fastStart("c-3", at.Add(-time.Minute)), okStart("c-3", at.Add(-2*time.Minute)),
	}
	facts := recovery.Facts{Now: now}
	refs := Targets(&facts, Inputs{Starts: starts, Launchers: ls, Now: now}, nil)
	if refs.Conns["connection 1"] != "a-1" || refs.Conns["connection 2"] != "b-2" || refs.Conns["connection 3"] != "c-3" {
		t.Fatalf("conns %v", refs.Conns)
	}
	if facts.Connections[0].Kind != "" || facts.Connections[1].Kind != "webhook" || !facts.Connections[1].Paused {
		t.Fatalf("connections %+v", facts.Connections)
	}
	if !safeOffered(facts, recovery.PauseConnection, "connection 1") {
		t.Fatal("three fast ends: not offered")
	}
	if safeOffered(facts, recovery.PauseConnection, "connection 2") {
		t.Fatal("paused: offered")
	}
	if safeOffered(facts, recovery.PauseConnection, "connection 3") {
		t.Fatal("a normal run among the last three: offered")
	}
}

func TestRecoveryRunAgainTargets(t *testing.T) {
	t.Parallel()
	facts := recovery.Facts{}
	pulls := []Pull{{PR: 3, Head: "h3"}, {PR: 4, Head: "h4"}}
	refs := Targets(&facts, Inputs{Pulls: pulls}, func(pr int) bool { return pr == 4 })
	if len(facts.RunAgainOn) != 1 || facts.RunAgainOn[0] != "PR #4" || facts.Conds["PR #4"] != "h4" || refs.Heads["PR #4"] != "h4" {
		t.Fatalf("run again %v conds %v", facts.RunAgainOn, facts.Conds)
	}
	if !safeOffered(facts, recovery.RunAgain, "PR #4") || safeOffered(facts, recovery.RunAgain, "PR #3") {
		t.Fatal("offered wrongly")
	}
}

func TestRecoveryFixerLeftCountsClaimedTries(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	findings := []watchdog.Finding{{Invariant: watchdog.FailingNoFixer, PR: 5, Head: "abc", NeedsYou: "x"}}
	try := func(granted bool) launcher.Start {
		return launcher.Start{Role: launcher.RoleBuilder, Rule: string(dispatch.RuleCIFailing), PR: 5, Head: "abc", ClaimGranted: granted}
	}
	for name, tc := range map[string]struct {
		starts []launcher.Start
		want   bool
	}{
		"3 claimed":                    {[]launcher.Start{try(true), try(true), try(true)}, true},
		"4 claimed":                    {[]launcher.Start{try(true), try(true), try(true), try(true)}, false},
		"unclaimed starts don't count": {[]launcher.Start{try(true), try(true), try(true), try(false), try(false)}, true},
	} {
		facts := From(dispatch.RepoFacts{}, findings, now)
		Targets(&facts, Inputs{Findings: findings, Starts: tc.starts, Now: now}, nil)
		if got := safeOffered(facts, recovery.StartFixer, "PR #5"); got != tc.want {
			t.Errorf("%s: offered %v, want %v", name, got, tc.want)
		}
	}
}

// recovery.AlreadyTried lists only what was tried, read from facts.Tried.
func TestRecoveryAlreadyTriedListsOnlyTried(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	stuckPR := func(pr int) watchdog.Finding {
		return watchdog.Finding{Invariant: watchdog.ApprovedNotMerged, PR: pr, Since: now.Add(-time.Hour), NeedsYou: "x"}
	}
	findings := []watchdog.Finding{stuckPR(4), stuckPR(6)}
	facts := From(dispatch.RepoFacts{}, findings, now)
	if got := recovery.AlreadyTried(facts); len(got) != 0 {
		t.Fatalf("nothing tried yet: %v", got)
	}
	facts.Tried = map[string]bool{facts.Key(recovery.Candidate{Action: recovery.RecheckMerge, Target: "PR #4", For: "PR #4"}): true}
	if got := recovery.AlreadyTried(facts); len(got) != 1 || got[0].String() != "recheck_merge PR #4" {
		t.Fatalf("already tried: %v", got)
	}
}

// A connection's try follows its launcher, not its number: a launcher added
// ahead of it renumbers it, and the resumed one isn't paused again.
func TestRecoveryConnectionTryFollowsTheLauncher(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	at := now.Add(-time.Hour)
	starts := func(ids ...string) []launcher.Start {
		var out []launcher.Start
		for _, id := range ids {
			out = append(out, fastStart(id, at), fastStart(id, at.Add(-time.Minute)), fastStart(id, at.Add(-2*time.Minute)))
		}
		return out
	}
	before := recovery.Facts{Now: now}
	Targets(&before, Inputs{Starts: starts("b-2"), Launchers: []launcher.Launcher{{ID: "b-2", Kind: "webhook"}}, Now: now}, nil)
	paused := recovery.Candidate{Action: recovery.PauseConnection, Target: "connection 1"}
	if !safeOffered(before, recovery.PauseConnection, "connection 1") {
		t.Fatal("not offered at first")
	}
	tried := map[string]bool{before.Key(paused): true} // b-2 was paused, then resumed by a person

	after := recovery.Facts{Now: now, Tried: tried}
	ls := []launcher.Launcher{{ID: "a-1", Kind: "webhook"}, {ID: "b-2", Kind: "webhook"}}
	Targets(&after, Inputs{Starts: starts("a-1", "b-2"), Launchers: ls, Now: now}, nil)
	if safeOffered(after, recovery.PauseConnection, "connection 2") {
		t.Fatal("the resumed launcher (now connection 2) is offered again")
	}
	if !safeOffered(after, recovery.PauseConnection, "connection 1") {
		t.Fatal("the other launcher (now connection 1) was refused by the old try")
	}
}

func TestRecoveryQuickEmptyRunsDontOfferPause(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	at := now.Add(-time.Hour)
	empty := func(id string, when time.Time) launcher.Start {
		return launcher.Start{LauncherID: id, At: when, CalledIn: when.Add(time.Second), Ended: when.Add(time.Minute), Result: launcher.ResultSent}
	}
	ls := []launcher.Launcher{{ID: "a-1", Kind: "webhook"}, {ID: "b-2", Kind: "webhook"}}
	starts := []launcher.Start{
		empty("a-1", at), empty("a-1", at.Add(-time.Minute)), empty("a-1", at.Add(-2*time.Minute)),
		fastStart("b-2", at), fastStart("b-2", at.Add(-time.Minute)), fastStart("b-2", at.Add(-2*time.Minute)),
	}
	facts := recovery.Facts{Now: now}
	Targets(&facts, Inputs{Starts: starts, Launchers: ls, Now: now}, nil)
	if safeOffered(facts, recovery.PauseConnection, "connection 1") {
		t.Fatal("quick runs that called in and found no task: pause offered")
	}
	if !safeOffered(facts, recovery.PauseConnection, "connection 2") {
		t.Fatal("quick runs that never called in: pause not offered")
	}
}
