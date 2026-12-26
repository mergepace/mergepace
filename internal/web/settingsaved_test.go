package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/settings"
)

// #3128: a page's save adds exactly one What happened line, with who and
// before → after; saving the same value again adds none.
func TestSettingSavedPageSave(t *testing.T) {
	t.Parallel()
	site, app := settingsSite(t)
	was := app.Settings.Config("acme/app").Pace.DailyStarts
	save := func(n string) {
		t.Helper()
		v := url.Values{"repo": {"acme/app"}, "action": {setBudget}, "daily_starts": {n}, "v": {setVersion(app.Settings.Config("acme/app"))}}
		if resp, body := sendForm(t, noFollow(), site.URL, v); resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("save %s: %d\n%s", n, resp.StatusCode, body)
		}
	}
	save("12")
	evs := kindEvents(app, events.SettingChanged)
	if len(evs) != 1 {
		t.Fatalf("%d lines, want 1: %+v", len(evs), evs)
	}
	want := "someone on the pages changed Agent starts a day: " + countWords(was) + " → 12"
	if got := eventText(evs[0]); got != want {
		t.Fatalf("line %q, want %q", got, want)
	}
	if looser, _ := events.ParseSettingChanged(evs[0].Detail); looser {
		t.Fatalf("fewer starts counted as looser: %q", evs[0].Detail)
	}
	save("12")
	if evs := kindEvents(app, events.SettingChanged); len(evs) != 1 {
		t.Fatalf("a save that changed nothing added a line: %+v", evs)
	}
}

// #3128: the save names the signed-in person, or Mergepace for its own
// changes; a save that changes nothing adds no line.
func TestSettingSavedWho(t *testing.T) {
	t.Parallel()
	_, app := settingsSite(t)
	ctx := context.Background()
	if _, _, err := app.updateHeld(ctx, heldBy{login: "octo-owner", id: 7}, "acme/app", func(st *settings.Settings) { st.ClaimMinutes = 45 }); err != nil {
		t.Fatal(err)
	}
	if _, _, err := app.updateHeld(ctx, heldBy{login: "octo-owner", id: 7}, "acme/app", func(st *settings.Settings) {}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := app.updateHeld(ctx, asServer, "acme/app", func(st *settings.Settings) { st.ClaimMinutes = 30 }); err != nil {
		t.Fatal(err)
	}
	evs := kindEvents(app, events.SettingChanged)
	if len(evs) != 2 {
		t.Fatalf("%d lines, want 2: %+v", len(evs), evs)
	}
	if evs[0].Agent != "octo-owner" || !strings.HasSuffix(eventText(evs[0]), "changed Take a task back after: "+countWords(config.Default().Leases.TTLMinutes)+" minutes → 45 minutes") {
		t.Errorf("person's line %+v: %q", evs[0], eventText(evs[0]))
	}
	if evs[1].Agent != settingByMergepace || eventText(evs[1]) != "Mergepace changed Take a task back after: 45 minutes → 30 minutes" {
		t.Errorf("Mergepace's line %+v: %q", evs[1], eventText(evs[1]))
	}
}

// #3128: a mode change keeps its own line and isn't doubled.
func TestSettingSavedModeNotDoubled(t *testing.T) {
	t.Parallel()
	_, app := settingsSite(t)
	if _, _, err := app.updateHeld(context.Background(), heldBy{login: "octo", id: 1}, "acme/app", func(st *settings.Settings) { st.Mode = settings.ModeWatch }); err != nil {
		t.Fatal(err)
	}
	if evs := kindEvents(app, events.SettingChanged); len(evs) != 0 {
		t.Fatalf("a mode change added a settings line: %+v", evs)
	}
}

// #3128: what a save changed, in words, and whether it was looser: more
// starts and more merges an hour are; "who may merge" reads by the
// choice's title; other settings are named once, not looser.
func TestSettingMoves(t *testing.T) {
	t.Parallel()
	base := config.Default()
	before := settings.From("acme/app", base)
	people, _ := mergerule.Preset("people_approve")
	small, _ := mergerule.Preset("small_changes")
	before.Merge = &people
	after := before
	after.DailyStarts = 1000
	after.Merge = &small
	after.UrgentLabel = "now"
	moves := settingMoves(before, after, base)
	text := settingChangeText(moves)
	for _, want := range []string{
		"who may merge: Only people approve → Balanced",
		"Agent starts a day: " + countWords(base.Pace.DailyStarts) + " → 1,000",
		"other settings",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("%q lacks %q", text, want)
		}
	}
	looser := map[string]bool{}
	for _, m := range moves {
		looser[m.name] = m.looser
	}
	if !looser["who may merge"] || !looser["Agent starts a day"] || looser["other settings"] {
		t.Errorf("looser %v", looser)
	}
	if got := settingMoves(before, before, base); len(got) != 0 {
		t.Errorf("no change, moves %+v", got)
	}
}

