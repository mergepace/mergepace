package web

import (
	"html"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/weekrows"
)

// newestFirst turns events given oldest first into KeptLonger's order.
func newestFirst(list ...events.Event) []events.Event {
	out := make([]events.Event, 0, len(list))
	for i := len(list) - 1; i >= 0; i-- {
		out = append(out, list[i])
	}
	return out
}

// wouldHaveRow is one expected row of the section: its text and what
// happened after.
type wouldHaveRow struct{ text, then string }

// wantWouldHaveRows fails the test unless v's rows are exactly want.
func wantWouldHaveRows(t *testing.T, v *wouldHaveView, want []wouldHaveRow) {
	t.Helper()
	if len(v.Rows) != len(want) {
		t.Fatalf("rows %+v", v.Rows)
	}
	for i, w := range want {
		if v.Rows[i].Text != w.text || v.Rows[i].Then != w.then {
			t.Errorf("row %d: %q; %q, want %q; %q", i, v.Rows[i].Text, v.Rows[i].Then, w.text, w.then)
		}
	}
}

// The section compares each decision with what happened, counts each pull
// request's merge once (from the first time it would have merged), and
// totals the merges, those merged too and the time saved.
func TestWouldHaveComparesWithWhatHappened(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	at := func(h float64) time.Time { return now.Add(time.Duration(h * float64(time.Hour))) }
	kept := newestFirst(
		events.Event{At: at(-30), Kind: events.ModeChanged, Detail: "full watch_only"},
		events.Event{At: at(-20), Kind: events.WouldHave, PR: 12, Detail: "merged #12 (rule: Small changes)"},
		events.Event{At: at(-19), Kind: events.WouldHave, PR: 12, Detail: "merged #12 (rule: Small changes)"}, // the next day, again
		events.Event{At: at(-18), Kind: events.PRMerged, PR: 12, Detail: "agent claude/12-x merged_by:person"},
		events.Event{At: at(-17), Kind: events.PRMerged, PR: 22, Detail: "agent claude/22-x merged_by:agent"},
		events.Event{At: at(-16), Kind: events.WouldHave, PR: 22, Detail: "merged #22 (rule: Small changes)"}, // after the merge
		events.Event{At: at(-15), Kind: events.PRMerged, PR: 23, Detail: "agent claude/23-x"},                 // no mark: an older event
		events.Event{At: at(-14), Kind: events.WouldHave, PR: 23, Detail: "merged #23 (rule: Small changes)"},
		events.Event{At: at(-10), Kind: events.WouldHave, PR: 15, Detail: "held #15: tests failing"},
		events.Event{At: at(-9), Kind: events.PRMerged, PR: 15, Detail: "person fix merged_by:person"},
		events.Event{At: at(-8), Kind: events.MainRed, PR: 15, Detail: "abcdef123456"},
		events.Event{At: at(-6), Kind: events.WouldHave, PR: 20, Detail: "merged #20 (rule: Small changes)"},
		events.Event{At: at(-5), Kind: events.PRClosed, PR: 20},
		events.Event{At: at(-4), Kind: events.WouldHave, PR: 14, Detail: "started a reviewer for #14 (to review it)"},
		events.Event{At: at(-3), Kind: events.WouldHave, PR: 21, Detail: "merged #21 (rule: Small changes)"},
	)
	v := buildWouldHave(kept, settings.ModeWatch, now, 7)
	if v == nil || !v.Watching || !v.Ready {
		t.Fatalf("view %+v", v)
	}
	if v.Merges != 5 || v.Matched != 1 || v.Saved != 2 {
		t.Fatalf("totals: %d merges, %d matched, %.1f hours saved", v.Merges, v.Matched, v.Saved)
	}
	want := []wouldHaveRow{
		{"Would have merged #21 (rule: Small changes)", "not merged yet"},
		{"Would have started a reviewer for #14 (to review it)", ""},
		{"Would have merged #20 (rule: Small changes)", "it was closed without merging"},
		{"Would have held #15: tests failing", "a person merged it anyway and main broke"},
		{"Would have merged #23 (rule: Small changes)", `it was merged before this was recorded, so it isn't counted in "were merged too"`},
		{"Would have merged #22 (rule: Small changes)", `an agent merged it before this was recorded, so it isn't counted in "were merged too"`},
		{"Would have merged #12 (rule: Small changes)", "a person merged it at " + whenText(at(-18))},
	}
	wantWouldHaveRows(t, v, want)
	if !v.Rows[6].Match || !v.Rows[5].Match || !v.Rows[4].Match || !v.Rows[3].Miss || !v.Rows[2].Miss || v.Rows[0].Match || v.Rows[0].Miss {
		t.Errorf("marks %+v", v.Rows)
	}
	if v.Partial {
		t.Error("far fewer events than Mergepace keeps: nothing is missing")
	}

	// Only the period asked for counts.
	if v := buildWouldHave(kept, settings.ModeWatch, now, 0); v.Days != 7 {
		t.Fatalf("no period is 7 days: %d", v.Days)
	}
	short := buildWouldHave(kept, settings.ModeWatch, now.Add(3*24*time.Hour-5*time.Hour), 3) // from 5 hours before now
	if short.Merges != 1 || len(short.Rows) != 2 {
		t.Fatalf("3 days later, over 3 days: %+v", short)
	}
}

