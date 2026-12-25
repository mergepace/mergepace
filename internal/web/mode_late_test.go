package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/prompts"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// Hand out work: a pull request the rules let an agent merge starts no
// builder to merge it (people merge); in Full it does.
func TestHandOutWorkStartsNoMerger(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.app.Settings = &settings.Store{Base: h.app.Config}
	h.set(func() { h.pulls = []string{agentPull(2, "h2", -time.Hour)} })
	h.app.keepAnswer(answer(2, "h2", github.ChecksPassing, mergerule.AgentMerges, true))
	if f := h.facts(t); len(f.ReadyToMerge) != 1 {
		t.Fatalf("Full: ready to merge %+v", f.ReadyToMerge)
	}
	for _, m := range []string{settings.ModeHandOut, settings.ModeWatch} {
		setModeForTest(t, h.app, "acme/app", m)
		h.app.keepAnswer(answer(2, "h2", github.ChecksPassing, mergerule.AgentMerges, true))
		f := h.facts(t)
		if len(f.ReadyToMerge) != 0 {
			t.Fatalf("%s: ready to merge %+v", m, f.ReadyToMerge)
		}
		f.PaceTarget = 2
		d := dispatch.Decide(dispatch.Facts{Now: dispatchNow, RepoFacts: f, StartFacts: watchStartFacts(f)})
		for _, s := range d.Starts {
			if s.Rule == dispatch.RuleMerge {
				t.Fatalf("%s: started %+v", m, s)
			}
		}
	}
}

// A switch away from Full while Mergepace reads the claim history holds
// the merge, as a pause does.
func TestModeChangeDuringClaimReadHoldsMerge(t *testing.T) {
	t.Parallel()

	app, h := unclaimedSite(t, true)
	app.TaskClaims = func(context.Context, string, []string) ([]events.Event, error) {
		if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Mode = settings.ModeHandOut }); err != nil {
			t.Error(err)
		}
		return []events.Event{{Repo: "acme/app", Kind: events.ClaimGranted, Task: "claude/x"}}, nil
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged after the switch to Hand out work: %v", got)
	}
}

// A merge the webhook missed is flagged from the pull request read
// Mergepace already makes (can_merge's), once, and only an agent pull
// request merged recently by an agent's account counts.
func TestLateReadFlagsAgentMergeInHandOut(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	app := lateMergeApp(t, now)
	// Something older than the merges: the kept events reach back to them.
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 11, At: now.Add(-2 * time.Hour)})
	readMerged(t, app, 12, 12, 13, 14, 15)
	check := func(when string) {
		t.Helper()
		if got := kindEvents(app, events.AgentMergedInHandOut); len(got) != 1 || got[0].PR != 12 || got[0].Agent != "bot-a" {
			t.Fatalf("%s: flags %+v", when, got)
		}
	}
	check("after the reads")
	// The webhook arriving late records nothing more.
	app.noteAgentMerge("acme/app", 12, "bot-a", "bot-a", nil)
	check("after the webhook")
}

// On the late path an agent pull request merged by a person isn't
// flagged; one merged by another account listed in agents.authors is.
func TestLateReadWhoMerged(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	app := lateMergeApp(t, now)
	app.Config.Agents.Authors = []string{"bot-b"}
	app.Settings = &settings.Store{Base: app.Config}
	setModeForTest(t, app, "acme/app", settings.ModeHandOut)
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 11, At: now.Add(-2 * time.Hour)})
	readMerged(t, app, 17, 18)
	if got := kindEvents(app, events.AgentMergedInHandOut); len(got) != 1 || got[0].PR != 18 || got[0].Agent != "bot-b" {
		t.Fatalf("flags %+v", got)
	}
}

