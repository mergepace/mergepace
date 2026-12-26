package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The page lists what it does in order, asks first, and lists what it
// can't remove; the Rules tab leads to it.
func TestStopPage(t *testing.T) {
	t.Parallel()

	srv, _, h, c, issue, _, _ := stopSite(t)
	_, body := get(t, c, srv+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `href="/settings?repo=acme/app&amp;open=leave"`) {
		t.Fatalf("no way to the page from Rules\n%s", body)
	}
	_, body = get(t, c, srv+"/settings?repo=acme/app&open=leave")
	inOrder(t, body, "Stop using Mergepace", "Pauses everything", "Stops requiring Mergepace", "Closes the status issue",
		"Removes 1 connection", "Cancels 1 access key", "To come back: new keys and connections", `class="ask-first"`, `action="/r/acme/app/stop"`,
		"What Mergepace can't remove", "task label", "Workflow files", "Secrets", "Scheduled tasks", "mergepace logout")
	if len(h.written()) != 0 || len(issue.edits) != 0 {
		t.Fatalf("showing the page changed something: %q %q", h.written(), issue.edits)
	}
}

// A pause with an end doesn't keep the status issue closed.
func TestStatusIssueReopensAfterATimedPause(t *testing.T) {
	t.Parallel()

	_, app, _, _, issue, _, _ := stopSite(t)
	if _, err := app.setPause("acme/app", "octo", app.Now().Add(1e12), mayResume); err != nil {
		t.Fatal(err)
	}
	issue.open = false
	app.putStatusIssue(context.Background(), "acme/app", []waitingLine{{Text: "Something waits"}})
	if !issue.open {
		t.Fatal("a timed pause kept the issue closed")
	}
}

// The page lists only what exists in this repository, with counts, and its
// Help is the stop-using how-to, not the Rules tab's (#3054).
func TestStopPageListsWhatExists(t *testing.T) {
	t.Parallel()

	srv, app, h, c, issue, fl, _ := stopSite(t)
	_, body := get(t, c, srv+"/settings?repo=acme/app&open=leave")
	for _, want := range []string{"Removes 1 connection and its secret.", "Cancels 1 access key for this repository.", "To come back: new keys and connections."} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q\n%s", want, body)
		}
	}
	if !strings.Contains(body, `role="menuitem" href="/docs/how-to/stop-using"`) || !strings.Contains(body, `href="/docs/how-to/stop-using"`) || strings.Contains(body, `href="/docs/how-to/set-merge-rules-solo"`) {
		t.Fatalf("Help isn't the stop-using how-to\n%s", body)
	}
	// Nothing to stop requiring, no open status issue, no launchers.
	h.prHost.mu.Lock()
	h.sets, h.rules = `[]`, `[]`
	h.prHost.mu.Unlock()
	app.forgetRequire("acme/app")
	issue.mu.Lock()
	issue.open = false
	issue.mu.Unlock()
	fl.mu.Lock()
	delete(fl.saved, "web")
	fl.mu.Unlock()
	_, body = get(t, c, srv+"/settings?repo=acme/app&open=leave")
	for _, gone := range []string{"Stops requiring Mergepace", "Closes the status issue", "Removes 1 connection", "To come back: new keys and connections"} {
		if strings.Contains(body, gone) {
			t.Fatalf("%q listed though it doesn't exist here\n%s", gone, body)
		}
	}
	for _, want := range []string{"Pauses everything", "Cancels 1 access key", "To come back: new keys."} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q\n%s", want, body)
		}
	}
}

// A refusal on a plain visit is a grey hint naming the organization; after
// a press it stays an alert.
func TestStopRefusalIsAHintOnAVisit(t *testing.T) {
	t.Parallel()

	srv, app, _, c, _, _, _ := stopSite(t)
	for _, pressed := range []bool{false, true} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, srv+"/r/acme/app/stop", nil)
		renderStopPart(t, app, rec, stopData(req.Context(), app, req, "acme/app", &leaveView{Org: &orgDeleteView{Owner: "acme", Refused: ownerUncheckedText, Pressed: pressed}}, ""))
		body := rec.Body.String()
		alert := strings.Contains(body, `role="alert">Mergepace couldn&#39;t check this account`)
		if alert != pressed {
			t.Fatalf("pressed %v: alert %v\n%s", pressed, alert, body)
		}
		if !pressed && (!strings.Contains(body, `class="hint">Mergepace can't delete acme&#39;s data here. `) && !strings.Contains(body, `class="hint">Mergepace can't delete acme's data here. `)) {
			t.Fatalf("hint doesn't name the organization\n%s", body)
		}
	}
	_ = c
}

// Just after a restart the saved keys aren't read yet: the list keeps the
// keys step (no count) and the "can't be brought back" line, as the press
// still cancels them (#3195).
func TestStopPageKeepsKeysNotReadYet(t *testing.T) {
	t.Parallel()

	srv, app, _, c, _, fl, _ := stopSite(t)
	if _, err := app.Issued.CancelRepoBy("acme/app", "x", 0, app.Now()); err != nil {
		t.Fatal(err)
	}
	fl.mu.Lock()
	delete(fl.saved, "web")
	fl.mu.Unlock()
	app.Issued.WaitForSaved()
	_, body := get(t, c, srv+"/settings?repo=acme/app&open=leave")
	for _, want := range []string{"Cancels this repository&#39;s agent keys.", "Keys can&#39;t be brought back", "To come back: new keys."} {
		if !strings.Contains(body, want) && !strings.Contains(body, strings.ReplaceAll(want, "&#39;", "'")) {
			t.Fatalf("missing %q\n%s", want, body)
		}
	}
}

// When the launchers can't be read, the step is listed without a count and
// "To come back" still names connections (#3195).
func TestStopPageKeepsLaunchersItCantRead(t *testing.T) {
	t.Parallel()

	srv, _, _, c, _, fl, _ := stopSite(t)
	fl.mu.Lock()
	fl.down = true
	fl.mu.Unlock()
	_, body := get(t, c, srv+"/settings?repo=acme/app&open=leave")
	for _, want := range []string{"Removes its connections and their secrets.", "To come back: new keys and connections."} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q\n%s", want, body)
		}
	}
}
