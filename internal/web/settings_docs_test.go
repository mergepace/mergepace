package web

import (
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/settings"
)

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// teamSite is settingsSite whose git host also lists the repository's files
// (docs/, internal/, cmd/ and a dot-folder), counting those reads.
func teamSite(t *testing.T) (*httptest.Server, *Server, *atomic.Int64) {
	t.Helper()
	host := fakeHost(t)
	t.Cleanup(host.Close)
	var trees atomic.Int64
	front := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/branches/main" {
			io.WriteString(w, `{"commit":{"sha":"c1"}}`)
			return
		}
		if r.URL.Path == "/repos/acme/app/git/trees/c1" {
			trees.Add(1)
			io.WriteString(w, `{"tree":[{"path":"README.md"},{"path":"cmd"},{"path":"cmd/main.go"},{"path":"docs/a.md"},{"path":".github/x.yml"},{"path":"internal/a/b.go"},{"path":"internal/c.go"}],"truncated":false}`)
			return
		}
		githubtest.Proxy(host).ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	site, app := settingsSite(t)
	app.GitHub = &github.Client{BaseURL: front.URL, HTTP: githubtest.HTTP(front)}
	return site, app, &trees
}

var rulesHiddenRe = regexp.MustCompile(`<input type="hidden"(?: form="rules-form")? name="([^"]+)" value="([^"]*)"`)

// Rules' one Save carries what is changed on Agents now, so changing something
// else there never turns off docs tasks or drops what agents are told.
func TestRulesSaveKeepsWhatAgentsHolds(t *testing.T) {
	t.Parallel()

	site, app, _ := teamSite(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.DocsTasks, st.DocsWatch, st.ReleaseNotes, st.Instructions = "on", []string{"internal/**", "gone/**"}, "weekly", "Be brief."
		st.ClaimMinutes, st.TargetMergeHours, st.Planner, st.QA = 90, 3.5, "questions", "daily"
	}); err != nil {
		t.Fatal(err)
	}
	before := app.Settings.For("acme/app")
	_, page := get(t, noFollow(), site.URL+"/r/acme/app/rules?open=more")
	lacks(t, page, `name="planner"`, `name="qa"`, `name="improver"`, "More roles")
	has(t, page, `href="/r/acme/app/agents"`)
	f := url.Values{"repo": {"acme/app"}, "action": {"save_all"}, "handout": {"1"}, "hv": {fieldAfter(page, `name="hv" value="`, `"`)}, "label": {"todo"}}
	block := page[strings.Index(page, `id="handout-fields"`):]
	for _, m := range rulesHiddenRe.FindAllStringSubmatch(block, -1) {
		f.Add(m[1], html.UnescapeString(m[2]))
	}
	if resp, body := sendForm(t, noFollow(), site.URL, f); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d\n%s", resp.StatusCode, body)
	}
	got := app.Settings.For("acme/app")
	if got.Label != "todo" {
		t.Fatalf("the label wasn't saved: %q", got.Label)
	}
	got.Label, got.UpdatedAt, got.UpdatedBy = before.Label, before.UpdatedAt, before.UpdatedBy
	if !slices.Equal(got.DocsWatch, before.DocsWatch) || got.DocsTasks != "on" || got.ReleaseNotes != "weekly" || got.Instructions != "Be brief." || got.ClaimMinutes != 90 ||
		got.TargetMergeHours != 3.5 || got.Planner != "questions" || got.QA != "daily" {
		t.Errorf("a save on Rules changed what is on Agents:\n%+v\nwas\n%+v", got, before)
	}
}

// Turning docs tasks or release notes on shows "Looser:" first and saves
// nothing until "Use it"; turning them off needs no confirmation; values
// equal to the server's are not stored.
func TestSettingsDocsAndReleaseNotes(t *testing.T) {
	t.Parallel()

	site, app, _ := teamSite(t)
	c := noFollow()
	f := goodForm()
	f.Set("docs_tasks", "on")
	f.Add("docs_watch", "internal/**")
	f.Set("release_notes", "every_20_merges")
	resp, body := sendForm(t, c, site.URL, f)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Looser: docs tasks are on") || !strings.Contains(body, "Looser: release notes are on") {
		t.Fatalf("on: %d, want both Looser lines:\n%s", resp.StatusCode, body)
	}
	if _, ok := app.Settings.Get("acme/app"); ok {
		t.Fatal("saved before it was confirmed")
	}
	f.Set("confirm", looserKey([]string{
		"Looser: docs tasks are on. After a merge that changes the watched folders and no docs, Mergepace makes a task for an agent, which can start one (up to 10 a day).",
		"Looser: release notes are on. Mergepace makes a release-notes task every 20 merges, which can start an agent."}))
	if resp, body := sendForm(t, c, site.URL, f); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("confirmed: %d\n%s", resp.StatusCode, body)
	}
	got, _ := app.Settings.Get("acme/app")
	cfg := app.Settings.Config("acme/app")
	if got.DocsTasks != "on" || !cfg.DocsTasksOn() || cfg.Docs.Watch[0] != "internal/**" || got.DocsPaths != nil || got.ReleaseNotesPath != "" {
		t.Fatalf("saved %+v, config %+v", got, cfg)
	}
	if weekly, every, on := cfg.ReleaseNotesEvery(); weekly || every != 20 || !on {
		t.Errorf("release notes %v %d %v", weekly, every, on)
	}
	// Off: no confirmation.
	off := goodForm()
	off.Add("docs_watch", "internal/**")
	if resp, body := sendForm(t, c, site.URL, off); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("off: %d\n%s", resp.StatusCode, body)
	}
	if cfg := app.Settings.Config("acme/app"); cfg.DocsTasksOn() || cfg.ReleaseNotes != "off" {
		t.Errorf("not off: %+v", cfg)
	}
	// A value that can't be read is refused with words, nothing saved.
	bad := goodForm()
	bad.Set("release_notes", "every_3_merges")
	if resp, body := sendForm(t, c, site.URL, bad); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "Release notes must be") {
		t.Errorf("bad value: %d\n%s", resp.StatusCode, body)
	}
}

// Only admins change them: a person with write access is refused and
// nothing is saved.
func TestSettingsDocsNeedAdmin(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "write")
	browser, _ := signIn(t, site, "good")
	f := goodForm()
	f.Set("docs_tasks", "on")
	f.Add("docs_watch", "cmd/**")
	f.Set("release_notes", "weekly")
	if resp, _ := sendForm(t, browser, site.URL, f); resp.StatusCode != http.StatusForbidden {
		t.Errorf("not an admin: %d, want 403", resp.StatusCode)
	}
	if _, ok := app.Settings.Get("acme/app"); ok {
		t.Error("saved without admin access")
	}
}