// The late read goes by the mode when the pull request merged, and leaves
// a merge the webhook saw to the webhook's decision.
func TestLateReadUsesModeAtMerge(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)

	t.Run("webhook saw it in Full", func(t *testing.T) {
		app := lateMergeApp(t, now)
		setModeForTest(t, app, "acme/app", settings.ModeFull)
		app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 12, Agent: "bot-a", Detail: "agent claude/12-x", At: now.Add(-time.Hour)})
		app.noteAgentMerge("acme/app", 12, "bot-a", "bot-a", nil) // Full: nothing
		setModeForTest(t, app, "acme/app", settings.ModeHandOut)
		app.Events.Add(events.Event{Repo: "acme/app", Kind: events.ModeChanged, Detail: "full hand_out_work", At: now.Add(-30 * time.Minute)})
		readMerged(t, app, 12)
		if got := kindEvents(app, events.AgentMergedInHandOut); len(got) != 0 {
			t.Fatalf("flags %+v", got)
		}
	})

	t.Run("webhook missed, Full then", func(t *testing.T) {
		app := lateMergeApp(t, now)
		app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 11, At: now.Add(-2 * time.Hour)})
		app.Events.Add(events.Event{Repo: "acme/app", Kind: events.ModeChanged, Detail: "full hand_out_work", At: now.Add(-30 * time.Minute)})
		readMerged(t, app, 12, 16) // #12 merged in Full, #16 after the change
		if got := kindEvents(app, events.AgentMergedInHandOut); len(got) != 1 || got[0].PR != 16 {
			t.Fatalf("flags %+v", got)
		}
	})

	t.Run("webhook missed, Hand out work then, Full now", func(t *testing.T) {
		app := lateMergeApp(t, now)
		setModeForTest(t, app, "acme/app", settings.ModeFull)
		app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 11, At: now.Add(-2 * time.Hour)})
		app.Events.Add(events.Event{Repo: "acme/app", Kind: events.ModeChanged, Detail: "hand_out_work full", At: now.Add(-30 * time.Minute)})
		readMerged(t, app, 12, 16)
		if got := kindEvents(app, events.AgentMergedInHandOut); len(got) != 1 || got[0].PR != 12 {
			t.Fatalf("flags %+v", got)
		}
	})

	for _, mode := range []string{settings.ModeFull, settings.ModeWatch} {
		t.Run("in "+mode, func(t *testing.T) {
			app := lateMergeApp(t, now)
			setModeForTest(t, app, "acme/app", mode)
			app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 11, At: now.Add(-2 * time.Hour)})
			readMerged(t, app, 12, 16)
			if got := kindEvents(app, events.AgentMergedInHandOut); len(got) != 0 {
				t.Fatalf("flags %+v", got)
			}
		})
	}

	t.Run("kept events don't reach back", func(t *testing.T) {
		app := lateMergeApp(t, now) // nothing kept: a mode change may have been dropped
		readMerged(t, app, 12)
		if got := kindEvents(app, events.AgentMergedInHandOut); len(got) != 0 {
			t.Fatalf("flags %+v", got)
		}
	})
}

// A flagged merge stays flagged once after a restart (or on another server
// copy): the flag is read back from the kept events, not from one copy's
// AddOnce keys.
func TestLateReadFlagsOnceAfterRestart(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	app := lateMergeApp(t, now)
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 11, At: now.Add(-2 * time.Hour)})
	readMerged(t, app, 12)
	if got := kindEvents(app, events.AgentMergedInHandOut); len(got) != 1 || got[0].PR != 12 {
		t.Fatalf("before the restart: flags %+v", got)
	}
	kept := app.Events.KeptLonger("acme/app")
	app.Events = &events.Log{} // a restart: the keys and recent events are gone
	app.Events.RestoreLonger(kept)
	readMerged(t, app, 12)
	if got := kindEvents(app, events.AgentMergedInHandOut); len(got) != 0 {
		t.Fatalf("flagged again after the restart: %+v", got)
	}
}

// A mode Mergepace can't read counts as Watch only on the late path too:
// nothing is flagged.
func TestLateReadUnreadableModeFlagsNothing(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	app := lateMergeApp(t, now) // Hand out work saved
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 11, At: now.Add(-2 * time.Hour)})
	app.SettingsReady = func() bool { return false }
	readMerged(t, app, 12, 16)
	if got := kindEvents(app, events.AgentMergedInHandOut); len(got) != 0 {
		t.Fatalf("flags %+v", got)
	}
}

