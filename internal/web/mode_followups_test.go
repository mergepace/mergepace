package web

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
)

// A "would have" that stays true (such as fixing main, which has no head)
// is recorded again the next day, not once per server run (#1158).
func TestWouldHaveAgainNextDay(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	var mu sync.Mutex
	now := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	app.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	at := func(t time.Time) {
		mu.Lock()
		now = t
		mu.Unlock()
	}
	fix := dispatch.StartRequest{Role: dispatch.RoleBuilder, Rule: dispatch.RuleFixMain}
	steps := []struct {
		at   time.Time
		want int
	}{
		{time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC), 1},
		{time.Date(2026, 11, 1, 23, 55, 0, 0, time.UTC), 1}, // same day
		// just after midnight, less than 24 hours after the first: a new day
		{time.Date(2026, 11, 2, 0, 5, 0, 0, time.UTC), 2},
		{time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC), 2},
		{time.Date(2026, 11, 2, 23, 55, 0, 0, time.UTC), 2},
		{time.Date(2026, 11, 3, 0, 5, 0, 0, time.UTC), 3},
	}
	for _, st := range steps {
		at(st.at)
		app.wouldStart(context.Background(), "acme/app", fix)
		app.wouldStart(context.Background(), "acme/app", fix)
		if evs := kindEvents(app, events.WouldHave); len(evs) != st.want {
			t.Fatalf("at %s: %d events, want %d", st.at.Format(time.RFC3339), len(evs), st.want)
		}
	}
}

// While the repository's ID can't be read, an admin can still pick a
// stricter mode (on the page too); a looser one stays refused (#1158).
func TestStricterModeWhileIDUnknown(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	setModeForTest(t, app, "acme/app", settings.ModeFull)
	withRepoIDs(app, &repoIDHost{}) // no ID can be read
	if _, known := app.modeOf("acme/app"); known {
		t.Fatal("the mode is known while the ID can't be read")
	}
	v := app.modeViewFor("acme/app", true)
	if !v.CanEdit || len(v.Choices) != 2 || v.Choices[0].Value != settings.ModeWatch || v.Choices[1].Value != settings.ModeHandOut {
		t.Fatalf("page while the ID can't be read: %+v", v)
	}
	if v := app.modeViewFor("acme/app", false); v.CanEdit {
		t.Fatal("someone who isn't an admin may pick a mode")
	}
	changed, err := app.setMode(context.Background(), "acme/app", heldBy{login: "octo"}, settings.ModeHandOut, "")
	if err != nil || !changed {
		t.Fatalf("stricter refused: %v", err)
	}
	if got := app.Settings.For("acme/app").ModeNow(); got != settings.ModeHandOut {
		t.Fatalf("mode %s, want Hand out work", got)
	}
	// "Saved." names the mode picked, not the Watch only held meanwhile.
	if v := app.modeViewFor("acme/app", true); v.Name != settings.ModeName(settings.ModeHandOut) {
		t.Fatalf("after picking Hand out work the page names %q", v.Name)
	}
	var me *modeErr
	if _, err := app.setMode(context.Background(), "acme/app", heldBy{login: "octo"}, settings.ModeFull, ""); !errors.As(err, &me) ||
		me.code != http.StatusServiceUnavailable || !strings.Contains(me.msg, "only a stricter mode") {
		t.Fatalf("looser while the ID can't be read: %v", err)
	}
	if got := app.Settings.For("acme/app").ModeNow(); got != settings.ModeHandOut {
		t.Fatalf("mode %s after a looser pick", got)
	}
	// Only Watch only is stricter now.
	if v := app.modeViewFor("acme/app", true); !v.CanEdit || len(v.Choices) != 1 || v.Choices[0].Value != settings.ModeWatch {
		t.Fatalf("page after Hand out work: %+v", v)
	}
}

