package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// hxRulesPost posts a form as htmx does from the Rules page's Save: it
// targets the page body (HX-Target), and does not follow a redirect.
func hxRulesPost(t *testing.T, c *http.Client, site, path string, v url.Values) (*http.Response, string) {
	t.Helper()
	return hxBodyPost(t, c, site, path, rulesBodyID, v)
}

// hxBodyPost is a press that swaps the page's body, the element called target.
func hxBodyPost(t *testing.T, c *http.Client, site, path, target string, v url.Values) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", target)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// #2982: with script, the Rules page's Save, "Use it" and "Use the
// defaults" swap only the page body: a save answers with it (200, never
// kept, no page around it), a refused save too, with the problem inside.
// The buttons keep their form attributes for use without script.
func TestRulesSaveSwapsOnlyTheBody(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	_, page := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	for _, want := range []string{`id="rules-body"`, `formaction="/r/acme/app/settings" name="action" hx-post="/r/acme/app/settings" hx-include="#rules-form" hx-target="#rules-body" hx-swap="outerHTML" hx-sync="this:drop" value="save_all" class="secondary">Save`} {
		if !strings.Contains(page, want) {
			t.Fatalf("Rules page lacks %q:\n%s", want, page)
		}
	}
	answered := func(resp *http.Response, b string) bool {
		return isPartialAnswer(resp, b, `<div id="rules-body"`)
	}
	// Saved: the body, with its "Saved." line, not a redirect.
	f := goodForm()
	f.Set("label", "go")
	resp, b := hxRulesPost(t, c, site.URL, "/r/acme/app/settings", f)
	if !answered(resp, b) || !strings.Contains(b, "Saved. Agents get the new settings") {
		t.Fatalf("save: %d %q\n%s", resp.StatusCode, resp.Header.Get("Cache-Control"), b)
	}
	if got := app.Settings.Config("acme/app").Tasks.Label; got != "go" {
		t.Fatalf("label %q, want go", got)
	}
	// Refused (a label that is another label): 200 with the problem inside.
	f.Set("question_label", "go")
	resp, b = hxRulesPost(t, c, site.URL, "/r/acme/app/settings", f)
	if !answered(resp, b) || !strings.Contains(b, `role="alert"`) || strings.Contains(b, "Saved. Agents get the new settings") {
		t.Fatalf("refused save: %d\n%s", resp.StatusCode, b)
	}
	// "Use the defaults": the body again, saying so.
	resp, b = hxRulesPost(t, c, site.URL, "/r/acme/app/settings", url.Values{"repo": {"acme/app"}, "action": {"reset"}})
	if !answered(resp, b) {
		t.Fatalf("reset: %d\n%s", resp.StatusCode, b)
	}
	// Without script: as before, a redirect.
	if resp, _ := sendForm(t, c, site.URL, goodForm()); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("no script: %d", resp.StatusCode)
	}
}

// Every label field is a choice from the repository's labels with the saved
// one selected; a saved label that isn't on the repository shows marked, and
// typing another name is folded under the choice.
func TestRulesLabelFieldsArePickers(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	for _, f := range []string{"label", "urgent_label", "strong_label", "light_label", "question_label"} {
		if !strings.Contains(body, `<select id="`+f+`" name="`+f+`" form="rules-form">`) {
			t.Errorf("%s isn't a choice:\n%s", f, body)
		}
		if strings.Contains(body, `<input id="`+f+`" `) {
			t.Errorf("%s is still a typed box", f)
		}
	}
	// The task label is saved as ready, which the fake repository lacks.
	if !strings.Contains(body, `<option value="agent-ready" selected>agent-ready (not on the repository yet)</option>`) {
		t.Errorf("the saved label isn't shown marked:\n%s", body)
	}
	if !strings.Contains(body, `<option value="docs">docs</option>`) || strings.Count(body, "Type another name") < 5 {
		t.Errorf("the repository's labels or the folded typing are missing:\n%s", body)
	}
	// A saved label that is on the repository is selected, not marked.
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.Label = "docs" }); err != nil {
		t.Fatal(err)
	}
	_, body = get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `<option value="docs" selected>docs</option>`) || strings.Contains(body, "docs (not on the repository yet)") {
		t.Errorf("a label on the repository:\n%s", body)
	}
}