// A repository with any saved event (of any kind, older than what is kept
// in memory) isn't new: it keeps Full after a restart, and a saved log
// that can't be read keeps Full too (#1334). With no saved event, and
// nothing else recorded, it starts in Watch only.
func TestSavedEventsKeepFull(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	for name, has := range map[string]func(context.Context, string) (bool, error){
		"an event in the saved log":   func(context.Context, string) (bool, error) { return true, nil },
		"the saved log can't be read": func(context.Context, string) (bool, error) { return false, errors.New("down") },
	} {
		t.Run(name, func(t *testing.T) {
			s, _, _, _, _ := watchApp(t)
			s.RepoClaimed = func(context.Context, string) (bool, error) { return false, nil }
			var asked string
			s.RepoHasEvents = func(c context.Context, repo string) (bool, error) { asked = repo; return has(c, repo) }
			if s.startWatching(ctx, "acme/app") {
				t.Fatal("saved Watch only")
			}
			if asked != "acme/app" {
				t.Fatalf("asked about %q", asked)
			}
			if m, _ := s.modeOf("acme/app"); m != settings.ModeFull {
				t.Fatalf("mode %q, want Full", m)
			}
		})
	}
	s, _, _, _, _ := watchApp(t)
	s.RepoClaimed = func(context.Context, string) (bool, error) { return false, nil }
	s.RepoHasEvents = func(context.Context, string) (bool, error) { return false, nil }
	if !s.startWatching(ctx, "acme/app") {
		t.Fatal("a repository with no saved event should start in Watch only")
	}
}