// While the repository's ID can't be read, the Rules page says why only the
// stricter modes are offered, and "Saved." names the mode picked without
// saying Mergepace works in it yet (#1316).
func TestModeCardWhileIDUnknown(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	setModeForTest(t, app, "acme/app", settings.ModeFull)
	withRepoIDs(app, &repoIDHost{}) // no ID can be read
	render := func(v *modeView) string {
		t.Helper()
		var out bytes.Buffer
		if err := app.pageTemplates("rules").ExecuteTemplate(&out, "merge-form", pageData{Repo: "acme/app", Merge: &mergeForm{Repo: "acme/app", Mode: v}}); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	v := app.modeViewFor("acme/app", true)
	if !v.StricterOnly {
		t.Fatalf("only the stricter modes are offered, but StricterOnly is false: %+v", v)
	}
	if b := render(v); !strings.Contains(b, "only the modes stricter than the one saved can be picked") {
		t.Fatalf("the page doesn't say why only stricter modes are offered:\n%s", b)
	}
	if b := render(app.modeViewFor("acme/app", false)); strings.Contains(b, "stricter than the one saved") {
		t.Fatalf("someone who can't pick is told about picking:\n%s", b)
	}
	if _, err := app.setMode(context.Background(), "acme/app", heldBy{login: "octo"}, settings.ModeHandOut, ""); err != nil {
		t.Fatal(err)
	}
	v = app.modeViewFor("acme/app", true)
	v.Saved = true
	b := render(v)
	if !strings.Contains(b, "Saved: Hand out work.") || strings.Contains(b, "now works in") {
		t.Fatalf("after picking Hand out work while the ID can't be read:\n%s", b)
	}
	// Known: "Saved." says Mergepace now works in it.
	v = &modeView{Repo: "acme/app", Mode: settings.ModeHandOut, Name: settings.ModeName(settings.ModeHandOut), Known: true, Saved: true}
	if b := render(v); !strings.Contains(b, "Saved. Mergepace now works in Hand out work.") || strings.Contains(b, "stricter than the one saved") {
		t.Fatalf("Saved line once known:\n%s", b)
	}
}

// A launcher's Test in Watch only says Mergepace is only watching and that
// an admin turns it on on the Merging page, even with starts paused too; a
// pause of everything is named first (#1158).
func TestLauncherTestInWatchOnly(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	_, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Mode, st.StartsPaused = settings.ModeWatch, true })
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	if app.testAllowed(w, "acme/app") {
		t.Fatal("Test allowed in Watch only")
	}
	body := w.Body.String()
	if w.Code != http.StatusConflict || !strings.Contains(body, "only watching acme/app") || !strings.Contains(body, "Merging page") ||
		strings.Contains(body, "Resume all starts") {
		t.Fatalf("Test in Watch only: %d %s", w.Code, body)
	}
	if _, code := app.StartsHold("acme/app"); code != dispatch.HoldWatchOnly {
		t.Fatalf("StartsHold's code in Watch only: %q", code)
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.Paused = &settings.Pause{By: "octo", Since: time.Now()}
	}); err != nil {
		t.Fatal(err)
	}
	if _, code := app.StartsHold("acme/app"); code != dispatch.HoldPaused {
		t.Fatalf("a pause of everything: StartsHold's code %q", code)
	}
}

// The launchers list tells Watch only apart from a pause: starts_held is
// watch_only or paused, and left out when nothing holds the starts (#1158).
func TestStartsHeldTellsWatchFromPause(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	held := func() string {
		return app.budgetOf(context.Background(), "acme/app", nil, []launcher.Start(nil)).StartsHeld
	}
	if got := held(); got != "" {
		t.Fatalf("Full: starts_held %q", got)
	}
	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	if got := held(); got != string(dispatch.HoldWatchOnly) {
		t.Fatalf("Watch only: starts_held %q", got)
	}
	setModeForTest(t, app, "acme/app", settings.ModeFull)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.StartsPaused = true }); err != nil {
		t.Fatal(err)
	}
	if got := held(); got != string(dispatch.HoldPaused) {
		t.Fatalf("starts paused: starts_held %q", got)
	}
}