// When the labels can't be read, the label fields are the typed boxes.
func TestRulesLabelFieldsTypedWhenLabelsUnreadable(t *testing.T) {
	t.Parallel()

	host := fakeHost(t)
	t.Cleanup(host.Close)
	front := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/labels" {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		githubtest.Proxy(host).ServeHTTP(w, r)
	}))
	site, app := settingsSite(t)
	app.GitHub = &github.Client{BaseURL: front.URL, HTTP: githubtest.HTTP(front)}
	_, body := get(t, noFollow(), site.URL+"/r/acme/app/rules?open=more")
	for _, want := range []string{`<input id="label" name="label" value="agent-ready" maxlength="50" required form="rules-form">`,
		`<input id="question_label" name="question_label" value="" maxlength="50" form="rules-form">`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %s:\n%s", want, body)
		}
	}
	if strings.Contains(body, `<select id="label"`) || strings.Contains(body, "Type another name") {
		t.Error("a choice is shown while the labels can't be read")
	}
}

// A name typed under "Type another name" is saved over the choice, and
// renaming the question label that way still asks "Looser:" first.
func TestRulesLabelTypedNameWinsAndAsksLooser(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	f := goodForm()
	f["label"] = []string{"docs", "brand-new"} // the choice, then the typed name
	if resp, body := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d %s", resp.StatusCode, body)
	}
	if got := app.Settings.Config("acme/app").Tasks.Label; got != "brand-new" {
		t.Fatalf("task label %q, want the typed brand-new", got)
	}
	f["label"] = []string{"docs", ""} // typed box left empty: the choice counts
	if resp, _ := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	if got := app.Settings.Config("acme/app").Tasks.Label; got != "docs" {
		t.Fatalf("task label %q, want the choice docs", got)
	}
	f["question_label"] = []string{"security", "on-hold"}
	resp, body := sendForm(t, c, site.URL, f)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Looser: the question label was") {
		t.Fatalf("rename: %d, want the Looser line:\n%s", resp.StatusCode, body)
	}
	if got := app.Settings.Config("acme/app").Tasks.QuestionLabel; got != "needs-answer" {
		t.Fatalf("saved before confirming: %q", got)
	}
}

// A save whose redirect names a place on the page (#handout) never scrolls
// there: the page stays where the person pressed, and app.js shows what was
// saved on screen (e2e/staysput.mjs).
func TestRulesBodyWriterNeverScrolls(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	rec.Header().Set("Location", "/r/acme/app/rules?x=1#handout")
	req := httptest.NewRequest(http.MethodPost, "/r/acme/app/settings", nil)
	func() {
		defer func() { _ = recover() }() // rulesPage needs a full server; the headers are set before it
		(&rulesBodyWriter{ResponseWriter: rec, s: &Server{}, r: req}).WriteHeader(http.StatusSeeOther)
	}()
	if got := rec.Header().Get("HX-Reswap"); got != "" || rec.Header().Get("Location") != "" {
		t.Errorf("HX-Reswap %q, Location %q, want neither", got, rec.Header().Get("Location"))
	}
}

// A post from the Rules page sends brake=1 and no rule lines: a changed
// reviewer list counts as not saved yet, an unchanged form does not (#3520).
func TestRulesChangedWithoutRuleLines(t *testing.T) {
	t.Parallel()

	saved, _ := mergerule.Preset("people_approve")
	post := func(v url.Values) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(v.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if rulesChanged(post(url.Values{"x": {"1"}}), saved) {
		t.Error("a post with no rules form counts as changed")
	}
	if !rulesChanged(post(url.Values{"brake": {"1"}, "reviewers": {"someone"}}), saved) {
		t.Error("a changed trusted reviewer on the Merging page is dropped")
	}
}
