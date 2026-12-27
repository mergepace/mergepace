package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// A merge followed by red main within 30 minutes stops merging; with the
// default (until_green) it goes on once main has been green 30 minutes.
// The stop is saved with the settings.
func TestStopAfterABadMerge(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	red := breakAfter(app, true, 10*time.Minute, 10*time.Minute)
	ans, _ := canMergeNow(t, app)
	if ans.Allowed || !strings.HasPrefix(ans.Why, "Mergepace stopped merging here: tests started failing on main") ||
		!strings.Contains(ans.Why, "right after #41 merged") || ans.Needs != "Mergepace merges again by itself once main has been green for 30 minutes. "+mergeYourself {
		t.Fatalf("stopped: %+v", ans)
	}
	// An answer leaves the browser: its time stays in UTC, as text (#1264).
	if !strings.Contains(ans.Why, " UTC)") || strings.Contains(ans.Why, "<time") {
		t.Fatalf("answer's time: %q", ans.Why)
	}
	st, ok := app.Settings.Get("acme/app")
	if !ok || !st.MergeStop.On() || st.MergeStop.PR != 41 || !st.MergeStop.Since.Equal(red) || st.MergeStop.GreenSince.IsZero() {
		t.Fatalf("saved stop: %+v", st.MergeStop)
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged while stopped: %v", got)
	}
	// The hold is saved as an event, so time to merge can leave its hours
	// out (#5623), once however often the stop is read.
	if got := holdEvents(app, events.MergeHoldStarted); len(got) != 1 || got[0].PR != 41 {
		t.Fatalf("hold start events: %+v", got)
	}
	if n := len(holdEvents(app, events.MergeHoldEnded)); n != 0 {
		t.Fatalf("%d hold end events while stopped", n)
	}
	// 30 minutes after main went green, merging goes on, and the same
	// break doesn't stop it again.
	app.Now = func() time.Time { return time.Now().Add(25 * time.Minute) }
	if ans, _ := canMergeNow(t, app); !ans.Allowed {
		t.Fatalf("green 35 minutes: %+v", ans)
	}
	if st, _ := app.Settings.Get("acme/app"); st.MergeStop == nil || st.MergeStop.On() || st.MergeStop.EndedBy != "" {
		t.Fatalf("ended stop: %+v", st.MergeStop)
	}
	if ans, _ := canMergeNow(t, app); !ans.Allowed {
		t.Fatalf("asked again: %+v", ans)
	}
	if got := holdEvents(app, events.MergeHoldEnded); len(got) != 1 || got[0].PR != 41 {
		t.Fatalf("hold end events: %+v", got)
	}
	if n := len(holdEvents(app, events.MergeHoldStarted)); n != 1 {
		t.Fatalf("%d hold start events after it ended", n)
	}
}

// merge.auto_revert on (#5306) changes nothing yet: a merge that breaks
// main stops merging as before, and Mergepace opens no revert pull request
// and pushes no branch. Part 2 of #1018 turns this on deliberately, and
// changes this test.
func TestAutoRevertDoesNothingYet(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	p := mergerule.Default()
	on := true
	p.AutoRevert = &on
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Merge = &p }); err != nil {
		t.Fatal(err)
	}
	if !policyOf(t, app, "acme/app").AutoRevertOn() {
		t.Fatal("auto-revert not on in force")
	}
	breakAfter(app, true, 10*time.Minute, 0)
	if ans, _ := canMergeNow(t, app); ans.Allowed || !strings.HasPrefix(ans.Why, "Mergepace stopped merging here") {
		t.Fatalf("not stopped: %+v", ans)
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, w := range h.writes {
		if strings.HasSuffix(w, "/pulls") || strings.Contains(w, "/git/") || strings.Contains(w, "/merges") {
			t.Errorf("auto-revert acted: %s", w)
		}
	}
}

