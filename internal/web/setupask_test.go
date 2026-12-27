package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

const installPage = "https://github.com/organizations/acme/settings/installations/7"

// askSite is setupSite whose GitHub App asks for Issues with appIssues and
// whose installation has installIssues.
func askSite(t *testing.T, appIssues, installIssues string) (string, *setupHost, *http.Client) {
	t.Helper()
	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{labelRow(), requireRow("ready")}}}
	srv, app, h, c := setupSite(t, f)
	h.mu.Lock()
	h.appIssues, h.installIssues = appIssues, installIssues
	h.mu.Unlock()
	app.App.BaseURL = app.GitHub.BaseURL // the App reads setupHost too
	app.App.HTTP = app.GitHub.HTTP
	return srv.URL, h, c
}

func TestSetupAsksForLabelsInTheCard(t *testing.T) {
	t.Parallel()

	// The App asks for Issues: write; this installation hasn't accepted it
	// yet. The card's one filled button goes to the installation's own
	// page, where GitHub shows the request; "Create the label" (not
	// filled) is there for when the person comes back.
	srv, _, c := askSite(t, "write", "read")
	_, body := get(t, c, srv+"/settings?repo=acme/app&open=setup")
	// The first run's screen shows first, its buttons outlined: the card's
	// permission button is the page's next step, filled.
	inOrder(t, body, `id="first-run"`,
		"Give agents something to do",
		`<a class="button primary" href="`+installPage+`" rel="noopener noreferrer">Allow labels ↗</a>`,
		`action="/r/acme/app/setup/label" class="inline"><button type="submit" class="secondary">Create the label</button>`,
		"Open issues on GitHub ↗",
		"Creating it needs one more permission on GitHub: Issues, read and write. Accept it there, then come back and press Create the label. "+
			"Without it: on GitHub, open Issues, then Labels, then New label, and name it agent-ready.",
		"Require Mergepace&#39;s check")
	if n := strings.Count(body, "button primary") + strings.Count(body, `class="primary"`); n != 1 {
		t.Fatalf("%d filled buttons", n)
	}
}

func TestSetupLabelsWhenTheAppCantAsk(t *testing.T) {
	t.Parallel()

	// The App's owner left Issues: write out: nothing to accept, so the
	// card says how to do it by hand, with no button that would fail.
	srv, _, c := askSite(t, "read", "read")
	_, body := get(t, c, srv+"/settings?repo=acme/app&open=setup")
	inOrder(t, body, "Give agents something to do",
		"Agents take open issues labelled agent-ready, and none have it yet. Create the label, then add it to the issues agents may work on.",
		"Open issues on GitHub ↗", "On GitHub, open Issues, then Labels, then New label, and name it agent-ready.")
	if strings.Contains(body, "Allow labels") || strings.Contains(body, `action="/r/acme/app/setup/label"`) || strings.Contains(body, "Mergepace can create the label") {
		t.Fatalf("offered what can't work:\n%s", body)
	}
}

func TestSetupLabelsWhenAllowed(t *testing.T) {
	t.Parallel()

	srv, h, c := askSite(t, "write", "write")
	_, body := get(t, c, srv+"/settings?repo=acme/app&open=setup")
	inOrder(t, body, "Give agents something to do", `action="/r/acme/app/setup/label"`, "Create the label", "Open issues on GitHub ↗")
	if strings.Contains(body, "Allow labels") || strings.Contains(body, "one more permission") {
		t.Fatal("asked for a permission the installation has")
	}
	pressLabelOK(t, c, srv)
	if w := h.written(); len(w) != 1 || !strings.HasPrefix(w[0], "POST /repos/acme/app/labels") {
		t.Fatalf("written %q", w)
	}
}