// Settings a person saved make a repository no longer new, even when
// Mergepace started it on Small first.
func TestStartWatchingNotAfterAPersonSaved(t *testing.T) {
	t.Parallel()

	s, _, _, _, _ := watchApp(t)
	if _, err := s.Settings.StartNew("acme/app", newRepoBy, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Settings.Update("acme/app", func(st *settings.Settings) {
		st.DailyStarts, st.UpdatedBy, st.UpdatedAt = 20, "good", time.Now()
	}); err != nil {
		t.Fatal(err)
	}
	if s.startWatching(context.Background(), "acme/app") {
		t.Fatal("saved Watch only over a person's own settings")
	}
	if m, _ := s.modeOf("acme/app"); m == settings.ModeWatch {
		t.Fatal("mode is Watch only")
	}
}

// A change of mode is saved at the repository's level too (#2810), as the
// person who made it; a mode a level above locks is refused with the lock's
// sentence, and nothing is saved.
func TestModeSavedAtLevel(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	fl := heldLevels(app)
	by := heldBy{login: "octo", id: 7}
	if changed, err := app.setMode(context.Background(), "acme/app", by, settings.ModeHandOut, ""); err != nil || !changed {
		t.Fatalf("hand out: %v %v", changed, err)
	}
	saves := fl.savesMade()
	if len(saves) != 1 || saves[0].who != (store.Who{ID: "7", Login: "octo"}) || heldWritten(fl)[levels.Mode] != settings.ModeHandOut {
		t.Fatalf("saves at the level: %+v", saves)
	}

	_, app, _ = mergeSite(t)
	fl = heldLevels(app)
	fl.set(&fl.org, levelsOrg, levels.Mode, levels.Entry{Value: settings.ModeFull, Lock: levels.Locked})
	_, err := app.setMode(context.Background(), "acme/app", by, settings.ModeHandOut, "")
	var me *modeErr
	if !errors.As(err, &me) || me.code != http.StatusConflict ||
		me.msg != "Nothing was changed: Mode is locked by the workspace, so this repository can't change it. Only workspace admins can change this." {
		t.Fatalf("locked: %v", err)
	}
	if got := app.Settings.For("acme/app").ModeNow(); got != settings.ModeFull || len(fl.savesMade()) != 0 {
		t.Fatalf("saved over a lock: %s, %d saves", got, len(fl.savesMade()))
	}
}

// While a repository's level can't be read, a stricter mode is still
// saved (in its saved row), and its level gets it, as the person who
// picked it, before any decision reads the level again: decisions reading
// levels never miss it, and nothing is decided until it is there (#210).
func TestStricterModeReachesTheLevel(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	fl := heldLevels(app)
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	var later atomic.Int64 // the version is read again only every levelsCheckEvery
	app.Now = func() time.Time { return time.Now().Add(time.Duration(later.Load())) }
	next := func() { later.Add(int64(levelsCheckEvery)) }
	by := heldBy{login: "octo", id: 7}
	fl.setFail(true)
	if changed, err := app.setMode(context.Background(), "acme/app", by, settings.ModeHandOut, ""); err != nil || !changed {
		t.Fatalf("hand out while levels can't be read: %v %v", changed, err)
	}
	if got := app.Settings.For("acme/app").ModeNow(); got != settings.ModeHandOut {
		t.Fatalf("saved row's mode %s, want Hand out work", got)
	}
	if _, err := app.setMode(context.Background(), "acme/app", by, settings.ModeFull, ""); err == nil {
		t.Fatal("a looser mode was saved while levels can't be read")
	}
	// Readable again, but the level's save fails: nothing is decided.
	fl.setFail(false)
	fl.mu.Lock()
	fl.saveFail = true
	fl.mu.Unlock()
	next()
	if m, known := app.modeOf("acme/app"); known || m != settings.ModeWatch {
		t.Fatalf("mode while the stricter one can't reach the level = %s (%v), want not known", m, known)
	}
	fl.mu.Lock()
	fl.saveFail = false
	fl.mu.Unlock()
	if m, known := app.modeOf("acme/app"); !known || m != settings.ModeHandOut {
		t.Fatalf("mode = %s (%v), want Hand out work from the level", m, known)
	}
	saves := fl.savesMade()
	if len(saves) != 1 || saves[0].who != (store.Who{ID: "7", Login: "octo"}) || heldWritten(fl)[levels.Mode] != settings.ModeHandOut {
		t.Fatalf("saves at the level: %+v", saves)
	}
	// Once there, it isn't saved again.
	app.LevelsChanged()
	app.modeOf("acme/app")
	if n := len(fl.savesMade()); n != 1 {
		t.Fatalf("%d saves, want 1", n)
	}
}

// A new repository's Watch only is saved at its level too, as Mergepace
// itself, so it holds once decisions read levels (#210).
func TestStartWatchingSavesTheLevel(t *testing.T) {
	t.Parallel()

	s, _, _, _, _ := watchApp(t)
	fl := heldLevels(s)
	if !s.startWatching(context.Background(), "acme/app") {
		t.Fatal("not started in Watch only")
	}
	saves := fl.savesMade()
	if len(saves) != 1 || !saves[0].who.IsServer() || heldWritten(fl)[levels.Mode] != settings.ModeWatch {
		t.Fatalf("saves at the level: %+v", saves)
	}
}

// A new repository's Watch only saved while its settings are still being
// moved waits for its level in the database, so it reaches the level after
// a restart, as Mergepace itself (#2837).
func TestStartWatchingWhileMovingOutlivesARestart(t *testing.T) {
	t.Parallel()

	s, _, _, _, _ := watchApp(t)
	heldLevels(s)
	pl := &pendingLevels{fakeLevels: &fakeLevels{version: 1}}
	s.UseLevels(func(context.Context) bool { return false }, func() LevelsStore { return pl })
	s.UseLevelsMoving(func(context.Context, string) (bool, error) { return true, nil })
	if !s.startWatching(context.Background(), "acme/app") {
		t.Fatal("not started in Watch only")
	}
	if len(pl.savesMade()) != 0 || pl.waiting() != 1 {
		t.Fatalf("while moving: %d saves, %d waiting; want none saved, 1 waiting", len(pl.savesMade()), pl.waiting())
	}

	after, _ := pendingCopy(t, pl, true) // restarted, the copy done
	if m, known := after.modeOf("acme/app"); !known || m != settings.ModeWatch {
		t.Fatalf("mode after the restart = %s (%v), want Watch only from the level", m, known)
	}
	saves := pl.savesMade()
	if len(saves) != 1 || !saves[0].who.IsServer() || heldWritten(pl.fakeLevels)[levels.Mode] != settings.ModeWatch {
		t.Fatalf("saves at the level: %+v", saves)
	}
}

// The role texts start_info gives name the repository's own limits per
// run (#2866): most minutes per run for a builder, most reviews per run
// for a reviewer; the defaults while settings at levels are off or can't
// be read.
func TestRoleTextsNameLimitsPerRun(t *testing.T) {
	t.Parallel()

	app, _, _, fl, _, _ := runLimitApp(t)
	ctx := context.Background()
	if got := app.textLimits(ctx, "acme/app"); got != (prompts.Limits{RunMinutes: settings.DefaultRunMinutes, RunReviews: settings.DefaultRunReviews, RunTasks: settings.DefaultRunTasks}) {
		t.Fatalf("defaults: %+v", got)
	}
	fl.set(&fl.repo, levelsRepo, levels.RunMinutes, levels.Entry{Value: 45})
	fl.set(&fl.repo, levelsRepo, levels.RunReviews, levels.Entry{Value: 2})
	fl.set(&fl.repo, levelsRepo, levels.RunTasks, levels.Entry{Value: 1})
	app.LevelsChanged()
	if b := app.builderText(ctx, "acme/app"); !strings.Contains(b, "after 1 task in one run") {
		t.Errorf("builder text doesn't name 1 task:\n%s", b)
	}
	if b := app.builderText(ctx, "acme/app"); !strings.Contains(b, "acme/app's most minutes per run (45 minutes)") {
		t.Errorf("builder text:\n%s", b)
	}
	if r := app.reviewerText(ctx, "acme/app"); !strings.Contains(r, "Stop after 2 pull requests (acme/app's most reviews per run)") {
		t.Errorf("reviewer text:\n%s", r)
	}
	// Settings that can't be read: the defaults.
	fl.setFail(true)
	app.LevelsChanged()
	if r := app.reviewerText(ctx, "acme/app"); r != prompts.Reviewer("acme/app") {
		t.Errorf("unread settings:\n%s", r)
	}
}

// #3373: the Overview's "would have" section reads the mode with the
// repository's ID only as kept, so with a code host that blocks and no
// kept ID fresh it still shows at once, from the mode saved.
func TestModeShownNeverWaitsOnCodeHost(t *testing.T) {
	t.Parallel()

	app, h := idApp(t, func(st *settings.Settings) { st.Mode = settings.ModeWatch })
	b := &blockingIDs{clock: time.Now(), done: make(chan struct{})}
	t.Cleanup(func() { close(b.done) })
	app.RepoIDs = &github.RepoIDs{Fetch: b.fetch, Now: b.now}
	h.set("acme/app", "42") // not asked: every read goes to b
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/r/acme/app", nil)

	check := func(when string) {
		t.Helper()
		if m, known := app.modeShown(req.Context(), "acme/app"); !known || m != settings.ModeWatch {
			t.Fatalf("%s: mode shown %q, %v; want Watch only", when, m, known)
		}
		if v := app.wouldHaveFor(req, "acme/app", 7); v == nil || !v.Watching {
			t.Fatalf("%s: would-have section %+v; want it, watching", when, v)
		}
	}
	check("no kept ID") // the mode saved under the name
	app.RepoIDs.Set("acme/app", "42")
	check("kept ID")
	b.advance(2 * github.RepoIDTTL)
	check("kept ID expired")
	if n := b.count(); n != 0 {
		t.Fatalf("the page read the code host %d times; want none", n)
	}
	// Another repository has the name now: its own mode (the defaults),
	// not the old one's.
	app.RepoIDs.Set("acme/app", "43")
	if m, known := app.modeShown(req.Context(), "acme/app"); !known || m == settings.ModeWatch {
		t.Fatalf("replaced: mode shown %q, %v; want the defaults", m, known)
	}
}