// With until_person only a person ends the stop, however long main is
// green.
func TestStopUntilAPersonResumes(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	setBrake(t, app, 0, mergerule.StopUntilPerson)
	breakAfter(app, true, time.Minute, 40*time.Minute)
	ans, _ := canMergeNow(t, app)
	if ans.Allowed || ans.Needs != mergeYourself+" Mergepace's own merging stays stopped until an admin presses Resume merging on the Merging page." {
		t.Fatalf("stopped: %+v", ans)
	}
	// What the answer tells people to do works: the stop holds only
	// Mergepace's merges, so the merge rules check people merge by passes.
	app.runCheck(context.Background(), "acme/app", 42, 0)
	h.mu.Lock()
	posted := append([]string(nil), h.posted...)
	h.mu.Unlock()
	if len(posted) == 0 || !strings.Contains(posted[len(posted)-1], " success ") {
		t.Fatalf("check during the stop: %v", posted)
	}
	if got := merges(h); len(got) != 0 {
		t.Fatalf("Mergepace merged while stopped: %v", got)
	}
	stoppedBy := 0
	if stop, _ := app.mergeStop("acme/app", policyOf(t, app, "acme/app")); stop != nil {
		stoppedBy = stop.PR
	}
	if n := len(kindEvents(app, events.MergeResumed)); n != 0 {
		t.Fatalf("%d resume events before anyone resumed", n)
	}
	if ended, err := app.resumeMerging("acme/app", "octo", policyOf(t, app, "acme/app")); err != nil || ended.IsZero() {
		t.Fatalf("resume: %v, %v", ended, err)
	}
	if got := kindEvents(app, events.MergeResumed); len(got) != 1 || got[0].Agent != "octo" || got[0].Detail != "#"+strconv.Itoa(stoppedBy) {
		t.Fatalf("resume events (stop by #%d): %+v", stoppedBy, got)
	}
	if st, _ := app.Settings.Get("acme/app"); st.MergeStop.On() || st.MergeStop.EndedBy != "octo" {
		t.Fatalf("after resume: %+v", st.MergeStop)
	}
	if ans, _ := canMergeNow(t, app); !ans.Allowed {
		t.Fatalf("resumed: %+v", ans)
	}
	if ended, _ := app.resumeMerging("acme/app", "octo", policyOf(t, app, "acme/app")); !ended.IsZero() {
		t.Fatal("resumed twice")
	}
	if n := len(kindEvents(app, events.MergeResumed)); n != 1 {
		t.Fatalf("resuming twice recorded %d events", n)
	}
}

// What isn't a bad merge: a person's pull request, a merge long before the
// break, or the setting off. A merge Mergepace can't find counts as one
// (fail closed).
func TestStopOnlyAfterAnAgentsMerge(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		agent  bool
		before time.Duration
		stop   string
		missed bool
		noPR   bool
		want   bool
	}{
		"agent, 10 minutes":    {agent: true, before: 10 * time.Minute, want: true},
		"person's merge":       {agent: false, before: 10 * time.Minute},
		"merged 40 min before": {agent: true, before: 40 * time.Minute},
		"setting off":          {agent: true, before: 10 * time.Minute, stop: mergerule.StopOff},
		"merge not found":      {missed: true, want: true},
		// The failing commit's pull request couldn't be looked up: any
		// agent merge within 30 minutes before counts.
		"no PR, agent merge":     {agent: true, before: 10 * time.Minute, noPR: true, want: true},
		"no PR, person's merge":  {agent: false, before: 10 * time.Minute, noPR: true},
		"no PR, merged long ago": {agent: true, before: 40 * time.Minute, noPR: true},
	} {
		app, _ := approvedSite(t, true)
		setBrake(t, app, 0, c.stop)
		if c.missed {
			app.Events.Add(events.Event{At: time.Now().Add(-time.Minute), Repo: "acme/app", Kind: events.MainRed, PR: 41, Detail: "bad0bad0bad0"})
		} else if c.noPR {
			red := time.Now().Add(-time.Hour)
			who := "person fix"
			if c.agent {
				who = "agent claude/y"
			}
			app.Events.Add(events.Event{At: red.Add(-c.before), Repo: "acme/app", Kind: events.PRMerged, PR: 41, Detail: who})
			app.Events.Add(events.Event{At: red, Repo: "acme/app", Kind: events.MainRed, Detail: "bad0bad0bad0"})
		} else {
			breakAfter(app, c.agent, c.before, time.Minute)
		}
		stop, known := app.mergeStop("acme/app", policyOf(t, app, "acme/app"))
		if !known || (stop != nil) != c.want {
			t.Errorf("%s: stop %+v (known %v), want stopped %v", name, stop, known, c.want)
		}
	}
}

