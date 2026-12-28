package web

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/setupcheck"
)

// "Require Mergepace's check" blocked by the plan can't be done by a
// person, so the badge doesn't count it, put off or not.
func TestSetupTabDoesNotCountPlanBlockedRequire(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "admin")
	app.firstLabels.noteDone("acme/app")
	req := setupcheck.Row{Key: putOffRequired, State: setupcheck.Problem, Problem: string(setupcheck.RequirePlan), Title: "Require"}
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{req, row(setupcheck.KeyTests, setupcheck.Problem, "Tests")}}
	if todo, _ := app.setupTab(context.Background(), "acme/app"); todo != 1 {
		t.Fatalf("todo %d, want 1 (only the tests row)", todo)
	}
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{req}}
	if todo, _ := app.setupTab(context.Background(), "acme/app"); todo != 0 {
		t.Fatalf("todo %d, want 0", todo)
	}
	_ = site
}

func TestSetupRequireButtonsNeedSignIn(t *testing.T) {
	t.Parallel()

	// Without sign-in Mergepace can't ask GitHub who presses: the page offers
	// the steps by hand, not the button, and a post is refused.
	d := setupRows("https://github.com", "acme/app", "", []setupcheck.Row{requireRow("ready"), labelRow()}, setupCan{Edit: true}, nil)
	for _, r := range d.Todo {
		for _, l := range r.Links {
			if l.Text == "Require it" {
				t.Fatal("Require it without sign-in")
			}
		}
	}
	if !d.Todo[0].Manual || len(d.Todo[1].Links) != 2 {
		t.Fatalf("rows: %+v", d.Todo)
	}
}

// A refusal another server copy noted blocks Setup's "Require it" too,
// though this copy never had one (fail closed); a post GitHub took since
// lets it through.
func TestSetupRequireRefusedByNotedRefusal(t *testing.T) {
	t.Parallel()

	rf := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{labelRow(), requireRow("ready")}}}
	f := &notingSetup{refreshingSetup: rf}
	srv, app, h, c := setupSite(t, rf)
	app.Setup = f
	f.Note(context.Background(), "acme/app", setupcheck.Noted{CheckPosted: setupcheck.No, CheckPostedAt: setupChecked})
	if app.checkOff("acme/app") {
		t.Fatal("this copy has a refusal of its own: the test needs only the noted one")
	}
	code, _, body := press(t, c, srv.URL, "require")
	if code != http.StatusConflict || !strings.Contains(body, "GitHub refuses Mergepace&#39;s check on this repository") {
		t.Fatalf("require with a noted refusal: %d\n%s", code, body)
	}
	if w := h.written(); len(w) != 0 {
		t.Fatalf("require with a noted refusal wrote %q", w)
	}
	f.Note(context.Background(), "acme/app", setupcheck.Noted{CheckPosted: setupcheck.Yes, CheckPostedAt: setupChecked.Add(time.Minute)})
	pressOK(t, c, srv.URL, "require")
	if w := h.written(); len(w) != 1 || !strings.HasPrefix(w[0], "POST /repos/acme/app/rulesets ") {
		t.Fatalf("require after a post: %q", w)
	}
}

// The Rules page's "Require it" counts a refusal another server copy noted
// too (requireMergeCheck reads checkRefused), and both pages report a bad
// bypass request (422) before a refused check (409).
func TestRequireRefusedOnRulesAndBadBypassFirst(t *testing.T) {
	t.Parallel()

	rf := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{labelRow(), requireRow("ready")}}}
	f := &notingSetup{refreshingSetup: rf}
	srv, app, h, c := setupSite(t, rf)
	app.Setup = f
	f.Note(context.Background(), "acme/app", setupcheck.Noted{CheckPosted: setupcheck.No, CheckPostedAt: setupChecked})
	send := func(path string, form url.Values) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(form.Encode()))
		req.Header.Set("Origin", srv.URL)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	for _, path := range []string{"/r/acme/app/settings/merge/require", "/r/acme/app/setup/require"} {
		code, body := send(path, url.Values{})
		if code != http.StatusConflict || !strings.Contains(body, "GitHub refuses Mergepace&#39;s check on this repository") {
			t.Fatalf("%s with a noted refusal: %d\n%s", path, code, body)
		}
		code, body = send(path, url.Values{"admin_bypass": {"1"}})
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, "Nothing was changed. This is looser:") {
			t.Fatalf("%s with an unconfirmed bypass and a noted refusal: %d, want the bad request first\n%s", path, code, body)
		}
	}
	if w := h.written(); len(w) != 0 {
		t.Fatalf("wrote %q", w)
	}
}
