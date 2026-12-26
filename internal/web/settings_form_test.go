package web

import (
	"net/http"
	"strings"
	"testing"
)

// Folders with nothing open first on the Merging page (#6680): on by default,
// switching it off lists a "Looser:" line first, switching it on saves at
// once, the hand-out form's own save (which doesn't send it) keeps it, and
// a value that isn't yes or no saves nothing.
func TestRulesFoldersFirst(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	for _, want := range []string{`<input type="hidden" name="folders_first" value="no" form="rules-form">`,
		`<input type="checkbox" name="folders_first" value="yes" checked form="rules-form">`} {
		if !strings.Contains(body, want) {
			t.Errorf("default: no %s", want)
		}
	}
	on := func() bool { return app.Settings.For("acme/app").Apply(app.Settings.Base).FoldersFirstOn() }

	// Off: the Looser: line first, then saved.
	v := openRules(t, c, site.URL)
	if got := v["folders_first"]; len(got) != 2 || got[0] != "no" || got[1] != "yes" {
		t.Fatalf("the page sends folders_first %q", v["folders_first"])
	}
	v["folders_first"] = []string{"no"}
	resp, body := sendForm(t, c, site.URL, v)
	confirm, action, ok := confirmIn(body)
	want := "Looser: Mergepace no longer hands out tasks in folders with nothing open first, so pull requests may queue behind each other in one folder."
	if resp.StatusCode != http.StatusConflict || !ok || confirm != want {
		t.Fatalf("off: %d, Looser: %q\n%s", resp.StatusCode, confirm, body)
	}
	if !on() {
		t.Fatal("off saved before Use it")
	}
	w := pageForm(t, body)
	w.Set("repo", "acme/app")
	w.Set("action", action)
	if resp, body := sendForm(t, c, site.URL, w); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("Use it: %d\n%s", resp.StatusCode, body)
	}
	if on() {
		t.Fatal("folders first still on")
	}
	if _, body := get(t, c, site.URL+"/r/acme/app/rules?open=more"); strings.Contains(body, `name="folders_first" value="yes" checked`) {
		t.Error("the page shows it on")
	}

	// The hand-out form's own save doesn't send it: kept off.
	v = openRules(t, c, site.URL)
	v.Set("action", "save")
	v.Del("folders_first")
	v.Set("label", "go")
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("own save: %d\n%s", resp.StatusCode, body)
	}
	if on() {
		t.Fatal("own save turned it on")
	}

	// A value that isn't yes or no saves nothing.
	v = openRules(t, c, site.URL)
	v["folders_first"] = []string{"sometimes"}
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode == http.StatusSeeOther || on() {
		t.Fatalf("unreadable value: %d, on %v\n%s", resp.StatusCode, on(), body)
	}

	// On again: stricter, saved at once.
	v = openRules(t, c, site.URL)
	v["folders_first"] = []string{"no", "yes"}
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("on: %d\n%s", resp.StatusCode, body)
	}
	if !on() {
		t.Fatal("folders first not on")
	}
}