// A pr_merged event recorded while the repository's ID couldn't be read has
// no agent or person mark (Detail is the branch alone). The brake counts it
// as an agent's merge (fail closed): it counts toward the hourly cap, and
// main going red after it stops merging, with or without the failing
// commit's pull request.
func TestBrakeCountsUnlabelledMergesAsAgents(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	setBrake(t, app, 1, mergerule.StopOff)
	app.Events.Add(events.Event{At: time.Now().Add(-10 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 40, Detail: "claude/a"})
	ans, _ := canMergeNow(t, app)
	if ans.Allowed || !strings.Contains(ans.Why, "1 merged in the last hour") {
		t.Fatalf("unlabelled merge left out of the cap: %+v", ans)
	}
	for name, noPR := range map[string]bool{"red names the PR": false, "red names no PR": true} {
		app, _ := approvedSite(t, true)
		setBrake(t, app, 0, "")
		red := time.Now().Add(-time.Hour)
		app.Events.Add(events.Event{At: red.Add(-10 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 41, Detail: "claude/y"})
		pr := 41
		if noPR {
			pr = 0
		}
		app.Events.Add(events.Event{At: red, Repo: "acme/app", Kind: events.MainRed, PR: pr, Detail: "bad0bad0bad0"})
		if stop, known := app.mergeStop("acme/app", policyOf(t, app, "acme/app")); !known || stop == nil {
			t.Errorf("%s: no stop after an unlabelled merge: %+v (known %v)", name, stop, known)
		}
	}
}

// The rules page's "Slow merging down" choices: a page without them
// (from before) keeps the saved brake; a stricter choice saves at once; a
// looser one (or "Use the defaults" dropping a stricter brake) saves
// nothing until its "Looser:" lines come back with "Use it". Unset values
// stay unset (inherited). "Resume merging" (admins) ends a stop.
func TestRulesSaveKeepsTheBrake(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	setBrake(t, app, 5, mergerule.StopUntilPerson)
	v := rulesForm()
	v.Set("action", "save")
	v.Set("max_per_hour", "60") // no brake=1: a page from before
	if resp, b := sendMergeConfirmed(t, c, srv.URL, v); resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d %s", resp.StatusCode, b)
	}
	got := policyOf(t, app, "acme/app")
	if got.MaxPerHour != 5 || got.StopAfterBreak != mergerule.StopUntilPerson || got.Default.Kind != mergerule.People {
		t.Fatalf("saved %+v", got)
	}
	// The page shows the choices in force.
	if _, b := get(t, c, srv.URL+"/r/acme/app/rules"); !strings.Contains(b, `<option value="5" selected>5</option>`) ||
		!strings.Contains(b, `<option value="until_person" selected>`) {
		t.Fatalf("page: %s", b)
	}

	// Looser: nothing saved, the lines first.
	v = rulesForm()
	v.Set("action", "save")
	v.Set("brake", "1")
	v.Set("max_per_hour", "60")
	v.Set("stop_after_break", mergerule.StopOff)
	resp, b := sendMerge(t, c, srv.URL, v)
	lines := []string{"Looser: Mergepace merges at most 60 pull requests an hour (was 5).",
		"Looser: after a merge breaks main: don&#39;t stop (was: stop until a person resumes it)."}
	if resp.StatusCode != http.StatusConflict || !strings.Contains(b, "Nothing is saved yet. This change is looser:") ||
		!strings.Contains(b, lines[0]) || !strings.Contains(b, lines[1]) || !strings.Contains(b, `value="confirm_looser"`) {
		t.Fatalf("looser: %d %s", resp.StatusCode, b)
	}
	if got := policyOf(t, app, "acme/app"); got.MaxPerHour != 5 || got.StopAfterBreak != mergerule.StopUntilPerson {
		t.Fatalf("looser values saved unconfirmed: %+v", got)
	}
	// "Use it" with lines that aren't these (the rules changed since, or
	// made up) saves nothing either.
	v.Set("action", "confirm_looser")
	v.Set("looser_action", "save")
	v.Set("confirm", "Looser: something else")
	if resp, _ := sendMerge(t, c, srv.URL, v); resp.StatusCode != http.StatusConflict {
		t.Fatalf("wrong lines: %d", resp.StatusCode)
	}
	if got := policyOf(t, app, "acme/app"); got.MaxPerHour != 5 {
		t.Fatalf("saved with wrong lines: %+v", got)
	}
	m := regexp.MustCompile(`name="confirm" value="(Looser:[^"]*)"`).FindStringSubmatch(b)
	if m == nil {
		t.Fatal("no confirm field")
	}
	v.Set("confirm", html.UnescapeString(m[1]))
	if resp, b := sendMerge(t, c, srv.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("confirmed: %d %s", resp.StatusCode, b)
	}
	if got := policyOf(t, app, "acme/app"); got.MaxPerHour != 60 || got.StopAfterBreak != mergerule.StopOff {
		t.Fatalf("confirmed values: %+v", got)
	}

	// Stricter saves at once.
	v = rulesForm()
	v.Set("action", "save")
	v.Set("brake", "1")
	v.Set("max_per_hour", "5")
	v.Set("stop_after_break", mergerule.StopUntilPerson)
	if resp, b := sendMerge(t, c, srv.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("stricter: %d %s", resp.StatusCode, b)
	}
	if got := policyOf(t, app, "acme/app"); got.MaxPerHour != 5 || got.StopAfterBreak != mergerule.StopUntilPerson {
		t.Fatalf("stricter values: %+v", got)
	}
	// A typed number that isn't a choice in range is refused.
	v.Set("max_per_hour", "0")
	if resp, _ := sendMerge(t, c, srv.URL, v); resp.StatusCode == http.StatusSeeOther {
		t.Fatal("0 an hour saved")
	}

	// "Use the defaults" that loosens: the lines first, then "Use it".
	resp, b = sendMerge(t, c, srv.URL, url.Values{"action": {"reset"}})
	if resp.StatusCode != http.StatusConflict || !strings.Contains(b, "Looser: Mergepace merges at most 30 pull requests an hour (was 5).") ||
		!strings.Contains(b, `name="looser_action" value="reset"`) {
		t.Fatalf("reset that loosens: %d %s", resp.StatusCode, b)
	}
	if st, _ := app.Settings.Get("acme/app"); st.Merge == nil || st.Merge.MaxPerHour != 5 {
		t.Fatalf("reset saved: %+v", st.Merge)
	}
	m = regexp.MustCompile(`name="confirm" value="(Looser:[^"]*)"`).FindStringSubmatch(b)
	resp, _ = sendMerge(t, c, srv.URL, url.Values{"action": {"confirm_looser"}, "looser_action": {"reset"}, "confirm": {html.UnescapeString(m[1])}})
	if st, _ := app.Settings.Get("acme/app"); resp.StatusCode != http.StatusSeeOther || st.Merge != nil {
		t.Fatalf("reset confirmed: %d %+v", resp.StatusCode, st.Merge)
	}

	// Rules saved without the brake keep it unset, so the server's
	// (stricter) brake is inherited, then and later.
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		p := mergerule.Default()
		st.Merge = &p
	}); err != nil {
		t.Fatal(err)
	}
	settleBackground(t, app)
	app.Settings.Base.Merge.MaxPerHour = 3
	v = rulesForm()
	v.Set("action", "save")
	v.Set("brake", "1")
	v.Set("max_per_hour", "3") // the inherited value in force, kept as it is
	v.Set("stop_after_break", mergerule.StopUntilGreen)
	sendMerge(t, c, srv.URL, v)
	if st, _ := app.Settings.Get("acme/app"); st.Merge == nil || st.Merge.MaxPerHour != 0 || st.Merge.StopAfterBreak != "" {
		t.Fatalf("unset brake saved: %+v", st.Merge)
	}
	if got := policyOf(t, app, "acme/app"); got.MaxPerHour != 3 {
		t.Fatalf("inherited: %+v", got)
	}

	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.MergeStop = &settings.MergeStop{PR: 41, Since: time.Now().Add(-time.Hour)}
	}); err != nil {
		t.Fatal(err)
	}
	resp, _ = sendMerge(t, c, srv.URL, url.Values{"action": {"resume_merging"}})
	if st, _ := app.Settings.Get("acme/app"); st.MergeStop.On() || st.MergeStop.EndedBy == "" {
		t.Fatalf("resume (%d): %+v", resp.StatusCode, st.MergeStop)
	}
}

