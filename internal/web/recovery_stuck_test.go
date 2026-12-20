package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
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
		s.recoveryNote(context.Background(), repo, f, nil, nil, nil, items)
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

// Every kind the Stuck panel shows reads in the case's fixed words, never
// as its bare token.
func TestRecoveryStuckKindsHaveWords(t *testing.T) {
	t.Parallel()
	kinds := []string{stuck.ReviewWaiting, stuck.ReviewNotStarted, stuck.ChangesNotFixed, stuck.ChangesUnchecked,
		stuck.FailingNotFixed, stuck.ApprovedNotMerged, stuck.MergeFailed, stuck.StartBlocked, stuck.MergeConflict,
		stuck.ClaimQuiet, stuck.NoAgent, stuck.WaitingDone, stuck.MainRed, stuck.NoMerges, stuck.Held,
		stuck.CINotStarted, stuck.CIStopped, stuck.FlakyTest, stuck.ReviewNotCounted, stuck.NoChanges,
		stuck.NeedsAnswer, stuck.QuestionSettled, stuck.PathsUnread, stuck.WaitingNotTask, stuck.SendBackRounds,
		stuck.TaskDoneElsewhere, stuck.IssueDoneElsewhere, stuck.AbandonedDraft, stuck.PullBlocksTasks,
		stuck.ChecksMissing, stuck.BehindMain, stuck.HandoffPending, stuck.CINotItsOwn, stuck.NoCI}
	for _, k := range kinds {
		if w := recovery.Words(k); strings.HasPrefix(w, "stuck") {
			t.Errorf("%s reads %q", k, w)
		}
	}
}
