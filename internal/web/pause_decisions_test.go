package web

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
)

// can_merge never says yes while paused, nor while a pause can't be read.
func TestPauseMergeAnswer(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	yes := func() mergeAnswer {
		return mergeAnswer{Repo: "acme/app", PR: 3, Head: "abc", Decision: mergerule.Decision{Allowed: true, Why: "ok"}, MergeWith: "merge abc"}
	}
	a := yes()
	app.pauseMerge(&a)
	if !a.Allowed || app.mergesPaused("acme/app") {
		t.Fatal("not paused, but held")
	}
	if _, err := app.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	a = yes()
	app.pauseMerge(&a)
	if a.Allowed || a.MergeWith != "" || !strings.Contains(a.Why, "paused in acme/app by octo") || !app.mergesPaused("acme/app") {
		t.Fatalf("paused: %+v", a)
	}
	if _, err := app.resume("acme/app", "admin"); err != nil {
		t.Fatal(err)
	}
	app.SettingsReady = func() bool { return false }
	a = yes()
	app.pauseMerge(&a)
	if a.Allowed || !app.mergesPaused("acme/app") {
		t.Fatal("a pause that can't be read let a merge through")
	}
	if res, ok := app.pausedResult("acme/app"); !ok || res.Status != route.Wait {
		t.Fatalf("hand-out while settings load: %+v", res)
	}
}

// can_merge on the API and the connector, for a reviewer start asking
// about a head that waits for a reviewer agent: while paused it says no
// and hands out no review; once resumed the head is handed to it.
func TestPauseCanMergeHandsOutNoReview(t *testing.T) {
	t.Parallel()

	srv, app, _, connector := reviewerSite(t)
	key := reviewerKey(t, app)
	viaAPI := func() map[string]any {
		_, out := post(t, srv.URL+"/api/v1/can-merge", key, `{"repo":"acme/app","pr":42,"agent":"reviewer-s-00000000a1"}`)
		return out
	}
	viaConnector := func() map[string]any { return connector("reviewer-s-00000000a1") }
	if _, err := app.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	for name, ask := range map[string]func() map[string]any{"api": viaAPI, "connector": viaConnector} {
		out := ask()
		if out["allowed"] != false || out["review"] != nil || !strings.Contains(out["why"].(string), "paused") {
			t.Fatalf("%s while paused: %v", name, out)
		}
	}
	if _, err := app.resume("acme/app", "admin"); err != nil {
		t.Fatal(err)
	}
	for name, ask := range map[string]func() map[string]any{"api": viaAPI, "connector": viaConnector} {
		out := ask()
		if rev, _ := out["review"].(map[string]any); rev == nil || rev["status"] != "yours" {
			t.Fatalf("%s after resuming: %v", name, out)
		}
	}
}

// While paused and changes are asked on the head, can_merge names the
// pause and its next action first, then the fix: agents are told to wait
// while paused, so no fix comes before the resume.
func TestPauseComesBeforeChangesAsked(t *testing.T) {
	t.Parallel()

	srv, app, h, connector := reviewerSite(t)
	h.mu.Lock()
	h.reviews, h.comments = `[]`, `[{"body":"Review on abc123: Request changes","user":{"login":"lead"},"created_at":"2026-11-01T11:00:00Z","updated_at":"2026-11-01T11:00:00Z"}]`
	h.mu.Unlock()
	if _, err := app.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	pauseComesFirst(t, srv.URL, "tok", app, connector, "lead asked for changes on abc123", func(needs string) bool {
		return strings.HasSuffix(needs, `Then: A new commit that fixes what was asked, or "Review on abc123: Approve" from lead.`)
	})
}

// pauseComesFirst asks can_merge through the API (with key) and the
// connector while acme/app is paused, and wants the pause and its next
// action first, then the other hold (its why contains then, its needs
// passes thenNeeds).
func pauseComesFirst(t *testing.T, url, key string, app *Server, connector func(string) map[string]any, then string, thenNeeds func(string) bool) {
	t.Helper()
	viaAPI := func() map[string]any {
		_, out := post(t, url+"/api/v1/can-merge", key, `{"repo":"acme/app","pr":42,"agent":"reviewer-s-00000000a1"}`)
		return out
	}
	viaConnector := func() map[string]any { return connector("reviewer-s-00000000a1") }
	for name, ask := range map[string]func() map[string]any{"api": viaAPI, "connector": viaConnector} {
		app.forgetMerge("acme/app")
		out := ask()
		why, needs := str(out["why"]), str(out["needs"])
		pause, other := strings.Index(why, "paused in acme/app by octo"), strings.Index(why, then)
		if out["allowed"] != false || out["review"] != nil || pause < 0 || other < pause {
			t.Errorf("%s: why %q: want the pause first, then %q", name, why, then)
		}
		if !strings.HasPrefix(needs, "An admin resumes it") || !thenNeeds(needs) {
			t.Errorf("%s: needs %q: want the resume first, then the other hold's next action", name, needs)
		}
	}
}

// While paused and the merge brake also holds the head (main is red),
// can_merge names the pause and its next action first, then the brake's,
// as it does for changes asked (#1166).
func TestPauseComesBeforeTheBrake(t *testing.T) {
	t.Parallel()

	srv, app, h, connector := reviewerSite(t)
	h.mu.Lock()
	h.reviews, h.comments = `[]`, `[]`
	h.mu.Unlock()
	redMain(app)
	if _, err := app.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	pauseComesFirst(t, srv.URL, reviewerKey(t, app), app, connector, `"ci" failed on main`, func(needs string) bool {
		return strings.Contains(needs, `Then: "ci" passes on main again.`)
	})
}