// The section shows in Watch only and for 7 days after leaving it, never
// otherwise; "Turn on" is filled only after 24 hours of watching.
func TestWouldHaveShownWhen(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	would := events.Event{At: now.Add(-time.Hour), Kind: events.WouldHave, PR: 3, Detail: "merged #3 (rule: x)"}
	if v := buildWouldHave(nil, settings.ModeFull, now, 7); v != nil {
		t.Fatalf("shown in Full with no Watch only before: %+v", v)
	}
	if v := buildWouldHave(newestFirst(events.Event{At: now.Add(-8 * 24 * time.Hour), Kind: events.ModeChanged, Detail: "watch_only full"}), settings.ModeFull, now, 7); v != nil {
		t.Fatalf("shown 8 days after leaving Watch only: %+v", v)
	}
	left := newestFirst(
		events.Event{At: now.Add(-3 * 24 * time.Hour), Kind: events.ModeChanged, Detail: "full watch_only"},
		would,
		events.Event{At: now.Add(-30 * time.Minute), Kind: events.ModeChanged, Detail: "watch_only hand_out_work"},
	)
	if v := buildWouldHave(left, settings.ModeHandOut, now, 7); v == nil || v.Watching || v.Ready || len(v.Rows) != 1 {
		t.Fatalf("after leaving Watch only: %+v", v)
	}
	// A look at Watch only that decided nothing to compare isn't shown
	// after: what merges once Mergepace works again isn't "anyway".
	glance := newestFirst(
		events.Event{At: now.Add(-61 * time.Minute), Kind: events.ModeChanged, Detail: "full watch_only"},
		events.Event{At: now.Add(-time.Hour), Kind: events.WouldHave, PR: 4, Detail: "held #4: tests failing"},
		events.Event{At: now.Add(-59 * time.Minute), Kind: events.ModeChanged, Detail: "watch_only full"},
		events.Event{At: now.Add(-50 * time.Minute), Kind: events.PRMerged, PR: 4, Detail: "agent claude/4-x merged_by:agent"},
	)
	if v := buildWouldHave(glance, settings.ModeFull, now, 7); v != nil {
		t.Fatalf("a minute of Watch only with nothing to compare: %+v", v)
	}
	if v := buildWouldHave(append(glance, would), settings.ModeFull, now, 7); v == nil || len(v.Rows) != 2 || v.Rows[1].Then != "it merged after Watch only ended" || v.Rows[1].Miss {
		t.Fatalf("a hold that merged after: %+v", v)
	}
	fresh := newestFirst(events.Event{At: now.Add(-2 * time.Hour), Kind: events.ModeChanged, Detail: "full watch_only"}, would)
	if v := buildWouldHave(fresh, settings.ModeWatch, now, 7); v == nil || v.Ready {
		t.Fatalf("2 hours of watching is ready: %+v", v)
	}
	// Watch only saved without a mode change kept: the data counts from
	// the first decision.
	if v := buildWouldHave(newestFirst(events.Event{At: now.Add(-25 * time.Hour), Kind: events.WouldHave, PR: 3, Detail: "merged #3 (rule: x)"}), settings.ModeWatch, now, 7); !v.Ready {
		t.Fatalf("25 hours of decisions isn't ready: %+v", v)
	}
	if v := buildWouldHave(nil, settings.ModeWatch, now, 7); v == nil || v.Ready || len(v.Rows) != 0 {
		t.Fatalf("nothing watched yet: %+v", v)
	}
	// As many events as are kept, starting inside the period: older ones
	// may be missing.
	full := []events.Event{}
	for i := 0; i < events.KeepLongerPerRepo; i++ {
		full = append(full, events.Event{At: now.Add(-time.Duration(i) * time.Minute), Kind: events.PRPushed, PR: 1})
	}
	if v := buildWouldHave(full, settings.ModeWatch, now, 7); !v.Partial {
		t.Fatal("a full list of events starting hours ago covers 7 days")
	}
}

