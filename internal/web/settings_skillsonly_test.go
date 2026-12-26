package web

import (
	"net/http"
	"strings"
	"testing"
)

// Only these skills on the repository's own Merging page (#965): off by
// default, turning it on saves at once, turning it off lists a "Looser:"
// line first, and a value that isn't yes or no saves nothing.
func TestRulesSkillsOnly(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `<input type="hidden" name="skills_only" value="no" form="rules-form">`) ||
		strings.Contains(body, `name="skills_only" value="yes" checked`) {
		t.Fatalf("default: the row is missing or already on\n%s", body)
	}
	on := func() bool { return app.Settings.For("acme/app").Apply(app.Settings.Base).SkillsOnly }

	// A value that isn't yes or no saves nothing.
	v := openRules(t, c, site.URL)
	v["skills_only"] = []string{"sometimes"}
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode == http.StatusSeeOther || on() {
		t.Fatalf("unreadable value: %d, on %v\n%s", resp.StatusCode, on(), body)
	}

	// On: stricter, saved at once.
	v = openRules(t, c, site.URL)
	v["skills_only"] = []string{"no", "yes"}
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("on: %d\n%s", resp.StatusCode, body)
	}
	if !on() {
		t.Fatal("skills_only not saved")
	}
	if _, body := get(t, c, site.URL+"/r/acme/app/rules?open=more"); !strings.Contains(body, `name="skills_only" value="yes" checked`) {
		t.Error("the page doesn't show it on")
	}

	// Off: the Looser: line first, then saved.
	v = openRules(t, c, site.URL)
	v["skills_only"] = []string{"no"}
	resp, body := sendForm(t, c, site.URL, v)
	confirm, action, ok := confirmIn(body)
	if resp.StatusCode != http.StatusConflict || !ok || !strings.HasPrefix(confirm, "Looser: agents may use skills") {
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
		t.Fatal("skills_only still on")
	}
}
