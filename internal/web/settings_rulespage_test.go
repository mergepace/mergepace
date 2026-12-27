package web

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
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
