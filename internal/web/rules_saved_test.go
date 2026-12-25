package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// rulesSavedSite is a signed-in site whose first Rules load has been built
// (the person's own visit), with the code host held from then on: anything
// that still needs it can't answer, so an answer at once came from what was
// kept or saved.
func rulesSavedSite(t *testing.T) (string, *Server, *http.Client) {
	t.Helper()
	srv, app, _, c := signedInMergeSite(t)
	app.rulesFlights.keep = 0   // keep builds, as a server does
	app.rulesWait = time.Minute // the first visit is the whole build
	inner := app.GitHub.HTTP.Transport
	if inner == nil {
		inner = http.DefaultTransport
	}
	host := &heldHost{inner: inner, release: make(chan struct{}), armed: make(chan struct{})}
	t.Cleanup(func() { close(host.release) })
	app.GitHub.HTTP.Transport = host
	code, b := get(t, c, srv.URL+"/r/acme/app/rules")
	if code != http.StatusOK || !strings.Contains(b, "Merge rules") {
		t.Fatalf("first visit: %d\n%s", code, b)
	}
	close(host.armed)
	app.rulesWait = noWait // from now on, only what's kept answers
	return srv.URL, app, c
}

// #4200: a second visit within the keep time answers with the full page on
// the first response, without asking the code host again.
func TestRulesSecondVisitIsFullAtOnce(t *testing.T) {
	t.Parallel()

	url, _, c := rulesSavedSite(t)
	code, b := get(t, c, url+"/r/acme/app/rules")
	if code != http.StatusOK || !strings.Contains(b, "Merge rules") || strings.Contains(b, "Updating the rest from") || strings.Contains(b, "Checking") {
		t.Fatalf("second visit isn't the full page:\n%s", b)
	}
}

// #5658: with nothing kept but the saved settings (a first visit, or after
// a deploy), the first response is the whole page drawn from them, the
// section a link opens included, and it asks for the open pull requests in
// one request, with no fixed delay and no "Updating the rest" line.
func TestRulesColdLoadIsFullFromSaved(t *testing.T) {
	t.Parallel()

	url, app, c := rulesSavedSite(t)
	app.dropRules("acme/app") // as a deploy: nothing kept
	code, b := get(t, c, url+"/r/acme/app/rules?open=agent-rules")
	if code != http.StatusOK {
		t.Fatalf("cold load: %d", code)
	}
	for _, want := range []string{"Merge rules", `id="rules-form"`, "Reading your open pull requests from", `hx-trigger="load"`} {
		if !strings.Contains(b, want) {
			t.Errorf("cold load lacks %q", want)
		}
	}
	if strings.Contains(b, "Updating the rest from") || strings.Contains(b, "Checking") || strings.Contains(b, "delay:") {
		t.Errorf("cold load is the short page or still waits:\n%s", b)
	}
}

// #4200: whatever changes what Rules shows drops the kept build, so the next
// load never shows the one from before it: a save of the rules, a pull
// request's decision, an access change from a webhook.
func TestRulesChangeDropsKeptBuild(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(*Server){
		"rules saved":      func(s *Server) { s.forgetMerge("acme/app") },
		"settings changed": func(s *Server) { s.SettingsChangedElsewhere("acme/app") },
		"pull request":     func(s *Server) { s.forgetPR("acme/app", 7) },
		"access (repo)":    func(s *Server) { s.dropAccessFacts(context.Background(), []string{factPerm}, "acme/app") },
		"access (owner)":   func(s *Server) { s.dropAccessFacts(context.Background(), []string{factRequire}, "acme/") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			url, app, c := rulesSavedSite(t)
			if _, b := get(t, c, url+"/r/acme/app/rules"); !strings.Contains(b, "Merge rules") {
				t.Fatalf("not kept before the change:\n%s", b)
			}
			change(app)
			_, b := get(t, c, url+"/r/acme/app/rules")
			// Not the build from before: drawn from saved state again (or, with
			// the access answer dropped too, the short page).
			if !strings.Contains(b, "Reading your open pull requests from") && !strings.Contains(b, "Updating the rest from") {
				t.Fatalf("the build from before the change was shown:\n%s", b)
			}
		})
	}
}