// At most wouldHaveRows rows show, the newest; the totals count them all.
func TestWouldHaveRowsCapped(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	var list []events.Event
	for i := 1; i <= wouldHaveRows+5; i++ {
		list = append(list, events.Event{At: now.Add(time.Duration(i-100) * time.Minute), Kind: events.WouldHave, PR: i, Detail: "merged #" + strconv.Itoa(i) + " (rule: x)"})
	}
	v := buildWouldHave(newestFirst(list...), settings.ModeWatch, now, 7)
	if len(v.Rows) != wouldHaveRows || v.More != 5 || v.Merges != wouldHaveRows+5 || v.Rows[0].At != list[len(list)-1].At {
		t.Fatalf("%d rows, %d more, %d merges", len(v.Rows), v.More, v.Merges)
	}
}

// In Watch only a pull request the check would hold is recorded as "Would
// have held", once a day for the same head; one it would allow, or a
// draft, isn't.
func TestWouldHold(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	ans := mergeAnswer{Repo: "acme/app", PR: 15, Head: "abc"}
	app.wouldHold(ans, "tests are failing")
	app.wouldHold(ans, "tests are failing")
	allowed := ans
	allowed.PR, allowed.Allowed = 16, true
	app.wouldHold(allowed, "")
	draft := ans
	draft.PR, draft.Draft = 17, true
	app.wouldHold(draft, "tests are failing")
	braked := allowed
	braked.PR, braked.brake = 18, "Tests fail on main"
	app.wouldHold(braked, "tests fail on main")
	evs := kindEvents(app, events.WouldHave)
	if len(evs) != 2 || evs[0].Detail != "held #15: tests are failing" || evs[1].Detail != "held #18: tests fail on main" {
		t.Fatalf("would-have events %+v", evs)
	}
}

// setOctoPerm gives octo the permission perm on the code host and forgets the
// one kept. A visit's background read of it must be done first, or it could
// fill the cache again after it is cleared here.
func setOctoPerm(t *testing.T, app *Server, h *prHost, perm string) {
	t.Helper()
	settleBackground(t, app)
	h.mu.Lock()
	h.octo = perm
	h.mu.Unlock()
	app.permMu.Lock()
	app.perms = nil
	app.permMu.Unlock()
}

// The Report shows the section in Watch only, with "Turn on" for admins
// (filled after a day of watching), a link to the Rules page's mode, which
// shows "Looser:" first; people without admin access get no link; in
// Full it isn't there.
func TestReportWouldHaveSection(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	// The clock is set before the first visit: a visit's background read
	// reads app.Now, so the test moves the clock (add) instead of replacing it.
	// One fixed date for the app and the router, so no step reads the real
	// clock and midnight UTC can't fall inside the test.
	clk := newClock(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)).set(app)
	app.Router.Now = clk.now
	page := func() string {
		t.Helper()
		// A visit whose kept role ran out is drawn before the role is read
		// (TestReportWouldHaveRoleNotKept), and reads it behind the page: the
		// next visit has it, whichever came first.
		get(t, c, srv.URL+"/r/acme/app/report")
		settleBackground(t, app)
		_, b := getReport(t, c, srv.URL+"/r/acme/app/report")
		// The visit's background reads (repository ID, permission) finish
		// before the next step changes what they read.
		settleBackground(t, app)
		return b
	}
	setOctoPerm(t, app, h, "admin")
	if b := page(); strings.Contains(b, "What Mergepace would have done") {
		t.Fatalf("shown in Full:\n%s", b)
	}

	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	now := clk.now().UTC()
	app.Events.Add(events.Event{At: now.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.ModeChanged, Detail: "full watch_only"})
	app.wouldMerge(mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc"})
	b := page()
	for _, want := range []string{
		"What Mergepace would have done",
		"Would have merged #42 (rule: Everything else)",
		`<a class="button secondary" href="/r/acme/app/merging?open=who">Turn on</a>`,
	} {
		if !strings.Contains(b, want) {
			t.Errorf("Report without %s:\n%s", want, b)
		}
	}
	// #2982: the mode is changed on Rules only, so the Report posts nothing.
	if strings.Contains(b, `action="/r/acme/app/mode"`) {
		t.Errorf("the Report still changes the mode itself:\n%s", b)
	}

	// A day of watching: "Turn on" is the filled button.
	clk.add(23 * time.Hour)
	if b := page(); !strings.Contains(b, `<a class="button primary" href="/r/acme/app/merging?open=who">Turn on</a>`) {
		t.Errorf("no filled Turn on after a day:\n%s", b)
	}

	setOctoPerm(t, app, h, "write")
	if b := page(); strings.Contains(b, `href="/r/acme/app/merging?open=who">Turn on`) || !strings.Contains(b, "Only the repository's admins can turn Mergepace on.") {
		t.Errorf("write access sees Turn on:\n%s", b)
	}
}

