package web

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/savedfacts"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// fakeOperatorFixes is operator.FixStore in memory: the last offers
// saved, the fixes asked (handed out once), and how each ended.
type fakeOperatorFixes struct {
	mu      sync.Mutex
	syncs   int
	offered []recovery.Candidate
	asked   []operator.Asked
	ended   map[int64]string
}

func (f *fakeOperatorFixes) SyncOperatorFixes(_ context.Context, _ string, now []recovery.Candidate, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.syncs++
	f.offered = now
	return nil
}

func (f *fakeOperatorFixes) TakeAsked(context.Context, string) ([]operator.Asked, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := f.asked
	f.asked = nil
	return a, nil
}

func (f *fakeOperatorFixes) EndOperatorFix(_ context.Context, id int64, state operator.FixState, result string, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ended == nil {
		f.ended = map[int64]string{}
	}
	f.ended[id] = string(state) + ": " + result
	return nil
}

func (f *fakeOperatorFixes) state() (int, []recovery.Candidate, map[int64]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.syncs, f.offered, f.ended
}

// The dispatcher's run offers the fixes that apply now, with recovery off
// too, and runs an asked one through recovery's own action, under the
// fix's try key: here a task set aside for a person, which this server
// can't hand out again (no database), so it ends refused with why.
// Settings that can't be read offer and run nothing.
func TestWatchdogRunOffersAndRunsOperatorFixes(t *testing.T) {
	t.Parallel()
	h, _ := watchdogHost(t, watchdogLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}}}, dispatchNow)
	h.app.Config.Recovery.Mode = string(recovery.ModeFix)
	h.app.Launch.Held = func(string) []dispatch.HeldReason {
		return []dispatch.HeldReason{{Task: "#7", Code: dispatch.HeldNeedsPerson}}
	}
	fixes := &fakeOperatorFixes{asked: []operator.Asked{{ID: 3, Fix: recovery.Candidate{Action: recovery.HandOutAgain, Target: "#7", For: "#7"}, AskedBy: "op", AskedWhy: "stuck all day"}}}
	acts := &fakeActionStore{}
	h.app.Recovery.Store = acts
	h.app.Recovery.Fixes = &operator.Fixes{Store: fixes}
	cfgErr := error(nil)
	var cmu sync.Mutex
	h.app.Router.ConfigFor = func(string) (config.Config, error) {
		cmu.Lock()
		defer cmu.Unlock()
		return config.Config{Recovery: config.Recovery{Mode: string(recovery.ModeOff)}}, cfgErr
	}

	var f dispatch.RepoFacts
	h.app.watchdogRun(context.Background(), "acme/app", &f, nil, route.Queue{}, nil)
	syncs, offered, ended := fixes.state()
	if syncs != 1 || len(offered) != 2 || offered[0].Action != recovery.HandOutAgain || offered[0].Target != "#7" {
		t.Fatalf("%d syncs, offered %v: want hand_out_again #7 (and ask_person)", syncs, offered)
	}
	if got := ended[3]; !strings.HasPrefix(got, "refused: tried to hand #7 out again: ") {
		t.Fatalf("the fix ended %q", got)
	}
	if !acts.tried[operator.TryKey(3)] || acts.today != 1 {
		t.Fatalf("tries %v, today %d: want the fix's own try, counted", acts.tried, acts.today)
	}

	// Settings that can't be read: nothing is offered and nothing runs.
	cmu.Lock()
	cfgErr = route.ErrSettingsUnavailable
	cmu.Unlock()
	fixes.mu.Lock()
	fixes.asked = []operator.Asked{{ID: 4, Fix: recovery.Candidate{Action: recovery.HandOutAgain, Target: "#7"}, AskedBy: "op", AskedWhy: "x"}}
	fixes.mu.Unlock()
	h.app.watchdogRun(context.Background(), "acme/app", &f, nil, route.Queue{}, nil)
	if syncs, _, ended := fixes.state(); syncs != 1 || ended[4] != "" {
		t.Fatalf("unreadable settings: %d syncs, ended %q", syncs, ended[4])
	}
}

// A fix that ran is in the repository's activity, by Mergepace's team, in
// plain words, with the operator's reason; the day's actions still stop
// it, and a fix whose target moved on runs nothing.
func TestOperatorFixRunsAndShowsInActivity(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	s, acts := actionServer(t, &now, nil)
	s.Events = &events.Log{}
	findings := []watchdog.Finding{{Invariant: watchdog.ApprovedNotMerged, PR: 4, Since: now.Add(-time.Hour), NeedsYou: "x"}}
	fixes := &fakeOperatorFixes{asked: []operator.Asked{
		{ID: 1, Fix: recovery.Candidate{Action: recovery.RecheckMerge, Target: "PR #4", For: "PR #4"}, AskedBy: "op", AskedWhy: "the merge waited all day"},
		{ID: 2, Fix: recovery.Candidate{Action: recovery.RecheckMerge, Target: "PR #4", For: "PR #4"}, AskedBy: "op", AskedWhy: "again"},
		{ID: 3, Fix: recovery.Candidate{Action: recovery.RecheckMerge, Target: "PR #5", For: "PR #5"}, AskedBy: "op", AskedWhy: "x"},
	}}
	in := operatorFixesIn{Fixes: &operator.Fixes{Store: fixes}, Now: s.Now, Log: slog.New(slog.DiscardHandler), Event: s.Events.Add,
		Config: func(string) (config.Config, error) { return config.Config{}, nil },
		Facts: func(now time.Time) (recovery.Facts, bool) {
			return savedfacts.From(dispatch.RepoFacts{}, findings, now), true
		},
		Mode: func(context.Context) (recovery.Mode, int, error) { return recovery.ModeFix, 1, nil },
		Act: func(ctx context.Context, c recovery.Candidate, key, who string, perDay int) (string, bool) {
			return s.recoveryAct(ctx, acts, "acme/app", c, key, who, perDay, savedfacts.Refs{}, s.recoveryStillFn("acme/app", findings))
		}}
	noteOperatorFixes(context.Background(), in, "acme/app")
	_, _, ended := fixes.state()
	if ended[1] != "done: checked the merge of PR #4 again" {
		t.Fatalf("the first fix ended %q", ended[1])
	}
	if ended[2] != "refused: didn't recheck_merge PR #4: tried already, or the day's actions are used up" {
		t.Fatalf("over the day's actions, the second ended %q", ended[2])
	}
	if ended[3] != "refused: didn't recheck_merge PR #5: it no longer applies" {
		t.Fatalf("moved on, the third ended %q", ended[3])
	}
	list := s.Events.Recent("acme/app", 10)
	if len(list) != 1 || list[0].Kind != events.OperatorFixed {
		t.Fatalf("activity %+v: want one fix", list)
	}
	if got, want := eventText(list[0]), "Mergepace's team checked the merge of PR #4 again. Reason: the merge waited all day"; got != want {
		t.Fatalf("activity says %q, want %q", got, want)
	}
}
