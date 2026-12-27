package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/store"
)

// Pressing it: pause, then the check, the status issue, the launchers and
// the keys, in that order; pressing again changes nothing more; the
// status issue isn't reopened while the pause lasts.
func TestStopUsing(t *testing.T) {
	t.Parallel()

	srv, app, h, c, issue, fl, key := stopSite(t)
	// The key holds a claim: Stop using gives it back (#3065).
	if _, err := app.Router.Leases.GrantBy("acme/app", "octo/b1", "token:"+key, "#1", []string{"lib/shared.go"}, time.Hour, app.Now()); err != nil {
		t.Fatal(err)
	}
	code, body := postStop(t, c, srv)
	if code != http.StatusOK {
		t.Fatalf("%d\n%s", code, body)
	}
	inOrder(t, body, "Pause everything:", "Paused until someone resumes",
		"required check:", "Pull requests no longer wait",
		"status issue:", "Closed",
		"Connections and their secrets:", "Removed 1 connection",
		"Access keys:", "1 access key", "1 claim on files was given back", "Done.")
	if held, err := app.Router.Leases.ReadActive("acme/app", app.Now()); err != nil || len(held) != 0 {
		t.Fatalf("claims after Stop using: %+v %v, want none", held, err)
	}
	if p, _ := app.pauseOf("acme/app"); p == nil || !p.Until.IsZero() || p.By != "octo" {
		t.Fatalf("pause %+v", p)
	}
	if w := h.written(); len(w) != 1 || !strings.Contains(w[0], "/repos/acme/app/rulesets/5") {
		t.Fatalf("check: %q", w)
	}
	if issue.open || issue.body != stopIssueBody || len(issue.edits) != 1 {
		t.Fatalf("issue %+v", issue)
	}
	if _, ok := fl.saved["web"]; ok {
		t.Fatal("the launcher is still there")
	}
	if _, ok := fl.saved["other"]; !ok {
		t.Fatal("another repository's launcher was removed")
	}
	// Launcher events carry the launcher's ID (#2184).
	if evs := launcherEvents(app); len(evs) != 1 || evs[0].Kind != events.LauncherRemoved || evs[0].Launcher != "web" {
		t.Fatalf("events %+v", evs)
	}
	if n, _ := app.Issued.CancelRepoBy("acme/app", "x", 0, app.Now()); n != 0 {
		t.Fatalf("%d keys still working (key %s)", n, key)
	}

	// The status issue loop leaves it closed while paused for good.
	app.putStatusIssue(context.Background(), "acme/app", []waitingLine{{Text: "Something waits"}})
	if issue.open || len(issue.edits) != 1 {
		t.Fatalf("reopened while paused: %+v", issue)
	}

	// Again: what's done stays done.
	h.prHost.mu.Lock()
	h.sets = `[]`
	h.prHost.mu.Unlock()
	if code, body := postStop(t, c, srv); code != http.StatusOK || !strings.Contains(body, "No open status issue") || !strings.Contains(body, "No connections") {
		t.Fatalf("again: %d\n%s", code, body)
	}
}

// A step that fails stops the rest, and says what to do.
func TestStopUsingStopsAtAFailure(t *testing.T) {
	t.Parallel()

	srv, _, h, c, issue, fl, _ := stopSite(t)
	h.mu.Lock()
	h.rulesErr = http.StatusForbidden
	h.mu.Unlock()
	code, body := postStop(t, c, srv)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "GitHub refused") || !strings.Contains(body, "Nothing after that step was tried") {
		t.Fatalf("%d\n%s", code, body)
	}
	if !issue.open || len(fl.saved) != 2 {
		t.Fatal("steps after the failure ran")
	}
}