// #3673: Agent starts a day and Reviewers at once are settings levels hold
// now: each is named once, raising is looser and lowering isn't; Starting
// agents paused has lines of its own (paused and resumed), never a
// settings line.
func TestSettingMovesStartLimitsOnce(t *testing.T) {
	t.Parallel()
	base := config.Default()
	before := settings.From("acme/app", base)
	after := before
	after.DailyStarts, after.ReviewParallel, after.StartsPaused = 5, settings.MaxReviewParallel, true
	moves := settingMoves(before, after, base)
	count := map[string]int{}
	looser := map[string]bool{}
	for _, m := range moves {
		count[m.name]++
		looser[m.name] = m.looser
	}
	if count["Agent starts a day"] != 1 || count["Reviewers at once"] != 1 || len(moves) != 2 {
		t.Fatalf("moves %+v, want the budget and reviewers once each, and no pause", moves)
	}
	if looser["Agent starts a day"] || !looser["Reviewers at once"] {
		t.Errorf("looser %v, want only more reviewers looser", looser)
	}
}

// #3128: a list emptied or filled compares without failing: turning a
// found file off (no longer risky) is looser, turning it back on isn't.
func TestSettingMovesLists(t *testing.T) {
	t.Parallel()
	base := config.Default()
	on := settings.From("acme/app", base)
	off := on
	off.RiskyFoundOff = []string{"db/migrate/**"}
	m := settingMoves(on, off, base)
	if len(m) != 1 || !m[0].looser || settingChangeText(m) != "Found files not treated as risky: none → db/migrate/**" {
		t.Errorf("off: %+v %q", m, settingChangeText(m))
	}
	m = settingMoves(off, on, base)
	if len(m) != 1 || m[0].looser || settingChangeText(m) != "Found files not treated as risky: db/migrate/** → none" {
		t.Errorf("back on: %+v %q", m, settingChangeText(m))
	}
}

func TestCountWords(t *testing.T) {
	t.Parallel()
	for n, want := range map[int]string{0: "0", 200: "200", 1000: "1,000", 1234567: "1,234,567", -1500: "-1,500"} {
		if got := countWords(n); got != want {
			t.Errorf("%d: %q, want %q", n, got, want)
		}
	}
}

// #3128: a settings API save at a repository's level adds exactly one line,
// with who and before → after; setting the same value again adds none;
// a looser value says so.
func TestSettingSavedAPISave(t *testing.T) {
	t.Parallel()
	app := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now, Events: &events.Log{}}
	h, fl := levelsAPIServer(t, app)
	fl.put(apiRepo, levels.MaxPerHour, levels.Entry{Value: 2})
	put := func(n int, version float64) map[string]any {
		t.Helper()
		code, out, _ := levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/"+string(levels.MaxPerHour)+"?repo=acme%2Fapp", putBody(t, n, version))
		if code != http.StatusOK {
			t.Fatalf("PUT %d: %d %v", n, code, out)
		}
		return out
	}
	out := put(4, 1)
	evs := kindEvents(app, events.SettingChanged)
	if len(evs) != 1 {
		t.Fatalf("%d lines, want 1: %+v", len(evs), evs)
	}
	if got, want := eventText(evs[0]), "someone on the pages changed Merges per hour: 2 an hour → 4 an hour"; got != want {
		t.Fatalf("line %q, want %q", got, want)
	}
	if looser, _ := events.ParseSettingChanged(evs[0].Detail); !looser {
		t.Fatalf("more merges an hour not counted as looser: %q", evs[0].Detail)
	}
	put(4, out["version"].(float64))
	if evs := kindEvents(app, events.SettingChanged); len(evs) != 1 {
		t.Fatalf("a save that changed nothing added a line: %+v", evs)
	}
}

// #3128: a Detail reads back as it was made; one it can't read counts as
// looser, and a long change is cut to fit.
func TestSettingChangedDetailBounded(t *testing.T) {
	t.Parallel()
	if l, c := events.ParseSettingChanged(events.SettingChangedDetail(false, "a:  1 → 2")); l || c != "a: 1 → 2" {
		t.Errorf("read back %v %q", l, c)
	}
	long := events.SettingChangedDetail(true, strings.Repeat("é", 400))
	if len(long) > 300 || !strings.HasSuffix(long, "…") {
		t.Errorf("long Detail %d bytes: %q", len(long), long)
	}
}

