package web

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/stuck"
)

// stuckPRLine is a Stuck now line of kind about pull request 42.
func stuckPRLine(kind string) stuckLine {
	return stuckLine{Item: stuck.Item{Kind: kind, Ref: "PR #42", Since: time.Now(), Why: "Changes were asked on PR #42 2 h ago, and nothing has been pushed since.", Fix: "Start a builder."},
		URL: "https://github.com/acme/app/pull/42"}
}

// The button follows Stuck now's own items: requested changes nobody is
// fixing, a draft nobody works on and checks nobody reports get it;
// requested changes a builder answered (it waits for a second review) don't.
func TestStartBuilderOnStuckItems(t *testing.T) {
	t.Parallel()
	now := time.Now()
	items := stuck.Find(stuck.Facts{Now: now, PRs: []stuck.PR{
		{Number: 42, HeadPushed: now.Add(-5 * time.Hour), ChangesAsked: now.Add(-4 * time.Hour), Tests: stuck.TestsPassing},
		{Number: 43, Draft: true, HeadPushed: now.Add(-9 * time.Hour), AbandonedSince: now.Add(-5 * time.Hour)},
	}})
	got := map[string]int{}
	for _, it := range items {
		got[it.Kind] = stuckLine{Item: it}.startBuilderPR()
	}
	if got[stuck.ChangesNotFixed] != 42 || got[stuck.AbandonedDraft] != 43 {
		t.Errorf("buttons by kind = %v (items %+v), want #42's changes and #43's draft", got, items)
	}
	answered := stuckPRLine(stuck.ChangesNotFixed)
	answered.Why = "#42's builder answered the review without pushing a change: it waits for a second review of the same commit, not for a builder."
	if n := answered.startBuilderPR(); n != 0 {
		t.Errorf("an answered request for changes gets the button (%d)", n)
	}
}

// startBuilderSite is heldSite (octo signed in with permission perm) that
// starts agents: one builder connection, the kicks counted, and Today's
// cards showing line.
// wantPressRefused presses "Start an agent" on #42 stuck as kind, with the
// given access, and fails unless the press is refused and nothing is asked
// or started.
func wantPressRefused(t *testing.T, perm, kind string) {
	t.Helper()
	app, _, kicks, press := startBuilderSite(t, perm, stuckPRLine(kind))
	if body := press(url.Values{"pr": {"42"}}); !strings.Contains(body, startBuilderRefused) {
		t.Errorf("not refused:\n%s", body)
	}
	if len(asks(app)) != 0 || kicks() != 0 {
		t.Errorf("refused press started: %d asks, %d kicks", len(asks(app)), kicks())
	}
}

func startBuilderSite(t *testing.T, perm string, line stuckLine) (app *Server, db *fakeLaunchers, kicks func() int, press func(v url.Values) string) {
	t.Helper()
	app, db, kicks, press, _ = startBuilderSiteLive(t, perm, line)
	return app, db, kicks, press
}