// #4200: another repository's change leaves this one's kept build alone.
func TestRulesOtherRepoChangeKeepsBuild(t *testing.T) {
	t.Parallel()

	url, app, c := rulesSavedSite(t)
	app.forgetMerge("acme/other")
	if _, b := get(t, c, url+"/r/acme/app/rules"); !strings.Contains(b, "Merge rules") {
		t.Fatalf("another repository's change dropped this build:\n%s", b)
	}
}

// #4200: the kept builds stay bounded: at the cap, the oldest finished one
// goes and the set never grows past it.
func TestRulesKeptBuildsStayBounded(t *testing.T) {
	t.Parallel()

	var set rulesFlightSet
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	for i := 0; i < rulesFlightMax+50; i++ {
		now = now.Add(time.Millisecond)
		k := "acme/app|" + strconv.Itoa(i) + "||"
		fl, start, full := set.join(k, now)
		if !start || full {
			t.Fatalf("build %d: start %v full %v", i, start, full)
		}
		fl.status = http.StatusOK
		set.finish(k, fl, now)
		if len(set.m) > rulesFlightMax {
			t.Fatalf("%d kept after %d builds, cap %d", len(set.m), i+1, rulesFlightMax)
		}
	}
	if _, start, _ := set.join("acme/app|0||", now); !start {
		t.Fatal("the oldest build was still kept at the cap")
	}
	last := "acme/app|" + strconv.Itoa(rulesFlightMax+49) + "||"
	if _, start, _ := set.join(last, now); start {
		t.Fatal("the newest build was dropped at the cap")
	}
}

// savedRulesPage draws the Rules page for address from kept state alone
// (rulesFromSaved) as the signed-in person c, and returns the answer with
// the code host calls it made.
func savedRulesPage(t *testing.T, srv string, app *Server, c *http.Client, address string) (ok bool, body string, calls []string) {
	t.Helper()
	inner := app.GitHub.HTTP.Transport
	if inner == nil {
		inner = http.DefaultTransport
	}
	count := &hostCalls{next: inner}
	app.GitHub.HTTP.Transport = count
	req := httptest.NewRequest(http.MethodGet, address, nil)
	req.SetPathValue("owner", "acme")
	req.SetPathValue("name", "app")
	u, _ := url.Parse(srv)
	for _, ck := range c.Jar.Cookies(u) {
		req.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	ok = app.rulesFromSaved(rec, req, "acme/app", 0)
	return ok, rec.Body.String(), count.take()
}

// #5658: a first load with saved state is the whole page, the section a
// link opens included, with no "Updating the rest" line, and it makes no
// code host call. Only the open pull requests wait, and the page asks again
// by itself.
func TestRulesFromSavedIsFullAndAsksNothing(t *testing.T) {
	t.Parallel()

	for _, link := range []string{"/r/acme/app/rules", "/r/acme/app/rules?open=agent-rules", "/r/acme/app/rules?open=principles", "/r/acme/app/rules?open=planner&nt_open=docs"} {
		t.Run(link, func(t *testing.T) {
			t.Parallel()
			url, app, c := rulesSavedSite(t)
			ok, b, calls := savedRulesPage(t, url, app, c, link)
			if !ok {
				t.Fatal("answered with the short page")
			}
			for _, want := range []string{"Merge rules", `id="rules-form"`, "Reading your open pull requests from", `hx-get="/r/acme/app/rules?`, `hx-trigger="load"`} {
				if !strings.Contains(b, want) {
					t.Errorf("page lacks %q", want)
				}
			}
			if strings.Contains(b, "Updating the rest from") {
				t.Error("the short page's line is shown")
			}
			if len(calls) != 0 {
				t.Errorf("%d code host calls: %v", len(calls), calls)
			}
			if strings.Contains(link, "open=agent-rules") && !strings.Contains(b, `id="more-agent-rules"`) {
				t.Error("the agent rules section isn't there")
			}
		})
	}
}

// #5658: with no kept answer about the person's access, the short page
// answers, never a page that might hide or show a button on a guess.
func TestRulesFromSavedNeedsKeptAccess(t *testing.T) {
	t.Parallel()

	url, app, c := rulesSavedSite(t)
	app.permMu.Lock()
	app.perms = nil
	app.permMu.Unlock()
	if ok, b, _ := savedRulesPage(t, url, app, c, "/r/acme/app/rules"); ok {
		t.Fatalf("a page was drawn without kept access:\n%s", b)
	}
}
