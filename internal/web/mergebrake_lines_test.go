package web

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// A page read (the Overview, the Rules tab) shows the stop but never
// saves it: the next merge decision does.
func TestPagesReadTheStopWithoutSaving(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	setBrake(t, app, 0, mergerule.StopUntilPerson)
	breakAfter(app, true, time.Minute, 0)
	after41 := regexp.MustCompile(`right after (<a href="[^"]*/pull/41">)?#41(</a>)? merged\.`)
	for _, page := range []string{"/r/acme/app/live", "/r/acme/app/rules"} {
		if _, b := get(t, c, srv.URL+page); !strings.Contains(b, "Mergepace stopped merging here") || !after41.MatchString(b) {
			t.Fatalf("%s: stop not shown: %s", page, b)
		}
		if st, _ := app.Settings.Get("acme/app"); st.MergeStop != nil {
			t.Fatalf("%s saved the stop: %+v", page, st.MergeStop)
		}
	}
	if stop, known := app.mergeStop("acme/app", policyOf(t, app, "acme/app")); !known || stop == nil {
		t.Fatalf("decision: %+v", stop)
	}
	if st, _ := app.Settings.Get("acme/app"); !st.MergeStop.On() {
		t.Fatal("the decision didn't save the stop")
	}
}

// The Overview's brake line: while saved settings load it says merges
// wait; with the cap reached it shows only when something waits.
func TestBrakeLineLoadingAndCap(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	app.SettingsReady = func() bool { return false }
	l := app.brakeLineFor(context.Background(), "acme/app")
	if l == nil || !strings.Contains(l.Before, "Saved settings are still loading") {
		t.Fatalf("loading: %+v", l)
	}
	app.SettingsReady = nil
	if l := app.brakeLineFor(context.Background(), "acme/app"); l != nil {
		t.Fatalf("nothing to say: %+v", l)
	}
}

// Every page drawn again from the rules form (Add, a preset, the "Looser:"
// lines) keeps the brake's picks, and "Use it" sent as a browser sends it
// (line breaks as CRLF) saves the picks shown.
func TestBrakePicksKeptOnEveryPage(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	setBrake(t, app, 100, mergerule.StopUntilPerson)
	_, page := get(t, c, srv.URL+"/r/acme/app/rules")
	for _, action := range []string{"add", "preset:" + mergerule.PresetNames[0]} {
		v := rulesForm()
		for k, vals := range brakeFields(t, page) {
			v[k] = vals
		}
		v.Set("action", action)
		_, b := sendMerge(t, c, srv.URL, v)
		got := brakeFields(t, b)
		if got.Get("max_per_hour") != "100" || got.Get("stop_after_break") != mergerule.StopUntilPerson {
			t.Fatalf("%s: brake picks %v", action, got)
		}
	}

	// Two lines looser at once, confirmed from the page as a browser would.
	setBrake(t, app, 5, mergerule.StopUntilPerson)
	v := rulesForm()
	v.Set("action", "save")
	v.Set("brake", "1")
	v.Set("max_per_hour", "60")
	v.Set("stop_after_break", mergerule.StopOff)
	resp, b := sendMerge(t, c, srv.URL, v)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(b, ">Use it</button>") {
		t.Fatalf("looser: %d %s", resp.StatusCode, b)
	}
	f := brakeFields(t, b)
	if !strings.Contains(f.Get("confirm"), "\r\n") || f.Get("stop_after_break") != mergerule.StopOff || f.Get("max_per_hour") != "60" {
		t.Fatalf("looser page fields: %q", f)
	}
	v = rulesForm()
	for k, vals := range f {
		v[k] = vals
	}
	v.Set("action", "confirm_looser")
	if resp, b := sendMerge(t, c, srv.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("Use it: %d %s", resp.StatusCode, b)
	}
	if got := policyOf(t, app, "acme/app"); got.MaxPerHour != 60 || got.StopAfterBreak != mergerule.StopOff {
		t.Fatalf("saved %+v", got)
	}
}