// The rules can't be read after the change: the step fails closed and
// nothing after it runs (a false "done" would cancel the keys while
// pull requests may still wait for the check).
func TestStopUsingFailsClosedWhenRulesCantBeRead(t *testing.T) {
	t.Parallel()

	srv, app, _, c, issue, fl, key := stopSite(t)
	target, err := url.Parse(app.GitHub.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = app.GitHub.HTTP.Transport
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/repos/acme/app/rules/branches/") {
			http.Error(w, `{"message":"Server Error"}`, http.StatusBadGateway)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	code, body := postStop(t, c, srv)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Try again in a minute") || !strings.Contains(body, "Nothing after that step was tried") {
		t.Fatalf("%d\n%s", code, body)
	}
	if strings.Contains(body, "no longer wait for") {
		t.Fatalf("an unread answer counted as done\n%s", body)
	}
	if !issue.open || len(fl.saved) != 2 {
		t.Fatal("steps after the failure ran")
	}
	if n, _ := app.Issued.CancelRepoBy("acme/app", "x", 0, app.Now()); n != 1 {
		t.Fatalf("%d keys were still working, want 1 (key %s)", n, key)
	}
}

// Only admins: a writer sees no button and is refused.
func TestStopUsingAdminsOnly(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "write")
	issue := &fakeStatusWriter{num: 4, open: true}
	app.StatusIssues, app.RepoFiles = issue, noFiles{}
	browser, _ := signIn(t, site, "good")
	_, body := get(t, browser, site.URL+"/settings?repo=acme/app&open=leave")
	if strings.Contains(body, `action="/r/acme/app/stop"`) || !strings.Contains(body, "Only the repository's admins") {
		t.Fatalf("a writer sees the button\n%s", body)
	}
	if code, body := postStop(t, browser, site.URL); code != http.StatusForbidden || !strings.Contains(body, "Only the repository's admins") {
		t.Fatalf("%d\n%s", code, body)
	}
	if len(issue.edits) != 0 {
		t.Fatal("a writer changed something")
	}
}

// #1569: "Stop using Mergepace" frees the repository's place, so the
// organization can take another one on at its cap.
func TestStopUsingFreesItsPlace(t *testing.T) {
	t.Parallel()

	srv, app, _, c, _, fl, _ := stopSite(t)
	db := newOrgReposDB(2, "acme/one")
	db.fakeLaunchers = fl
	app.Launch.Store = db
	if code, body := get(t, c, srv+"/r/acme/app/today"); code != http.StatusOK {
		t.Fatalf("%d\n%s", code, body)
	}
	if !db.has("acme/app") {
		t.Fatal("the page didn't take acme/app on")
	}
	if code, msg := app.takeOnRepo(context.Background(), "acme/two"); code != http.StatusForbidden {
		t.Fatalf("at the cap: %d %s", code, msg)
	}
	if code, body := postStop(t, c, srv); code != http.StatusOK {
		t.Fatalf("%d\n%s", code, body)
	}
	if db.has("acme/app") {
		t.Fatal("its place wasn't freed")
	}
	if code, msg := app.takeOnRepo(context.Background(), "acme/two"); code != 0 {
		t.Fatalf("after Stop using: %d %s", code, msg)
	}
}

