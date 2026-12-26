package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// stoppedRulesSite is signedInMergeSite with merging stopped (and the
// stop saved) after a bad merge of #41, under stop_after_break stop, signed
// in as octo with perm. Main has been green for 10 minutes.
func stoppedRulesSite(t *testing.T, perm, stop string) (*httptest.Server, *Server, *http.Client) {
	t.Helper()
	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = perm
	h.mu.Unlock()
	setBrake(t, app, 0, stop)
	breakAfter(app, true, time.Minute, 10*time.Minute)
	if s, known := app.mergeStop("acme/app", policyOf(t, app, "acme/app")); !known || s == nil {
		t.Fatalf("not stopped: %+v", s)
	}
	return srv, app, c
}

func stopped(app *Server) bool {
	st, _ := app.Settings.Get("acme/app")
	return st.MergeStop.On()
}

// An admin sees the stop on the Merging page and ends it with one click.
func TestResumeMergingAdmin(t *testing.T) {
	t.Parallel()

	srv, app, c := stoppedRulesSite(t, "admin", mergerule.StopUntilPerson)
	code, b := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	if code != http.StatusOK || !strings.Contains(b, "Mergepace stopped merging here") || !strings.Contains(b, "right after #41 merged") ||
		!strings.Contains(b, "It stays stopped until an admin resumes it.") || !strings.Contains(b, `value="resume_merging"`) {
		t.Fatalf("page: %d %s", code, b)
	}
	resp, _ := sendMerge(t, c, srv.URL, url.Values{"action": {"resume_merging"}})
	st, _ := app.Settings.Get("acme/app")
	if st.MergeStop.On() || st.MergeStop.EndedBy != "octo" {
		t.Fatalf("after resume: %+v", st.MergeStop)
	}
	// The page it leads to names the stop it ended, by when it ended.
	to := "/r/acme/app/merging?resumed=" + resumedKey(st.MergeStop.Ended)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != to {
		t.Fatalf("resume: %d %s, want %s", resp.StatusCode, resp.Header.Get("Location"), to)
	}
	_, b = get(t, c, srv.URL+to)
	if !strings.Contains(b, "Merging resumed.") || strings.Contains(b, `value="resume_merging"`) {
		t.Fatalf("after resume page: %s", b)
	}
	// Nothing left to end: back to the page, no "resumed" line.
	resp, _ = sendMerge(t, c, srv.URL, url.Values{"action": {"resume_merging"}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/merging" {
		t.Fatalf("again: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	_, b = get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	if strings.Contains(b, "merge-stop") {
		t.Fatal("stop card shown with no stop")
	}
}

// A stop that was only shown, never saved (no merge was checked after main
// turned red, and pages don't save the stop), ends with one press too.
func TestResumeMergingAStopOnlyShown(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	setBrake(t, app, 0, mergerule.StopUntilPerson)
	breakAfter(app, true, time.Minute, 0)
	if _, b := get(t, c, srv.URL+"/r/acme/app/rules?open=more"); !strings.Contains(b, "Mergepace stopped merging here") || !strings.Contains(b, `value="resume_merging"`) {
		t.Fatalf("page: %s", b)
	}
	if stopped(app) {
		t.Fatal("the page saved the stop")
	}
	resp, _ := sendMerge(t, c, srv.URL, url.Values{"action": {"resume_merging"}})
	st, _ := app.Settings.Get("acme/app")
	if st.MergeStop == nil || st.MergeStop.On() || st.MergeStop.EndedBy != "octo" || st.MergeStop.PR != 41 {
		t.Fatalf("after resume: %+v", st.MergeStop)
	}
	if to := "/r/acme/app/merging?resumed=" + resumedKey(st.MergeStop.Ended); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != to {
		t.Fatalf("resume: %d %s, want %s", resp.StatusCode, resp.Header.Get("Location"), to)
	}
	if _, b := get(t, c, srv.URL+"/r/acme/app/rules?open=more"); strings.Contains(b, "Mergepace stopped merging here") {
		t.Fatalf("still stopped: %s", b)
	}
	if s, _ := app.mergeStop("acme/app", policyOf(t, app, "acme/app")); s != nil {
		t.Fatalf("a later decision stops again: %+v", s)
	}
}

// With the default (until_green) the card says it ends by itself too, and
// when, as main is green here.
func TestResumeMergingUntilGreen(t *testing.T) {
	t.Parallel()

	srv, _, c := stoppedRulesSite(t, "admin", mergerule.StopUntilGreen)
	_, b := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(b, "Tests pass on main again, so it merges again by itself at about ") ||
		!strings.Contains(b, `value="resume_merging"`) {
		t.Fatalf("page: %s", b)
	}
}

// Someone with write access sees the stop but no button, and a post is
// refused.
func TestResumeMergingNotAdmin(t *testing.T) {
	t.Parallel()

	srv, app, c := stoppedRulesSite(t, "write", mergerule.StopUntilPerson)
	_, b := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(b, "Mergepace stopped merging here") || strings.Contains(b, `value="resume_merging"`) ||
		!strings.Contains(b, "Only the repository's admins can resume merging.") {
		t.Fatalf("page: %s", b)
	}
	if resp, _ := sendMerge(t, c, srv.URL, url.Values{"action": {"resume_merging"}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("post: %d", resp.StatusCode)
	}
	if !stopped(app) {
		t.Fatal("a non-admin resumed merging")
	}
}

// Signed out, the page sends you to sign in and a post changes nothing.
func TestResumeMergingSignedOut(t *testing.T) {
	t.Parallel()

	srv, app, _ := stoppedRulesSite(t, "admin", mergerule.StopUntilPerson)
	c := noFollow()
	if code, b := get(t, c, srv.URL+"/r/acme/app/rules?open=more"); code == http.StatusOK || strings.Contains(b, `value="resume_merging"`) {
		t.Fatalf("page: %d", code)
	}
	if resp, _ := sendMerge(t, c, srv.URL, url.Values{"action": {"resume_merging"}}); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("post: %d %s, want 401", resp.StatusCode, resp.Header.Get("Location"))
	}
	if !stopped(app) {
		t.Fatal("resumed while signed out")
	}
}

// When ending the stop can't be saved (here: the repository's ID can't be
// read just then), the page says so with 503 and the stop stays.
func TestResumeMergingFails(t *testing.T) {
	t.Parallel()

	srv, app, c := stoppedRulesSite(t, "admin", mergerule.StopUntilPerson)
	// The page's own reads (on the request's context) see the ID; the
	// save that ends the stop can't.
	app.Settings.CurrentID = func(ctx context.Context, _ string) (string, string) {
		if ctx.Value(http.ServerContextKey) != nil {
			return "github.com", "1"
		}
		return "", ""
	}
	resp, b := sendMerge(t, c, srv.URL, url.Values{"action": {"resume_merging"}})
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(b, "Couldn&#39;t resume merging just now: ") ||
		!strings.Contains(b, "Mergepace stopped merging here") {
		t.Fatalf("post: %d %s", resp.StatusCode, b)
	}
	app.Settings.CurrentID = nil
	if !stopped(app) {
		t.Fatal("the stop ended though it couldn't be saved")
	}
}

// "Merging resumed." shows on the page "Resume merging" led to, which
// names the stop by when it ended: a reload says the same, nobody else's
// visit uses it up, and a link that just says resumed (or names another
// stop) shows nothing.
func TestResumedShowsForThatStop(t *testing.T) {
	t.Parallel()

	srv, app, c := stoppedRulesSite(t, "admin", mergerule.StopUntilPerson)
	if _, b := get(t, c, srv.URL+"/r/acme/app/rules?resumed=1"); strings.Contains(b, "Merging resumed.") {
		t.Fatal("resumed shown while still stopped")
	}
	resp, _ := sendMerge(t, c, srv.URL, url.Values{"action": {"resume_merging"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("resume: %d", resp.StatusCode)
	}
	to := srv.URL + resp.Header.Get("Location")
	for i := range 2 {
		if _, b := get(t, c, to); !strings.Contains(b, "Merging resumed.") {
			t.Fatalf("visit %d: %s", i+1, b)
		}
	}
	for _, link := range []string{"/r/acme/app/rules?resumed=1", "/r/acme/app/rules?resumed=12345", "/r/acme/app/rules"} {
		if _, b := get(t, c, srv.URL+link); strings.Contains(b, "merge-stop") {
			t.Fatalf("%s: shown", link)
		}
	}
	// A new stop replaces it: the old page shows the new stop, not "resumed".
	breakAfter(app, true, time.Minute, 0)
	if _, b := get(t, c, to); strings.Contains(b, "Merging resumed.") {
		t.Fatalf("old resumed page during a new stop: %s", b)
	}
	// With no stop ever ended, nothing.
	srv2, _, _, c2 := signedInMergeSite(t)
	if _, b := get(t, c2, srv2.URL+"/r/acme/app/rules?resumed=1"); strings.Contains(b, "merge-stop") {
		t.Fatal("shown with no stop ended")
	}
}

// Without saved settings nobody can resume merging from the page: the
// card says why, and how the stop ends.
func TestStopCardWithoutSettings(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	app.Settings = nil
	breakAfter(app, true, time.Minute, 10*time.Minute)
	v := app.stopViewFor("acme/app", policyOf(t, app, "acme/app"), true)
	if v == nil || !v.NoSettings || v.Hidden ||
		v.Ends != "It merges again by itself once main has been green for 30 minutes, or when the server restarts." {
		t.Fatalf("card: %+v", v)
	}
}

// keepFresh keeps ans stamped with the time of the call, and checks it was
// kept. A decision stamped before a drop that concerns it (the live read
// of an earlier step may drop #42's decision after the test made ans) is
// refused by keepAnswer as begun too early, so a stamp taken once at the
// top of the test made the last step flaky (#2937).
func keepFresh(t *testing.T, app *Server, ans mergeAnswer) {
	t.Helper()
	ans.Checked = time.Now()
	if ans.changesAsked {
		ans.changesAskedAt = ans.Checked
	}
	app.keepAnswer(ans)
	if _, _, ok := app.keptDecision(ans.Repo, ans.PR); !ok {
		t.Fatalf("the decision wasn't kept: %+v", ans)
	}
}

// The Overview says when Mergepace's merges wait: the stop, with the pull
// request whose merge was followed by red main and the way to the Rules
// tab, or the merges per hour cap with how many merged.
func TestOverviewShowsTheBrake(t *testing.T) {
	t.Parallel()

	srv, app, c := stoppedRulesSite(t, "admin", mergerule.StopUntilPerson)
	app.forgetLive()
	_, b := get(t, c, srv.URL+"/r/acme/app/live")
	b = strings.ReplaceAll(b, app.webBase(), "https://github.com") // the test host's address
	if !strings.Contains(b, `id="merge-brake"`) || !strings.Contains(b, `right after <a href="https://github.com/acme/app/pull/41">#41</a> merged.`) ||
		!strings.Contains(b, `href="/r/acme/app/merging#merge-stop"`) {
		t.Fatalf("stopped: %s", b)
	}
	if _, err := app.resumeMerging("acme/app", "octo", policyOf(t, app, "acme/app")); err != nil {
		t.Fatal(err)
	}
	app.forgetLive()
	if _, b := get(t, c, srv.URL+"/r/acme/app/live"); strings.Contains(b, `id="merge-brake"`) {
		t.Fatalf("resumed: %s", b)
	}
	setBrake(t, app, 1, mergerule.StopUntilPerson)
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.PRMerged, PR: 50, Detail: "agent claude/z"})
	// The cap is reached, but nothing waits: no line.
	app.forgetLive()
	if _, b := get(t, c, srv.URL+"/r/acme/app/live"); strings.Contains(b, `id="merge-brake"`) {
		t.Fatalf("cap with nothing waiting: %s", b)
	}
	// What this copy held isn't counted: another copy, or this one after a
	// restart, would count differently.
	app.noteHeld("acme/app", 42)
	app.forgetLive()
	if _, b := get(t, c, srv.URL+"/r/acme/app/live"); strings.Contains(b, `id="merge-brake"`) {
		t.Fatalf("held in memory only: %s", b)
	}
	// Open agent pull request #42 whose kept answer doesn't let it merge
	// yet: a draft, CI not passing, the rules saying no, or not an agent's.
	allowed := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: github.ChecksPassing, Checked: time.Now(), byAgent: true}
	allowed.Allowed = true
	for name, ans := range map[string]mergeAnswer{
		"draft":    func() mergeAnswer { a := allowed; a.Draft = true; return a }(),
		"ci":       func() mergeAnswer { a := allowed; a.CI = github.ChecksPending; return a }(),
		"rules":    func() mergeAnswer { a := allowed; a.Allowed = false; return a }(),
		"person's": func() mergeAnswer { a := allowed; a.byAgent = false; return a }(),
		"changes asked": func() mergeAnswer {
			a := allowed
			a.changesAsked, a.changesAskedAt, a.changesKnown = true, time.Now(), true
			return a
		}(),
	} {
		keepFresh(t, app, ans)
		app.forgetLive()
		if _, b := get(t, c, srv.URL+"/r/acme/app/live"); strings.Contains(b, `id="merge-brake"`) {
			t.Fatalf("%s: %s", name, b)
		}
	}
	// The rules allow it: it waits only for the hour to have room.
	keepFresh(t, app, allowed)
	app.forgetLive()
	if _, b := get(t, c, srv.URL+"/r/acme/app/live"); !strings.Contains(b, "Merges wait: 1 merged in the last hour, the most this repository allows (1 an hour).") {
		t.Fatalf("cap: %s", b)
	}
}