// StartsHold gives StartsPausedWhy's words and the hold's code from one
// read, in each state: nothing held, Watch only, starts paused, everything
// paused (named before Watch only), saved settings still loading and the
// repository's ID unreadable (both fail closed: paused, never Watch only).
func TestStartsHoldWordsAndCode(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	check := func(state string, want dispatch.HoldCode, words string) {
		t.Helper()
		why, code := app.StartsHold("acme/app")
		if why != app.StartsPausedWhy("acme/app") || code != want || (why == "") != (code == "") || !strings.Contains(why, words) {
			t.Fatalf("%s: %q %q; want StartsPausedWhy's words (%q) with %q and %q", state, why, code, app.StartsPausedWhy("acme/app"), words, want)
		}
	}
	check("Full", "", "")
	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	check("Watch only", dispatch.HoldWatchOnly, "only watching")
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.Paused = &settings.Pause{By: "octo", Since: time.Now()}
	}); err != nil {
		t.Fatal(err)
	}
	check("everything paused in Watch only", dispatch.HoldPaused, "Everything is paused")
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.Paused, st.Mode, st.StartsPaused = nil, settings.ModeFull, true
	}); err != nil {
		t.Fatal(err)
	}
	check("starts paused", dispatch.HoldPaused, "Starting agents is paused")
	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	app.SettingsReady = func() bool { return false }
	check("settings loading in Watch only", dispatch.HoldPaused, "still loading")
	app.SettingsReady = nil
	withRepoIDs(app, &repoIDHost{}) // no ID can be read
	check("ID unreadable in Watch only", dispatch.HoldPaused, "No agents start")
}

// Watch only's sweep doesn't read CI again (#1158): only a start Mergepace
// makes needs that, and the sweep looks at up to watchSweepRepos
// repositories every few minutes. It still records what it would start.
func TestWatchSweepReadsNoCI(t *testing.T) {
	t.Parallel()

	h := failingHeads(t, 2)
	h.app.watchRepo(context.Background(), "acme/app")
	if n := h.read("ci"); n != 0 {
		t.Fatalf("the sweep read CI %d times", n)
	}
	if evs := kindEvents(h.app, events.WouldHave); len(evs) == 0 {
		t.Fatal("the sweep recorded nothing it would start")
	}
}

// Watch only acts on nothing: its sweep doesn't release a silent start's
// claim, which the dispatcher's run would release in Full (#1316).
func TestWatchSweepKeepsSilentStartClaims(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.app.Settings = &settings.Store{Base: h.app.Config}
	setModeForTest(t, h.app, "acme/app", settings.ModeWatch)
	h.set(func() { h.pulls = []string{agentPull(5, "h5", -10*time.Minute)} })
	h.leases.OnEvent = h.app.ClaimEvent
	l, err := h.leases.Grant("acme/app", "alex/builder-s-7f3c01a9", "claude/5-x", []string{"x.go"}, 2*time.Hour, dispatchNow.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	h.app.Events.Add(events.Event{At: dispatchNow.Add(-30 * time.Minute), Repo: "acme/app", Kind: events.PRPushed, PR: 5, Detail: "h5"})
	h.app.watchRepo(context.Background(), "acme/app")
	if _, ok := h.leases.Get(l.ID, dispatchNow); !ok {
		t.Fatal("Watch only's sweep released a silent start's claim")
	}
	if got := kindEvents(h.app, events.ClaimReleased); len(got) != 0 {
		t.Fatalf("claim_released events in Watch only: %+v", got)
	}
	// Turned on, the same claim ends at the next read.
	setModeForTest(t, h.app, "acme/app", settings.ModeFull)
	h.facts(t)
	if _, ok := h.leases.Get(l.ID, dispatchNow); ok {
		t.Fatal("in Full the silent start's claim is kept")
	}
}