// #3131: a looser saved change tells the repository's admins under the bell,
// once for each looser setting; a stricter one tells nobody.
func TestSettingSavedLooserTellsAdmins(t *testing.T) {
	_, app, h, _ := signedInMergeSite(t)
	st := notify.NewMemory()
	app.Notify = st
	app.App = nil
	ctx := context.Background()
	now := time.Date(2026, 11, 20, 15, 2, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	_ = st.SeeRepo(ctx, notify.Viewer{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: now})
	count := func() []notify.Item {
		t.Helper()
		items, err := notify.List(ctx, st, 1, 100, now)
		if err != nil {
			t.Fatal(err)
		}
		return items
	}
	app.addSettingChanged("acme/app", "dev", []settingMove{{name: "Agent starts a day", was: "1,000", now: "200"}}, false)
	if got := count(); len(got) != 0 {
		t.Fatalf("a stricter change notified: %+v", got)
	}
	app.addSettingChanged("acme/app", "dev", []settingMove{
		{name: "Agent starts a day", was: "200", now: "1,000", looser: true},
		{name: "Reviewers at once", was: "3", now: "1"}}, false)
	got := count()
	if len(got) != 1 || got[0].Kind != notify.KindSettingsLooser || got[0].Text != "dev made this looser in acme/app: Agent starts a day: 200 → 1,000." {
		t.Fatalf("looser change: %+v", got)
	}
	rows := noteRows(got, nil, time.Now())
	if len(rows) != 1 || !rows[0].Keep || !rows[0].Open || rows[0].Label != "Undo" {
		t.Fatalf("row: %+v", rows)
	}
}

// blockingNotify is a notification store whose reads wait for the caller's
// context to end, like a database that has stopped answering.
type blockingNotify struct{ notify.Store }

func (blockingNotify) Viewers(ctx context.Context, repo string, since time.Time) ([]notify.Viewer, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// #3771: a notice that can't be delivered in time doesn't hang the save.
func TestSettingSavedLooserDeliveryHasTimeLimit(t *testing.T) {
	t.Parallel()

	_, app, _, _ := signedInMergeSite(t)
	app.looserWait = noWait // the notice has no time at all: its store only answers when the limit ends
	app.Notify = blockingNotify{notify.NewMemory()}
	app.App = nil
	done := make(chan struct{})
	go func() {
		defer close(done)
		app.addSettingChanged("acme/app", "dev", []settingMove{{name: "Agent starts a day", was: "200", now: "1,000", looser: true}}, false)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the save is still waiting for the notice")
	}
	if len(kindEvents(app, events.SettingChanged)) != 1 {
		t.Fatalf("the save left no What happened line")
	}
}

// #3771: ten looser changes to one setting leave one notice per admin, and
// other notices stay in the list.
func TestSettingSavedLooserRepeatsKeepOneNotice(t *testing.T) {
	_, app, h, _ := signedInMergeSite(t)
	st := notify.NewMemory()
	app.Notify = st
	app.App = nil
	ctx := context.Background()
	now := time.Date(2026, 11, 20, 15, 2, 0, 0, time.UTC)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	_ = st.SeeRepo(ctx, notify.Viewer{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: now.Add(-time.Hour)})
	if _, err := st.AddItems(ctx, []notify.Item{{Person: 1, Repo: "acme/app", Kind: notify.KindMerged, At: now, Key: "merged:7", Text: "Merged"}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		at := now.Add(time.Duration(i+1) * time.Minute)
		app.Now = func() time.Time { return at }
		app.addSettingChanged("acme/app", "dev", []settingMove{{name: "Agent starts a day", was: "200", now: "1,000", looser: true}}, false)
	}
	items, err := st.Items(ctx, 1, now.Add(-time.Hour), notify.MaxPerPerson)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("%d notices, want the merge and one looser change: %+v", len(items), items)
	}
}

// The Looser notice for the admin bypass leads to the code host's rules
// page, where the bypass is shown and taken out, as an absolute link.
func TestSettingSavedLooserBypassLinksToHostRules(t *testing.T) {
	_, app, h, _ := signedInMergeSite(t)
	st := notify.NewMemory()
	app.Notify = st
	app.App = nil
	ctx := context.Background()
	now := time.Date(2026, 11, 20, 15, 2, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	_ = st.SeeRepo(ctx, notify.Viewer{Person: 1, Login: "octo", Repo: "acme/app", Access: "admin", Seen: now})
	app.addSettingChanged("acme/app", "dev", []settingMove{{name: adminBypassName, was: "no", now: "yes", looser: true}}, false)
	items, err := notify.List(ctx, st, 1, 100, now)
	if err != nil || len(items) != 1 {
		t.Fatalf("items %+v, %v", items, err)
	}
	if got, want := items[0].Link, "https://github.com/acme/app/settings/rules"; got != want {
		t.Fatalf("link %q, want %q", got, want)
	}
}

// Each choice that lets Mergepace write to the repository is named, and is
// looser when it is turned on.
func TestSettingMovesNameTheSwitches(t *testing.T) {
	t.Parallel()
	base := config.Default()
	off := settings.From("acme/app", base)
	on := off
	on.RerunStopped, on.RerunFlaky, on.FlakyIssues, on.OpenPulls = true, true, true, true
	moves := settingMoves(off, on, base)
	if len(moves) != 4 {
		t.Fatalf("moves: %+v", moves)
	}
	for _, m := range moves {
		if !m.looser || m.name == "other settings" {
			t.Errorf("%+v", m)
		}
	}
	for _, m := range settingMoves(on, off, base) {
		if m.looser {
			t.Errorf("turning it off is looser: %+v", m)
		}
	}
}