// On a busy repository, hundreds of other events don't push main_red out:
// the stop after a bad merge still starts.
func TestStopAfterABadMergeOnABusyRepository(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	breakAfter(app, true, 10*time.Minute, 0)
	for i := range 3 * events.KeepPerRepo {
		app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.CIPassed, PR: 1000 + i})
	}
	if ans, _ := canMergeNow(t, app); ans.Allowed || !strings.HasPrefix(ans.Why, "Mergepace stopped merging here") {
		t.Fatalf("busy repository: %+v", ans)
	}
}

// Without saved settings there is no Resume merging button: can_merge
// says the stop lasts until the server restarts.
func TestStopNeedsWithoutSettings(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	app.Settings = nil
	breakAfter(app, true, time.Minute, 0)
	why, needs := app.mergeBrakeWhy(context.Background(), "acme/app", 0, mergerule.Policy{StopAfterBreak: mergerule.StopUntilPerson})
	if why == "" || strings.Contains(needs, "Resume merging") || !strings.HasSuffix(needs, "Mergepace's own merging stays stopped until the server restarts.") {
		t.Fatalf("why %q, needs %q", why, needs)
	}
}

// Whether a main_red was a bad merge is decided once: a person's merge
// stays a person's after its pr_merged event is gone from the log while
// main stays red.
func TestBadMergeDecidedOnce(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	red := breakAfter(app, false, time.Minute, 0) // a person's merge
	policy := mergerule.Policy{StopAfterBreak: mergerule.StopUntilPerson}
	if stop, _ := app.mergeStop("acme/app", policy); stop != nil {
		t.Fatalf("a person's merge stopped merging: %+v", stop)
	}
	// The pr_merged event is pushed out; main_red stays.
	app.Events = &events.Log{}
	app.Events.Add(events.Event{At: red, Repo: "acme/app", Kind: events.MainRed, PR: 41, Detail: "bad0bad0bad0"})
	if !app.badMerge("acme/app", events.Event{At: red, Repo: "acme/app", Kind: events.MainRed, PR: 41}) {
		t.Fatal("without the event, deciding again would count it (fail closed)")
	}
	if stop, _ := app.mergeStop("acme/app", policy); stop != nil {
		t.Fatalf("decided again: %+v", stop)
	}
	// A new main_red is decided afresh.
	app.Events.Add(events.Event{At: red.Add(time.Minute), Repo: "acme/app", Kind: events.MainRed, PR: 43, Detail: "bad1bad1bad1"})
	if stop, _ := app.mergeStop("acme/app", policy); stop == nil || stop.PR != 43 {
		t.Fatalf("new red: %+v", stop)
	}
}

