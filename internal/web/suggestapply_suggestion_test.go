package web

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// With AutoApply on, a file_clash seen on two ticks 15 minutes apart adds
// the file to routing.one_at_a_time at the repository's level once, saved
// by Mergepace, and a waits_on_task hands the blocker out first for 7
// days; each records setting_changed by "Mergepace (suggestion …)" with
// the numbers, and a saved row of what changed (#4933).
func TestSuggestionsApplied(t *testing.T) {
	t.Parallel()
	x := newApplySite(t)
	w := x.worker(clashOnServer, waitOn44)
	x.refresh(t, w, 0)
	if l, set := oneAtATimeSaved(x.fl); set || len(l) != 0 {
		t.Fatalf("after one tick: %v", l)
	}
	x.refresh(t, w, stats.ApplyHeldFor, 2*stats.ApplyHeldFor, 3*stats.ApplyHeldFor)
	if l, set := oneAtATimeSaved(x.fl); !set || !slices.Equal(l, []string{"internal/web/server.go"}) {
		t.Fatalf("one at a time: %v (set %v)", l, set)
	}
	saves := x.fl.savesMade()
	if len(saves) != 1 || !saves[0].who.IsServer() {
		t.Fatalf("saves %+v, want one, by Mergepace", saves)
	}
	first := x.app.Settings.Config("acme/app").Routing.First
	if len(first) != 1 || first[0].Ref != "#44" || !first[0].Until.Equal(x.now.Add(stats.ApplyHeldFor+stats.FirstFor)) {
		t.Fatalf("handed out first: %+v", first)
	}
	evs := kindEvents(x.app, events.SettingChanged)
	if len(evs) != 2 {
		t.Fatalf("setting_changed: %+v, want 2", evs)
	}
	for _, c := range []struct{ by, change string }{
		{"Mergepace (suggestion file_clash)", "One pull request at a time: none → internal/web/server.go; because File: internal/web/server.go, Most pull requests at once: 4"},
		{"Mergepace (suggestion waits_on_task)", "Handed out first: none → #44; because #45: 2 h, #46: 1 h, #47: 1 h"},
	} {
		i := slices.IndexFunc(evs, func(e events.Event) bool { return e.Agent == c.by })
		if i < 0 {
			t.Errorf("no event by %q in %+v", c.by, evs)
			continue
		}
		looser, change := events.ParseSettingChanged(evs[i].Detail)
		if looser || change != c.change {
			t.Errorf("%s: looser %v, %q; want %q", c.by, looser, change, c.change)
		}
	}
	rows, _ := x.applied.SuggestionsApplied(context.Background(), "acme/app")
	if len(rows) != 2 || !rows[0].Changed || !rows[1].Changed || !rows[0].UndoUntil.Equal(rows[0].AppliedAt.Add(7*24*time.Hour)) {
		t.Fatalf("saved rows: %+v", rows)
	}
	if x.applied.claims != 2 {
		t.Errorf("%d claims, want 2: a made change isn't tried again", x.applied.claims)
	}
}