// #1292: a red that names a pull request and isn't a bad merge (a
// person's) is saved as checked with the stop, so after a restart, or on
// another server copy, it isn't decided again: by then the merge's event
// may be gone from the log, and deciding again would count it as an
// agent's (it can't be found). A red that is bad still starts a stop.
func TestNotBadIsSavedWithTheStop(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	setBrake(t, app, 0, mergerule.StopUntilGreen)    // the repository's own settings
	red := breakAfter(app, false, 10*time.Minute, 0) // a person's #41
	policy := policyOf(t, app, "acme/app")
	if stop, known := app.mergeStop("acme/app", policy); !known || stop != nil {
		t.Fatalf("a person's merge: %+v %v, want no stop", stop, known)
	}
	st, _ := app.Settings.Get("acme/app")
	if m := st.MergeStop; m.On() || !m.CheckedNotBad(red, 41) {
		t.Fatalf("saved %+v, want an ended record of the red checked at %v", m, red)
	}
	// A restart: nothing in memory, and #41's merge gone from the log.
	app.Events = &events.Log{}
	app.Events.Add(events.Event{At: red, Repo: "acme/app", Kind: events.MainRed, PR: 41, Detail: "bad0bad0bad0"})
	q := app.queue()
	q.mu.Lock()
	q.brakeLocked().bad.DeleteFunc(func(string) bool { return true })
	q.mu.Unlock()
	if stop, known := app.mergeStop("acme/app", policy); !known || stop != nil {
		t.Fatalf("after a restart: %+v, want the saved decision", stop)
	}
	// A newer red is decided: its merge can't be found, so it stops (fail
	// closed), and the stop holds.
	app.Events.Add(events.Event{At: red.Add(time.Minute), Repo: "acme/app", Kind: events.MainRed, PR: 44, Detail: "bad1bad1bad1"})
	if stop, known := app.mergeStop("acme/app", policy); !known || stop == nil || stop.PR != 44 {
		t.Fatalf("a newer red: %+v, want a stop after #44", stop)
	}
	if st, _ := app.Settings.Get("acme/app"); !st.MergeStop.On() || st.MergeStop.PR != 44 {
		t.Fatalf("saved %+v, want the stop after #44", st.MergeStop)
	}
}

// #1295: a person's merge and then red main, in a repository with no
// saved settings, writes it none: it keeps following the server's
// settings, and the "not bad" stays in this copy's memory.
func TestNotBadWritesNoSettingsRow(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	breakAfter(app, false, 10*time.Minute, 0) // a person's #41
	policy := policyOf(t, app, "acme/app")
	for _, read := range []func(string, mergerule.Policy) (*settings.MergeStop, bool){app.mergeStopShown, app.mergeStop} {
		if stop, known := read("acme/app", policy); !known || stop != nil {
			t.Fatalf("a person's merge: %+v %v, want no stop", stop, known)
		}
	}
	if st, ok := app.Settings.Get("acme/app"); ok {
		t.Fatalf("saved %+v, want no settings for the repository", st)
	}
	// A stricter server setting still reaches it.
	app.Settings.Base.Merge.MaxPerHour = 1
	if got := app.Settings.Config("acme/app").Merge.MaxPerHour; got != 1 {
		t.Fatalf("max per hour %d, want the server's 1", got)
	}
}

// A stop that is on keeps holding when a newer red isn't bad: the check
// is saved on it, and it stays on.
func TestNotBadKeptOnAStopThatHolds(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	setBrake(t, app, 0, mergerule.StopUntilPerson)
	red := breakAfter(app, true, 10*time.Minute, 0) // an agent's #41: a stop
	policy := policyOf(t, app, "acme/app")
	if stop, _ := app.mergeStop("acme/app", policy); stop == nil {
		t.Fatal("no stop after an agent's merge")
	}
	later := red.Add(20 * time.Minute)
	app.Events.Add(events.Event{At: later.Add(-5 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 45, Detail: "person fix"})
	app.Events.Add(events.Event{At: later, Repo: "acme/app", Kind: events.MainRed, PR: 45, Detail: "bad2bad2bad2"})
	if stop, _ := app.mergeStop("acme/app", policy); stop == nil || stop.PR != 41 {
		t.Fatalf("stop %+v, want the stop after #41 still on", stop)
	}
	if st, _ := app.Settings.Get("acme/app"); !st.MergeStop.On() || !st.MergeStop.CheckedNotBad(later, 45) {
		t.Fatalf("saved %+v, want the stop on with #45's red checked", st.MergeStop)
	}
}