// A red that names no pull request isn't kept as "not bad": an agent's
// pr_merged event from before it that arrives late makes it bad. A bad one
// is kept.
func TestBadMergeLooksAgainAtALateMerge(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	at := time.Now().Add(-time.Hour)
	red := events.Event{At: at, Repo: "acme/app", Kind: events.MainRed, Detail: "bad0bad0bad0"}
	app.Events.Add(red)
	if app.badMergeOnce("acme/app", red) {
		t.Fatal("no merge before it: bad")
	}
	app.Events.Add(events.Event{At: at.Add(-5 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 41, Detail: "agent claude/y"})
	if !app.badMergeOnce("acme/app", red) {
		t.Fatal("the late agent merge wasn't looked at")
	}
	q := app.queue()
	q.mu.Lock()
	d, kept := q.brakeLocked().bad.Get("acme/app")
	q.mu.Unlock()
	if !kept || !d.bad {
		t.Fatalf("bad not kept: %+v %v", d, kept)
	}
}

// #4232: when main is red only because its CI runner was lost, the stop
// says so, and names the run to re-run, in can_merge's answer, on Today and
// on the Merging page. A real test failure keeps today's words.
func TestStopSaysTheRunnerWasLost(t *testing.T) {
	t.Parallel()

	const lostWhy = "main's CI runner was lost (since "
	h, policy := lostRunnerStop(t, true)
	app := h.app
	why, _ := app.mergeBrakeWhyAny("acme/app", policy)
	if !strings.HasPrefix(why, "Mergepace stopped merging here: "+lostWhy) || !strings.Contains(why, "right after #41 merged, not a test failure. Re-run main's run (run 1) and check the runner.") ||
		strings.Contains(why, "tests started failing") {
		t.Fatalf("can_merge: %q", why)
	}
	l := app.brakeLineOn(context.Background(), "acme/app", nil)
	if l == nil || !strings.HasPrefix(l.Before, "Mergepace stopped merging here: "+lostWhy) || l.PR != 41 || !strings.Contains(l.After, "not a test failure. Re-run main's run (run 1)") {
		t.Fatalf("Today: %+v", l)
	}
	v := app.stopViewFor("acme/app", policy, true)
	if v == nil || !strings.HasPrefix(v.Why, "Main's CI runner was lost (since ") || !strings.Contains(v.Why, "right after #41 merged, not a test failure. Re-run main's run (run 1)") {
		t.Fatalf("Rules: %+v", v)
	}
}

// A real test failure, or main that can't be told apart, keeps today's
// words in all three places (fail closed).
func TestStopKeepsTestFailureWords(t *testing.T) {
	t.Parallel()

	for name, lost := range map[string]bool{"tests failed": false, "no router": true} {
		h, policy := lostRunnerStop(t, lost)
		if name == "no router" {
			h.app.Router = nil
		}
		why, _ := h.app.mergeBrakeWhyAny("acme/app", policy)
		if !strings.HasPrefix(why, "Mergepace stopped merging here: tests started failing on main (since ") || !strings.HasSuffix(why, ") right after #41 merged.") {
			t.Fatalf("%s: can_merge: %q", name, why)
		}
		l := h.app.brakeLineOn(context.Background(), "acme/app", nil)
		if l == nil || !strings.HasPrefix(l.Before, "Mergepace stopped merging here: tests started failing on main (since ") || l.After != " merged. Merging starts again by itself once tests have passed on main for 30 minutes." {
			t.Fatalf("%s: Today: %+v", name, l)
		}
		v := h.app.stopViewFor("acme/app", policy, true)
		if v == nil || !strings.HasPrefix(v.Why, "Tests started failing on main (since ") || !strings.HasSuffix(v.Why, ") right after #41 merged.") {
			t.Fatalf("%s: Rules: %+v", name, v)
		}
	}
}