// Two workers on one database (server copies) apply a change once; the
// saved ticks count after a restart (#4933).
func TestSuggestionsAppliedOnceAcrossCopies(t *testing.T) {
	t.Parallel()
	x := newApplySite(t)
	x.refresh(t, x.worker(clashOnServer), 0)
	// Restarted, and a second copy: both tick at once 15 minutes on.
	one, two := x.worker(clashOnServer), x.worker(clashOnServer)
	var wg sync.WaitGroup
	for _, w := range []*stats.Worker{one, two} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := w.Refresh(context.Background(), "acme/app", x.now.Add(stats.ApplyHeldFor)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if saves := x.fl.savesMade(); len(saves) != 1 {
		t.Fatalf("saves %+v, want one", saves)
	}
	if evs := kindEvents(x.app, events.SettingChanged); len(evs) != 1 {
		t.Fatalf("setting_changed %+v, want one", evs)
	}
}

// A lock above, a change by hand in the last 30 days, suggestions.apply
// ask, or settings that can't be read apply nothing; a save that fails
// applies nothing and the next tick tries again (#4933).
func TestSuggestionsAppliedHeldBack(t *testing.T) {
	t.Parallel()
	preps := heldBackPreps(levels.OneAtATime, []string{"go.sum"})
	preps["ask from the organization"] = func(x *applySite) {
		x.fl.set(&x.fl.org, levelsOrg, levels.SuggestionsApply, levels.Entry{Value: config.SuggestionsAsk})
	}
	for name, prep := range preps {
		x := newApplySite(t)
		prep(x)
		x.refresh(t, x.worker(clashOnServer), 0, stats.ApplyHeldFor, 2*stats.ApplyHeldFor)
		if l, _ := oneAtATimeSaved(x.fl); slices.Contains(l, "internal/web/server.go") {
			t.Errorf("%s: applied: %v", name, l)
		}
		if n := x.applied.claims; n != 0 {
			t.Errorf("%s: %d claims, want none", name, n)
		}
		if evs := kindEvents(x.app, events.SettingChanged); len(evs) != 0 {
			t.Errorf("%s: setting_changed %+v", name, evs)
		}
	}

	// Mergepace's own earlier changes aren't by hand, nor are by-hand ones
	// older than 30 days.
	x := newApplySite(t)
	x.hl.hist = []store.HistoryEntry{{By: store.ServerWho, At: x.now.Add(-time.Hour)}, {By: store.Who{ID: "7", Login: "octo"}, At: x.now.Add(-31 * 24 * time.Hour)}}
	x.refresh(t, x.worker(clashOnServer), 0, stats.ApplyHeldFor)
	if l, _ := oneAtATimeSaved(x.fl); !slices.Equal(l, []string{"internal/web/server.go"}) {
		t.Errorf("old by-hand change: %v, want applied", l)
	}

	// A task a person handed out first at this repository: rule 10 asks.
	x = newApplySite(t)
	st := settings.From("acme/app", x.app.Settings.Base)
	st.First = []config.FirstTask{{Ref: "#9", Until: x.now.Add(6 * 24 * time.Hour)}}
	if err := x.app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	x.refresh(t, x.worker(waitOn44), 0, stats.ApplyHeldFor)
	if first := x.app.Settings.Config("acme/app").Routing.First; len(first) != 1 || x.applied.claims != 0 {
		t.Errorf("first set by hand: %+v, %d claims", first, x.applied.claims)
	}

	// A save that fails changes nothing, drops the claim, and the next
	// tick makes it.
	x = newApplySite(t)
	w := x.worker(clashOnServer)
	x.refresh(t, w, 0)
	x.fl.mu.Lock()
	x.fl.saveFail = true
	x.fl.mu.Unlock()
	x.refresh(t, w, stats.ApplyHeldFor)
	if l, _ := oneAtATimeSaved(x.fl); len(l) != 0 || len(x.applied.rows) != 0 {
		t.Fatalf("failed save: %v, rows %v", l, x.applied.rows)
	}
	x.fl.mu.Lock()
	x.fl.saveFail = false
	x.fl.mu.Unlock()
	x.refresh(t, w, 2*stats.ApplyHeldFor)
	if l, _ := oneAtATimeSaved(x.fl); !slices.Equal(l, []string{"internal/web/server.go"}) {
		t.Fatalf("next tick: %v", l)
	}
}

// A file in force already, from a level above, saves nothing and is saved
// as made with nothing changed, so it isn't tried again; with no database
// connected nothing is claimed or applied (#4933).
func TestSuggestionAlreadyInForce(t *testing.T) {
	t.Parallel()
	x := newApplySite(t)
	x.fl.set(&x.fl.org, levelsOrg, levels.OneAtATime, levels.Entry{Value: []string{"internal/web/server.go"}})
	x.refresh(t, x.worker(clashOnServer), 0, stats.ApplyHeldFor, 2*stats.ApplyHeldFor)
	if saves := x.fl.savesMade(); len(saves) != 0 {
		t.Fatalf("saves %+v, want none", saves)
	}
	rows, _ := x.applied.SuggestionsApplied(context.Background(), "acme/app")
	if len(rows) != 1 || rows[0].Changed || x.applied.claims != 1 {
		t.Fatalf("rows %+v after %d claims", rows, x.applied.claims)
	}

	a := x.app.SuggestApplier(func() SuggestApplyStore { return nil })
	target, _ := stats.Target(clashOnServer)
	if f := a.Facts(context.Background(), "acme/app", clashOnServer, target, x.now); f.Read {
		t.Errorf("no database: facts %+v, want unread", f)
	}
	if ok, err := a.Apply(context.Background(), "acme/app", clashOnServer, target, x.now); ok || !errors.Is(err, errSuggestNoStore) {
		t.Errorf("no database: %v %v", ok, err)
	}
	if _, err := a.Suggestions(context.Background(), "acme/app", x.now); err == nil {
		t.Error("no stats database: want an error, so the saved ticks stay")
	}
}

// An applied change tells the repository's admins once (#4934): one notice
// each, none while away mode is on (the digest says it), and still one
// when a second server copy delivers it. The digest and the status issue
// say it from the saved row, with Undo while its window is open.
func TestSuggestionAppliedTellsAdmins(t *testing.T) {
	t.Parallel()
	_, app, _, st := notifySite(t)
	app.App = nil // access comes from the answers below, as the limit alerts' test
	ctx := context.Background()
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	adminsSeen(t, app, st, now)
	key := store.SuggestionKey{Rule: stats.SuggestFileClash, Target: "internal/web/server.go"}
	row := &store.SuggestionApplied{ID: 1, Repo: "acme/app", Rule: key.Rule, Target: key.Target, Setting: stats.TargetOneAtATime,
		Changed: true, Because: suggestNumbers(clashOnServer), AppliedAt: now, UndoUntil: now.Add(suggestUndoFor)}
	saved := &fakeApplied{rows: map[store.SuggestionKey]*store.SuggestionApplied{key: row}}

	// Away: held, which counts as delivered. (Away mode on until tomorrow.)
	if _, _, err := app.Settings.Update("acme/app", func(s *settings.Settings) {
		if err := settings.SetAway(s, "octo", now.Add(24*time.Hour), settings.AwayChoices{}, now); err != nil {
			t.Error(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	app.notifyRow(ctx, saved, *row, now)
	if got, _ := st.Items(ctx, 1, time.Time{}, 10); len(got) != 0 {
		t.Fatalf("while away: %+v, want none", got)
	}
	if !row.Notified {
		t.Fatal("held by away mode: want the row marked notified")
	}
	if _, _, err := app.Settings.Update("acme/app", func(s *settings.Settings) { s.Away = nil }); err != nil {
		t.Fatal(err)
	}
	row.Notified = false
	app.notifyRow(ctx, saved, *row, now)
	app.notifyRow(ctx, saved, *row, now) // a second copy
	want := "Mergepace added internal/web/server.go to “One pull request at a time” because Most pull requests at once: 4."
	if appliedText(*row) != want {
		t.Fatalf("the digest's and the status issue's line %q, want %q", appliedText(*row), want)
	}
	// The notice is one short sentence with the repository's name; the
	// digest's line keeps the reason.
	notice := "Mergepace added internal/web/server.go to “One pull request at a time” in acme/app."
	for _, person := range []int64{1, 2} {
		got, _ := st.Items(ctx, person, time.Time{}, 10)
		if len(got) != 1 || got[0].Kind != notify.KindSuggestionApplied || got[0].Text != notice {
			t.Fatalf("person %d: %+v, want one notice %q", person, got, notice)
		}
		rows := noteRows(got, nil, now)
		if rows[0].Label != "Undo" || !strings.HasSuffix(rows[0].Home, "/r/acme/app/report?open=rp6#applied") || rows[0].Open {
			t.Errorf("row %+v: want Undo to the Report, as news", rows[0])
		}
	}
	if !row.Notified {
		t.Error("delivered: want the row marked notified")
	}

	// The digest and the status issue read the saved row.
	db := &fakeApplied{rows: map[store.SuggestionKey]*store.SuggestionApplied{
		{Rule: stats.SuggestFileClash, Target: "internal/web/server.go"}: {ID: 1, Repo: "acme/app", Rule: stats.SuggestFileClash,
			Target: "internal/web/server.go", Setting: stats.TargetOneAtATime, Changed: true, Because: "Most pull requests at once: 4", AppliedAt: now.Add(-time.Hour), UndoUntil: now.Add(6 * 24 * time.Hour)},
		{Rule: stats.SuggestWaitsOnTask, Target: "#44"}: {ID: 2, Repo: "acme/app", Rule: stats.SuggestWaitsOnTask,
			Target: "#44", Setting: stats.TargetFirst, Changed: true, AppliedAt: now.Add(-10 * 24 * time.Hour), UndoUntil: now.Add(-3 * 24 * time.Hour)},
		{Rule: stats.SuggestFileClash, Target: "go.sum"}: {ID: 3, Repo: "acme/app", Rule: stats.SuggestFileClash,
			Target: "go.sum", Setting: stats.TargetOneAtATime, Changed: false, AppliedAt: now.Add(-time.Hour), UndoUntil: now.Add(time.Hour)},
	}}
	app.SuggestApplier(func() SuggestApplyStore { return db })
	app.PublicURL = "https://mp.example"
	lines := app.appliedLines(ctx, "acme/app", now.Add(-24*time.Hour), now, now)
	if len(lines) != 1 || lines[0].Text != "Mergepace added internal/web/server.go to “One pull request at a time” because Most pull requests at once: 4." ||
		!strings.HasSuffix(lines[0].Link, "/r/acme/app/report?open=rp6#applied") {
		t.Fatalf("digest lines %+v, want the one change made today, with Undo", lines)
	}
	if got := app.appliedLines(ctx, "acme/app", now.Add(-30*24*time.Hour), now, now); len(got) != 2 || got[1].Link != "" {
		t.Errorf("a month's lines %+v: want two, the old one without Undo", got)
	}
	if w := app.appliedWaiting(ctx, "acme/app", now); len(w) != 1 || !strings.Contains(w[0].Text, "server.go") {
		t.Errorf("status issue lines %+v, want the one still undoable", w)
	}
	d := digest.Build(digest.Facts{Repo: "acme/app", Applied: lines})
	if d.Quiet() || !strings.Contains(d.Text(), "Mergepace did: 1") {
		t.Errorf("the digest is quiet or lacks the line:\n%s", d.Text())
	}
}

// A change's notice whose delivery fails is delivered on the next tick,
// once, from the saved row; a later tick tries nothing more, and a change
// whose Undo is over gets no late notice (#4993).
func TestSuggestionNoticeDeliveredNextTick(t *testing.T) {
	t.Parallel()
	x := newApplySite(t)
	st := notify.NewMemory()
	fn := &flakyNotify{Memory: st}
	fn.fail.Store(true)
	x.app.Notify = fn
	adminsSeen(t, x.app, st, x.now)
	x.app.Now = func() time.Time { return x.now } // the site's clock, still inside the cached answers
	ctx := context.Background()
	x.applied.rows = map[store.SuggestionKey]*store.SuggestionApplied{
		{Rule: stats.SuggestFileClash, Target: "old.go"}: {ID: 99, Repo: "acme/app", Rule: stats.SuggestFileClash, Target: "old.go",
			Setting: stats.TargetOneAtATime, Changed: true, Because: "x", AppliedAt: x.now.Add(-8 * 24 * time.Hour), UndoUntil: x.now.Add(-24 * time.Hour)},
	}
	w := x.worker(clashOnServer)
	x.refresh(t, w, 0, stats.ApplyHeldFor)
	rows, _ := x.applied.SuggestionsApplied(ctx, "acme/app")
	i := slices.IndexFunc(rows, func(r store.SuggestionApplied) bool { return r.Target == "internal/web/server.go" })
	if i < 0 || !rows[i].Changed {
		t.Fatalf("saved rows %+v, want the change made", rows)
	}
	if rows[i].Notified || fn.tries.Load() != 1 {
		t.Fatalf("delivery failed: notified %v after %d tries, want not notified after 1", rows[i].Notified, fn.tries.Load())
	}
	fn.fail.Store(false)
	x.refresh(t, w, 2*stats.ApplyHeldFor)
	want := strings.TrimSuffix(strings.SplitN(appliedText(rows[i]), " because ", 2)[0], ".") + " in acme/app."
	for _, person := range []int64{1, 2} {
		got, _ := st.Items(ctx, person, time.Time{}, 10)
		if len(got) != 1 || got[0].Text != want {
			t.Fatalf("person %d: %+v, want one notice %q", person, got, want)
		}
	}
	x.refresh(t, w, 3*stats.ApplyHeldFor)
	if n := fn.tries.Load(); n != 2 {
		t.Errorf("%d deliveries tried, want 2: one that failed, one on the next tick, none later", n)
	}
	rows, _ = x.applied.SuggestionsApplied(ctx, "acme/app")
	for _, r := range rows {
		if r.Target == "internal/web/server.go" && !r.Notified {
			t.Error("delivered on the next tick: want the row marked notified")
		}
		if r.Target == "old.go" && r.Notified {
			t.Error("a change whose Undo is over: want no late notice")
		}
	}
}

// A change saved whose finish fails keeps the value Undo needs: the copy
// that takes the claim over later finds the change in force and saves the
// real before and after, changing nothing again (#4987).
func TestSuggestionFinishFailsKeepsBefore(t *testing.T) {
	t.Parallel()
	x := newApplySite(t)
	db := sharedDB(t)
	x.fl.set(&x.fl.repo, levelsRepo, levels.OneAtATime, levels.Entry{Value: []string{"a.go"}})
	saves := len(x.fl.savesMade())
	ff := &finishFails{DB: db}
	w := x.dbWorker(ff, db, clashOnServer, waitOn44)
	x.refresh(t, w, 0)
	ff.fail.Store(true)
	x.refresh(t, w, stats.ApplyHeldFor)
	ff.fail.Store(false)
	if l, _ := oneAtATimeSaved(x.fl); !slices.Equal(l, []string{"a.go", "internal/web/server.go"}) {
		t.Fatalf("one at a time: %v", l)
	}
	ctx := context.Background()
	if rows, err := db.SuggestionsApplied(ctx, "acme/app"); err != nil || len(rows) != 0 {
		t.Fatalf("finish failed, yet rows %+v %v", rows, err)
	}
	// Still claimed a few minutes on; taken over once the claim is old.
	x.refresh(t, w, stats.ApplyHeldFor+5*time.Minute, stats.ApplyHeldFor+store.SuggestionClaimFor+time.Minute)
	rows, err := db.SuggestionsApplied(ctx, "acme/app")
	if err != nil || len(rows) != 2 {
		t.Fatalf("after the takeover: %+v %v", rows, err)
	}
	want := map[string][2]string{
		stats.TargetOneAtATime: {`["a.go"]`, `["a.go", "internal/web/server.go"]`},
		stats.TargetFirst:      {`null`, `[{"ref": "#44", "until": "` + x.now.Add(stats.ApplyHeldFor+stats.FirstFor).Format(time.RFC3339Nano) + `"}]`},
	}
	for _, r := range rows {
		if w := want[r.Setting]; !r.Changed || string(r.Before) != w[0] || string(r.After) != w[1] {
			t.Errorf("%s: changed %v, before %s, after %s; want %s, %s", r.Setting, r.Changed, r.Before, r.After, w[0], w[1])
		}
	}
	if n := len(x.fl.savesMade()) - saves; n != 1 {
		t.Errorf("%d saves at the levels, want one: the takeover saves nothing again", n)
	}
	if first := x.app.Settings.Config("acme/app").Routing.First; len(first) != 1 || !first[0].Until.Equal(x.now.Add(stats.ApplyHeldFor+stats.FirstFor)) {
		t.Errorf("handed out first: %+v, want #44 as first saved, not renewed", first)
	}
	if evs := kindEvents(x.app, events.SettingChanged); len(evs) != 2 {
		t.Errorf("setting_changed %+v, want the two first saves only", evs)
	}
}

// A task a person took off routing.first counts as a change by hand for 30
// days: rule 10 doesn't hand another out first meanwhile (#4987).
func TestSuggestionFirstTakenOffByHand(t *testing.T) {
	t.Parallel()
	x := newApplySite(t)
	db := sharedDB(t)
	st := settings.From("acme/app", x.app.Settings.Base)
	st.First = []config.FirstTask{{Ref: "#9", Until: x.now.Add(6 * 24 * time.Hour)}}
	if err := x.app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	w := x.dbWorker(db, db, waitOn44)
	// Handed out first by hand a day ago: rule 10 asks.
	x.refresh(t, w, 0, stats.ApplyHeldFor)
	// The person takes it off; days later the list is empty.
	if _, _, err := x.app.Settings.Update("acme/app", func(s *settings.Settings) { s.First = nil }); err != nil {
		t.Fatal(err)
	}
	day := 24 * time.Hour
	x.refresh(t, w, day, 30*day)
	if first := x.app.Settings.Config("acme/app").Routing.First; len(first) != 0 {
		t.Fatalf("taken off by hand, yet handed out first: %+v", first)
	}
	if rows, _ := db.SuggestionsApplied(context.Background(), "acme/app"); len(rows) != 0 {
		t.Fatalf("rows %+v, want none", rows)
	}
	// 30 days after it was seen taken off: applied.
	x.refresh(t, w, 32*day)
	if first := x.app.Settings.Config("acme/app").Routing.First; len(first) != 1 || first[0].Ref != "#44" {
		t.Fatalf("a month on: %+v, want #44", first)
	}
}

// An earlier copy saved routing.first and stopped: finishing it tells
// SeeFirst the task is Mergepace's, so it isn't counted as by hand (#5032).
func TestSuggestionFirstFoundSavedIsOurs(t *testing.T) {
	t.Parallel()
	x := newApplySite(t)
	until := x.now.Add(config.MaxFirstDays * 24 * time.Hour)
	saved := []config.FirstTask{{Ref: "#44", Until: until}}
	name := "Mergepace (suggestion " + stats.SuggestWaitsOnTask + ")"
	st := settings.From("acme/app", x.app.Settings.Base)
	st.First, st.UpdatedBy, st.UpdatedAt = saved, name, x.now
	if err := x.app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(saved)
	db := notedStore{fakeApplied: x.applied, before: "null", after: string(raw)}
	a := suggestApplier{s: x.app, db: func() SuggestApplyStore { return db }}
	changed, err := a.Apply(context.Background(), "acme/app", waitOn44, stats.AutoTarget{Setting: stats.TargetFirst, Ref: "#44"}, x.now)
	if err != nil || !changed {
		t.Fatalf("changed %v, err %v", changed, err)
	}
	if len(x.applied.ours) != 1 || x.applied.ours[0].Ref != "#44" {
		t.Fatalf("SeeFirst was told %+v, want #44 as Mergepace's", x.applied.ours)
	}
	if at, err := a.firstByHand(context.Background(), x.applied, "acme/app", x.now); err != nil || !at.IsZero() {
		t.Fatalf("by hand at %v (%v), want none", at, err)
	}
}

// A person set the value an earlier copy noted: it is theirs, not
// Mergepace's, so nothing is taken as the copy's change (#5032).
func TestSuggestionFoundNeedsMergepaceSave(t *testing.T) {
	t.Parallel()
	x := newApplySite(t)
	until := x.now.Add(config.MaxFirstDays * 24 * time.Hour)
	saved := []config.FirstTask{{Ref: "#44", Until: until}}
	st := settings.From("acme/app", x.app.Settings.Base)
	st.First, st.UpdatedBy, st.UpdatedAt = saved, "someone", x.now
	if err := x.app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(saved)
	db := notedStore{fakeApplied: x.applied, before: "null", after: string(raw)}
	a := suggestApplier{s: x.app, db: func() SuggestApplyStore { return db }}
	changed, err := a.Apply(context.Background(), "acme/app", waitOn44, stats.AutoTarget{Setting: stats.TargetFirst, Ref: "#44"}, x.now)
	if err != nil || changed {
		t.Fatalf("changed %v, err %v: the person's change must stay theirs", changed, err)
	}
	if len(x.applied.ours) != 0 {
		t.Fatalf("SeeFirst was told %+v, want nothing", x.applied.ours)
	}
	// The same for one_at_a_time: its latest save was a person's.
	x.fl.set(&x.fl.repo, levelsRepo, levels.OneAtATime, levels.Entry{Value: []string{"a.go"}})
	x.hl.hist = []store.HistoryEntry{{By: store.Who{ID: "1", Login: "someone"}}}
	db = notedStore{fakeApplied: x.applied, before: "null", after: `["a.go"]`}
	changed, err = a.Apply(context.Background(), "acme/app", clashOnServer, stats.AutoTarget{Setting: stats.TargetOneAtATime, Path: "a.go"}, x.now)
	if err != nil || changed {
		t.Fatalf("one at a time: changed %v, err %v", changed, err)
	}
}