// #1698: a panel opened after the kept role ran out (permTTL) is drawn without
// it. The section then says nothing about who can turn Mergepace on, never that
// an admin can't, and the panel asks for itself again: that answer knows.
func TestReportWouldHaveRoleNotKept(t *testing.T) {
	t.Parallel()

	const (
		section = "What Mergepace would have done"
		turnOn  = `href="/r/acme/app/merging?open=who">Turn on</a>`
		hint    = "Only the repository's admins can turn Mergepace on."
		part    = "/r/acme/app/report/part?days=7&full=1&panel=" + weekrows.Merged
	)
	for _, tc := range []struct{ perm, want, not string }{
		{"admin", turnOn, hint},
		{"write", hint, turnOn},
	} {
		t.Run(tc.perm, func(t *testing.T) {
			t.Parallel()
			srv, app, h, c := signedInMergeSite(t)
			clk := newClock(app.Now().UTC()).set(app)
			setOctoPerm(t, app, h, tc.perm)
			setModeForTest(t, app, "acme/app", settings.ModeWatch)
			j := readyJob(&replay.Report{DefaultBranch: "main"}) // read already: nothing else makes the panel ask again
			j.ID, j.Repo, j.Days, j.Started = "rj", "acme/app", 7, clk.now()
			app.mu.Lock()
			app.jobs[j.ID] = j
			app.mu.Unlock()
			get(t, c, srv.URL+"/r/acme/app/report")
			settleBackground(t, app)

			panel := srv.URL + "/r/acme/app/panel/" + weekrows.Merged + "?days=7"
			if _, b := getHX(t, c, panel); !strings.Contains(b, section) || !strings.Contains(b, tc.want) || strings.Contains(b, tc.not) {
				t.Fatalf("with the role kept, no %q:\n%s", tc.want, b)
			}
			settleBackground(t, app)

			clk.add(permTTL)
			_, b := getHX(t, c, panel)
			if !strings.Contains(b, section) || strings.Contains(b, hint) || strings.Contains(b, turnOn) {
				t.Errorf("with no role kept, the section is missing or says who can turn it on:\n%s", b)
			}
			if !strings.Contains(html.UnescapeString(b), `hx-get="`+part+`" hx-trigger="load"`) {
				t.Errorf("the panel drawn without the role doesn't ask again:\n%s", b)
			}
			if _, b := getHX(t, c, srv.URL+part); !strings.Contains(b, tc.want) || strings.Contains(b, tc.not) {
				t.Errorf("asked again, no %q:\n%s", tc.want, b)
			}
			settleBackground(t, app)
		})
	}
}

// A pr_merged event says who merged: an agent's account (the one that
// opened an agent pull request, one in agents.authors, or an app), or a
// person; the Report reads it back, and an event without the mark says
// only that it was merged.
func TestMergedByMark(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		who, author, account string
		want                 string
	}{
		{"agent", "bot-a", "BOT-A", "merged_by:agent"},
		{"agent", "bot-a", "octo", "merged_by:person"},
		{"agent", "bot-a", "bot-b", "merged_by:agent"}, // listed in agents.authors
		{"person", "octo", "octo", "merged_by:person"}, // a person merging their own
		{"person", "octo", "mergepace-app[bot]", "merged_by:agent"},
	} {
		if got := mergedByMark(tc.who, tc.author, tc.account, []string{"bot-b"}); got != tc.want {
			t.Errorf("%s pull request by %s merged by %s: %q, want %q", tc.who, tc.author, tc.account, got, tc.want)
		}
	}
	for detail, want := range map[string]string{
		"agent claude/1-x merged_by:person": "a person merged it",
		"person fix merged_by:agent":        "an agent merged it",
		"agent claude/1-x":                  "it was merged",
		"claude/1-x":                        "it was merged",
		"agent x merged_by:someone":         "it was merged",
		"":                                  "it was merged",
	} {
		if got := mergedWords(mergedByOf(detail)); got != want {
			t.Errorf("%q: %q, want %q", detail, got, want)
		}
	}
}