func TestSetupAcceptedWithoutTheInstallationEvent(t *testing.T) {
	t.Parallel()

	// The person accepts Issues: write on GitHub and comes back before
	// GitHub's installation event (or it never reaches the server): the
	// cached read still says "read".
	srv, h, c := askSite(t, "write", "read")
	if _, body := get(t, c, srv+"/settings?repo=acme/app&open=setup"); !strings.Contains(body, "Allow labels ↗") {
		t.Fatal("no ask")
	}
	h.mu.Lock()
	h.installIssues = "write"
	h.mu.Unlock()
	// Check again reads the installation fresh: the card offers only
	// "Create the label".
	pressOK(t, c, srv, "check")
	_, body := get(t, c, srv+"/settings?repo=acme/app&open=setup")
	if strings.Contains(body, "Allow labels") || strings.Contains(body, "one more permission") ||
		!strings.Contains(body, `<button type="submit" class="primary">Create the label</button>`) {
		t.Fatalf("after Check again:\n%s", body)
	}

	// Pressing "Create the label" at once, without Check again, works too.
	srv, h, c = askSite(t, "write", "read")
	get(t, c, srv+"/settings?repo=acme/app&open=setup")
	h.mu.Lock()
	h.installIssues = "write"
	h.mu.Unlock()
	pressLabelOK(t, c, srv)
	if w := h.written(); len(w) != 1 || !strings.HasPrefix(w[0], "POST /repos/acme/app/labels") {
		t.Fatalf("written %q", w)
	}
}

func TestSetupLabelRefusedLinksToTheInstallation(t *testing.T) {
	t.Parallel()

	// GitHub refuses the label though the installation looked allowed (it
	// was changed since): the card links to where to accept it.
	srv, h, c := askSite(t, "write", "write")
	h.mu.Lock()
	h.label = http.StatusForbidden
	h.mu.Unlock()
	code, _, body := press(t, c, srv, "label")
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("code %d", code)
	}
	// The App still has the cached "write": nothing to ask, so the
	// generic page, as before.
	inOrder(t, body, "Give agents something to do", "Review on GitHub ↗")

	srv, h, c = askSite(t, "write", "read")
	h.mu.Lock()
	h.label = http.StatusForbidden
	h.mu.Unlock()
	if _, _, body := press(t, c, srv, "label"); !strings.Contains(body, `href="`+installPage+`" rel="noopener noreferrer">Allow labels ↗</a>`) {
		t.Fatalf("no link to the installation:\n%s", body)
	}
}

func TestSetupAsksNothingOfNonAdmins(t *testing.T) {
	t.Parallel()

	srv, h, c := askSite(t, "write", "read")
	h.prHost.mu.Lock()
	h.octo = "write"
	h.prHost.mu.Unlock()
	_, body := get(t, c, srv+"/settings?repo=acme/app&open=setup")
	if strings.Contains(body, "Allow labels") || strings.Contains(body, "one more permission") {
		t.Fatal("a link the person can't use")
	}
}

func TestSetupRowsLabelAsk(t *testing.T) {
	t.Parallel()

	ask := &labelAsk{Label: "todo", Trip: codehost.Trip{
		Ask:  []codehost.Ask{{Need: codehost.Labels, Button: "Allow labels", Permission: "Issues, read and write"}},
		Link: installPage}}
	d := setupRows("https://github.com", "acme/app", "", []setupcheck.Row{labelRow()}, setupCan{Edit: true, Labels: ask}, nil)
	if l := d.Todo[0].Links; len(l) != 3 || l[0].Text != "Allow labels ↗" || l[0].Href != installPage || !l[0].Primary || l[0].Action != "" ||
		l[1].Text != "Create the label" || l[1].Primary || l[1].Action != "/r/acme/app/setup/label" {
		t.Fatalf("links %+v", l)
	}
	if !strings.HasSuffix(d.Todo[0].NoteDetail, "name it todo.") {
		t.Fatalf("note %q", d.Todo[0].NoteDetail)
	}
	// Unread: as before.
	d = setupRows("https://github.com", "acme/app", "", []setupcheck.Row{labelRow()}, setupCan{Edit: true, Labels: &labelAsk{Trip: codehost.Trip{Unread: true}}}, nil)
	if l := d.Todo[0].Links; len(l) != 2 || l[0].Text != "Create the label" || d.Todo[0].NoteDetail != "" {
		t.Fatalf("unread: %+v", d.Todo[0])
	}
	// The label exists (only the issues lack it): nothing to ask.
	r := labelRow()
	r.Detail = "Agents take open issues labelled agent-ready, and none have it yet. Add it to the issues agents may work on."
	d = setupRows("https://github.com", "acme/app", "", []setupcheck.Row{r}, setupCan{Edit: true, Labels: ask}, nil)
	if l := d.Todo[0].Links; len(l) != 1 || d.Todo[0].NoteDetail != "" {
		t.Fatalf("label exists: %+v", d.Todo[0])
	}
}