// startBuilderSiteLive is startBuilderSite with live, which reads Today's
// live part as octo sees it.
func startBuilderSiteLive(t *testing.T, perm string, line stuckLine) (app *Server, db *fakeLaunchers, kicks func() int, press func(v url.Values) string, live func() string) {
	t.Helper()
	srv, app, c, _ := heldSite(t, perm)
	db = &fakeLaunchers{saved: map[string]launcher.Launcher{
		"l-1": {ID: "l-1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder},
	}}
	app.Launch.Store = db
	var mu sync.Mutex
	n := 0
	app.Launch.Kick = func(string) { mu.Lock(); n++; mu.Unlock() }
	kicks = func() int { mu.Lock(); defer mu.Unlock(); return n }
	seedLive(app, "acme/app", true, time.Now(), liveData{Repo: "acme/app", Stuck: []stuckLine{line}}, false)
	press = func(v url.Values) string {
		t.Helper()
		code, _, body := postHX(t, c, srv.URL, "/r/acme/app"+startBuilderPath, v)
		if code != http.StatusOK {
			t.Fatalf("press = %d:\n%s", code, body)
		}
		return html.UnescapeString(body)
	}
	live = func() string {
		t.Helper()
		_, body := get(t, c, srv.URL+"/r/acme/app/live")
		return html.UnescapeString(body)
	}
	return app, db, kicks, press, live
}

// asks are the builder_asked events kept for acme/app.
func asks(app *Server) []events.Event {
	var out []events.Event
	for _, e := range app.Events.KeptLonger("acme/app") {
		if e.Kind == events.BuilderAsked {
			out = append(out, e)
		}
	}
	return out
}

// #5721: an admin's press on a stuck agent pull request saves one ask, with
// who, kicks the dispatcher, and the row says a builder is starting; a
// second press while that ask waits starts nothing.
func TestStartBuilderPress(t *testing.T) {
	t.Parallel()
	app, _, kicks, press := startBuilderSite(t, "admin", stuckPRLine(stuck.ChecksMissing))
	body := press(url.Values{"pr": {"42"}})
	if !strings.Contains(body, startBuilderNote(42)) {
		t.Errorf("the answer doesn't say a builder is starting:\n%s", body)
	}
	got := asks(app)
	if len(got) != 1 || got[0].PR != 42 || got[0].Agent != "octo" {
		t.Fatalf("asks = %+v, want one for #42 by octo", got)
	}
	if kicks() != 1 {
		t.Errorf("%d kicks, want 1", kicks())
	}
	// The press reads the cards again behind its answer; this site's fakes
	// have no stuck pull request, so that read would drop #42's row. Let it
	// end, then put the row back as a real read shows it: still stuck, as
	// nothing was pushed.
	app.WaitLiveReads()
	seedLive(app, "acme/app", true, time.Now(), liveData{Repo: "acme/app", Stuck: []stuckLine{stuckPRLine(stuck.ChecksMissing)}}, false)
	body = press(url.Values{"pr": {"42"}})
	if !strings.Contains(body, "A builder for #42 already started") {
		t.Errorf("a second press doesn't say the run already started:\n%s", body)
	}
	if len(asks(app)) != 1 || kicks() != 1 {
		t.Errorf("a second press asked again: %d asks, %d kicks", len(asks(app)), kicks())
	}
}

// What a press did stays on the row after Today is read again: the row says
// so, with no button, while the ask waits and while its builder works. Once
// that run ended the button is back.
func TestStartBuilderStaysPressed(t *testing.T) {
	t.Parallel()
	app, db, _, press, live := startBuilderSiteLive(t, "admin", stuckPRLine(stuck.ChecksMissing))
	press(url.Values{"pr": {"42"}})
	app.WaitLiveReads()
	// A real read finds #42 still stuck: nothing was pushed yet.
	seedLive(app, "acme/app", true, time.Now(), liveData{Repo: "acme/app", Stuck: []stuckLine{stuckPRLine(stuck.ChecksMissing)}}, false)
	check := func(when, note string, button bool) {
		t.Helper()
		body := live()
		if note != "" && !strings.Contains(body, note) {
			t.Errorf("%s: the row doesn't say %q:\n%s", when, note, body)
		}
		if got := strings.Contains(body, startBuilderLabel); got != button {
			t.Errorf("%s: button shown %v, want %v", when, got, button)
		}
	}
	check("the ask waits", startBuilderNote(42), false)
	now := time.Now()
	db.mu.Lock()
	db.starts = []launcher.Start{{ID: "s-1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: string(dispatch.RuleChecks), PR: 42, At: now}}
	db.mu.Unlock()
	check("its builder works", startBuilderGoingNote(42), false)
	db.mu.Lock()
	db.starts[0].Ended = now
	db.mu.Unlock()
	check("its run ended", "", true)
}

// While the builder an ask started is still going, a press starts nothing;
// once its run ended, a press counts again.
func TestStartBuilderOnePerRun(t *testing.T) {
	t.Parallel()
	app, db, _, press := startBuilderSite(t, "admin", stuckPRLine(stuck.AbandonedDraft))
	now := time.Now()
	db.starts = []launcher.Start{{ID: "s-1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: string(dispatch.RuleConflict), PR: 42, At: now.Add(-time.Minute)}}
	if body := press(url.Values{"pr": {"42"}}); !strings.Contains(body, "A builder for #42 already started") {
		t.Errorf("a press while a builder starts for it doesn't refuse:\n%s", body)
	}
	db.mu.Lock()
	db.starts[0].Ended = now
	db.mu.Unlock()
	if body := press(url.Values{"pr": {"42"}}); !strings.Contains(body, startBuilderNote(42)) || len(asks(app)) != 1 {
		t.Errorf("a press after the run ended didn't ask (%d asks):\n%s", len(asks(app)), body)
	}
}

// Nobody but an admin may press it, and a refused press saves nothing and
// starts nothing: someone with write access, an agent's call, a pull
// request no longer stuck that way, the day's starts used up, "Most agents
// at once" reached.
func TestStartBuilderRefused(t *testing.T) {
	t.Parallel()
	t.Run("write access only", func(t *testing.T) {
		t.Parallel()
		wantPressRefused(t, "write", stuck.ChangesNotFixed)
	})
	t.Run("an agent's call", func(t *testing.T) {
		t.Parallel()
		app, _, kicks, _ := startBuilderSite(t, "admin", stuckPRLine(stuck.ChangesNotFixed))
		srv := app.Handler()
		req, _ := http.NewRequest(http.MethodPost, "/r/acme/app"+startBuilderPath, strings.NewReader("pr=42"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Authorization", "Bearer mpt_x")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, req)
		if (w.Code != http.StatusForbidden && w.Code != http.StatusUnauthorized) || len(asks(app)) != 0 || kicks() != 0 {
			t.Errorf("an agent's call = %d, %d asks, %d kicks: want it refused and nothing asked", w.Code, len(asks(app)), kicks())
		}
	})
	t.Run("not stuck that way", func(t *testing.T) {
		t.Parallel()
		app, _, kicks, press := startBuilderSite(t, "admin", stuckPRLine(stuck.MergeConflict))
		if body := press(url.Values{"pr": {"42"}}); !strings.Contains(body, "#42 doesn't wait for a builder any more") {
			t.Errorf("not refused:\n%s", body)
		}
		if len(asks(app)) != 0 || kicks() != 0 {
			t.Errorf("refused press asked")
		}
	})
	t.Run("no pull request", func(t *testing.T) {
		t.Parallel()
		app, _, _, press := startBuilderSite(t, "admin", stuckPRLine(stuck.ChecksMissing))
		if body := press(url.Values{"pr": {"x"}}); !strings.Contains(body, startBuilderNoPR) || len(asks(app)) != 0 {
			t.Errorf("not refused:\n%s", body)
		}
	})
	t.Run("starts used up", func(t *testing.T) {
		t.Parallel()
		app, db, kicks, press := startBuilderSite(t, "admin", stuckPRLine(stuck.ChecksMissing))
		app.Settings.Base.Pace.DailyStarts = 1
		app.Router.Config.Pace.DailyStarts = 1
		db.starts = []launcher.Start{{ID: "s-9", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: string(dispatch.RuleNewWork), Task: "#50", At: time.Now().Add(-time.Hour), Ended: time.Now()}}
		if body := press(url.Values{"pr": {"42"}}); !strings.Contains(body, "No more agent starts today: 1 of 1 used.") {
			t.Errorf("not refused for the budget:\n%s", body)
		}
		if len(asks(app)) != 0 || kicks() != 0 {
			t.Errorf("refused press asked")
		}
	})
	t.Run("most agents at once", func(t *testing.T) {
		t.Parallel()
		app, _, kicks, press := startBuilderSite(t, "admin", stuckPRLine(stuck.ChecksMissing))
		app.Settings.Base.Pace.MaxAgents = 1
		app.Router.Config.Pace.MaxAgents = 1
		app.Router.Leases.Grant("acme/app", "octo/builder-a", "#50", []string{"a.go"}, time.Hour, time.Now())
		if body := press(url.Values{"pr": {"42"}}); !strings.Contains(body, "1 agent is working in acme/app, as many as “Agents at once” allows") {
			t.Errorf("not refused for Most agents at once:\n%s", body)
		}
		if len(asks(app)) != 0 || kicks() != 0 {
			t.Errorf("refused press asked")
		}
	})
}

// Only an admin sees the button, and only on a server that starts agents.
func TestStartBuilderShownToAdminsOnly(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		perm    string
		noStore bool
		want    bool
	}{
		{perm: "admin", want: true},
		{perm: "write"},
		{perm: "admin", noStore: true},
	} {
		app, _, _, _, live := startBuilderSiteLive(t, c.perm, stuckPRLine(stuck.ChecksMissing))
		if c.noStore {
			app.Launch.Store = nil
		}
		body := live()
		if !strings.Contains(body, "Run the checks on #42") {
			t.Fatalf("%+v: Today doesn't show the stuck pull request:\n%s", c, body)
		}
		if got := strings.Contains(body, startBuilderLabel); got != c.want {
			t.Errorf("%+v: button shown %v, want %v", c, got, c.want)
		}
	}
	// The rows: the button, with "Open it" as the quiet one, only where
	// the viewer may press it and only on the kinds it moves.
	for _, c := range []struct {
		line stuckLine
		can  bool
		want bool
	}{
		{stuckPRLine(stuck.AbandonedDraft), true, true},
		{stuckPRLine(stuck.ChangesNotFixed), true, true},
		{stuckPRLine(stuck.ChecksMissing), true, true},
		{stuckPRLine(stuck.ChecksMissing), false, false},
		{stuckPRLine(stuck.MergeConflict), true, false},
		{stuckPRLine(stuck.FailingNotFixed), true, false},
		{func() stuckLine { l := stuckPRLine(stuck.ChangesNotFixed); l.SetAside, l.Rounds = "#40", 3; return l }(), true, false},
		{func() stuckLine { l := stuckPRLine(stuck.ChecksMissing); l.Note = startBuilderNote(42); return l }(), true, false},
	} {
		d := liveData{Repo: "acme/app", CanStartBuilder: c.can, CanHandOut: true, Stuck: []stuckLine{c.line}}
		r := d.stuckRow(0, c.line)
		got := r.Action != nil && r.Action.Label == startBuilderLabel
		if got != c.want {
			t.Errorf("%s (set aside %q, may press %v): button %v, want %v (%+v)", c.line.Kind, c.line.SetAside, c.can, got, c.want, r.Action)
		}
		if got && (r.Action.Post != "/r/acme/app"+startBuilderPath || len(r.Action.Fields) != 1 || r.Action.Fields[0] != (uiField{Name: "pr", Value: "42"}) ||
			len(r.Also) == 0 || r.Also[0].Label != "Open it") {
			t.Errorf("%s: button %+v, also %+v: want it to post pr 42, with Open it", c.line.Kind, r.Action, r.Also)
		}
		if c.line.Note != "" && (r.Note == nil || r.Note.Text != c.line.Note) {
			t.Errorf("a pressed row doesn't say so: %+v", r.Note)
		}
	}
}

// #927: a press for a pull request no builder may own is refused with the
// reason; one a builder may own, or not in the list, goes on.
func TestStartBuilderNotOwned(t *testing.T) {
	t.Parallel()
	open := []codehost.Change{{Number: 7}, {Number: 8}}
	no := func(codehost.Change) bool { return false }
	yes := func(codehost.Change) bool { return true }
	if got := startBuilderNotOwned(open, 7, no); got != dispatch.NotOwnedBotWhy(7) {
		t.Errorf("refused press says %q", got)
	}
	if got := startBuilderNotOwned(open, 7, yes); got != "" {
		t.Errorf("a pull request a builder may own is refused: %q", got)
	}
	if got := startBuilderNotOwned(open, 9, no); got != "" {
		t.Errorf("a pull request not in the list is refused: %q", got)
	}
}