// #2260: on a server without the GitHub App there's no app to uninstall
// once stopped: the page says what's left to do there, naming the owner.
func TestStopUsingDoneWithoutApp(t *testing.T) {
	t.Parallel()
	_, app, _, _, _, fl, _ := stopSite(t)
	done := func(org *orgDeleteView) string {
		rec := httptest.NewRecorder()
		renderStopPart(t, app, rec, stopData(context.Background(), app, httptest.NewRequest(http.MethodPost, "/r/acme/app/stop", nil), "acme/app",
			&leaveView{CanEdit: true, Done: []leaveStep{{Title: "Pause everything", Text: "Paused", OK: true}}, Org: org}, ""))
		return rec.Body.String()
	}
	if body := done(nil); !strings.Contains(body, "uninstall the app on GitHub next") {
		t.Fatalf("with the app:\n%s", body)
	}
	app.App = nil
	auth := app.Auth
	app.Auth = nil
	const paused = "Done. Mergepace stays paused here until someone resumes. "
	// Without sign-in, whoever reads the page runs the server: Remove for
	// acme on the page, since /admin's list is paged (#2368).
	launchers := app.Launch.Store
	app.Launch.Store = orgDeleteLaunchers{fl, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}}}
	if body := done(nil); !strings.Contains(body, paused+"To leave for good, press <strong>Remove acme</strong> below.") ||
		!strings.Contains(body, `name="org" value="acme"`) || strings.Contains(body, "uninstall the app") || strings.Contains(body, "ask whoever runs") {
		t.Fatalf("server admin:\n%s", body)
	}
	// Without a database there's no Remove on /admin either: a restart
	// forgets it (#2368).
	app.Launch.Store = launchers
	if body := done(nil); !strings.Contains(body, paused+"To leave for good, restart this server: it has no database, so what Mergepace keeps about acme goes then, and its agents' claims when they expire.") ||
		strings.Contains(body, "/admin") {
		t.Fatalf("server admin, no database:\n%s", body)
	}
	app.Launch.Store = orgDeleteLaunchers{fl, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}}}
	// The page offers the button, so "Done" points to it (one next action),
	// for the server admin too.
	if body := done(&orgDeleteView{Owner: "acme"}); !strings.Contains(body, paused+"To leave for good, press <strong>Delete this account's data</strong> below.") ||
		strings.Contains(body, `href="/admin"`) {
		t.Fatalf("with the button:\n%s", body)
	}
	if body := done(&orgDeleteView{Owner: "acme", Deleting: true}); !strings.Contains(body, paused+"Mergepace is already deleting acme's data (below).") {
		t.Fatalf("deleting:\n%s", body)
	}
	// With sign-in, someone the server doesn't list as its admin: ask, with
	// no server path, also when the button is refused or can't be read.
	app.Auth = auth
	for _, org := range []*orgDeleteView{nil, {Owner: "acme", Refused: ownerUncheckedText}, {Owner: "acme", Unread: true}} {
		if body := done(org); !strings.Contains(body, paused+"To leave for good, ask whoever runs this server to remove acme's data.") ||
			strings.Contains(body, `href="/admin"`) || strings.Contains(body, "(/admin)") {
			t.Fatalf("not the server admin, %+v:\n%s", org, body)
		}
	}
}

// #2984: Stop using Mergepace answers an htmx press with its block only
// (200, not kept), the steps shown inside it; a writer who may not is told
// inside the block too, and nothing changes. The form keeps method and
// action for use without script.
func TestStopUsingSwapsItsBlock(t *testing.T) {
	t.Parallel()

	srv, app, _, c, issue, _, _ := stopSite(t)
	_, page := get(t, c, srv+"/settings?repo=acme/app&open=leave")
	for _, want := range []string{`method="post" action="/r/acme/app/stop"`, `hx-post="/r/acme/app/stop"`, `hx-target="#stop"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("page lacks %q\n%s", want, page)
		}
	}
	resp, body := hxPost(t, c, srv, "/r/acme/app/stop", url.Values{})
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" ||
		strings.Contains(body, "<html") || !strings.Contains(body, `id="stop"`) || !strings.Contains(body, "Paused until someone resumes") {
		t.Fatalf("%d\n%s", resp.StatusCode, body)
	}
	if p, _ := app.pauseOf("acme/app"); p == nil || issue.open {
		t.Fatalf("not stopped: pause %+v, issue %+v", p, issue)
	}

	site, _ := connectorApp(t, "write")
	browser, _ := signIn(t, site, "good")
	resp, body = hxPost(t, browser, site.URL, "/r/acme/app/stop", url.Values{})
	if resp.StatusCode != http.StatusOK || strings.Contains(body, "<html") || !strings.Contains(body, "Only the repository&#39;s admins can stop Mergepace here") {
		t.Fatalf("a writer: %d\n%s", resp.StatusCode, body)
	}
}
