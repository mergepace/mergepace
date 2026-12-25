package web

import (
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// personHeldSite is a site whose task #50, held for a person, is done by
// pull request 42, which a person's own chat opened before claiming it
// (not an agent's branch, #1084).
func personHeldSite(t *testing.T, perm string) (srvURL string, app *Server, c *http.Client, book *allowBook) {
	t.Helper()
	h := &prHost{files: `[{"filename":"web/app.ts"}]`, ci: "success", reviews: `[]`, comments: `[]`, perm: "write",
		statuses: `{"state":"pending","total_count":0}`, body: "Closes #50", changed: 1, ref: "tidy-ci", author: "ann",
		headRepo: `{"full_name":"acme/app"}`, baseRepo: `{"full_name":"acme/app"}`}
	srv, app, c, book := taskSiteOn(t, h, perm, heldIssues, config.IdeasDecide)
	return srv.URL, app, c, book
}

// Today offers Allow for a held task whose open pull request a person
// opened, as for an agent's (#1084), and the press saves the allow.
func TestHeldTaskWithPersonsPullCanBeAllowed(t *testing.T) {
	t.Parallel()
	site, app, c, book := personHeldSite(t, "write")
	if w := waitsFor(t, app, "#50"); w != "-" {
		t.Fatalf("#50 is in the queue: %q", w)
	}
	_, body := get(t, c, site+"/r/acme/app/live")
	body = html.UnescapeString(body)
	if !strings.Contains(body, `#50 “CI tweak”`) || strings.Count(body, `name="task" value="#50"`) != 1 {
		t.Fatalf("Today doesn't offer one Allow for #50:\n%s", body)
	}
	code, _, msg := postNoFollow(t, c, site, "/r/acme/app/tasks/allow", url.Values{"task": {"#50"}})
	if code != http.StatusSeeOther || book.saved()["#50"] == "" {
		t.Fatalf("allow: %d %q, saved %v", code, msg, book.saved())
	}
}

// The pull request's page (and the task's) offers the same Allow and says
// what is missing: the task isn't allowed yet (#1084). A reader sees no
// button.
func TestPullPageOffersAllowForItsHeldTask(t *testing.T) {
	t.Parallel()
	site, app, c, _ := personHeldSite(t, "write")
	seedComputed(t, app)
	for _, page := range []string{"/r/acme/app/pr/42", "/r/acme/app/task/%2350"} {
		_, body := get(t, c, site+page)
		body = html.UnescapeString(body)
		if !strings.Contains(body, `action="/r/acme/app/tasks/allow" class="ui-act"><input type="hidden" name="task" value="#50">`) ||
			!strings.Contains(body, "Its pull request #42 is open, but the task isn't allowed yet.") || strings.Contains(body, "names no task") {
			t.Errorf("%s: no Allow for #50, or the wrong words:\n%s", page, body)
		}
	}

	site, app, c, _ = personHeldSite(t, "read")
	seedComputed(t, app)
	if _, b := get(t, c, site+"/r/acme/app/pr/42"); strings.Contains(b, "tasks/allow") {
		t.Fatalf("Allow shown to a reader:\n%s", b)
	}
}

// heldInWorkFor finds a row by task, or by pull request when the task
// isn't known, and never one whose Paths line can't be read.
func TestHeldInWorkFor(t *testing.T) {
	t.Parallel()
	rows := []heldRow{{Ref: "#1", PR: 0}, {Ref: "#2", PR: 7, Fix: true}, {Ref: "#3", PR: 8}}
	for _, c := range []struct {
		task string
		pr   int
		want string
	}{
		{"#3", 0, "#3"}, {"", 8, "#3"}, {"#1", 0, ""}, {"", 7, ""}, {"#2", 7, ""}, {"#9", 8, ""}, {"", 0, ""},
	} {
		h, ok := heldInWorkFor(rows, c.task, c.pr)
		if ok != (c.want != "") || h.Ref != c.want {
			t.Errorf("heldInWorkFor(%q, %d) = %q %v, want %q", c.task, c.pr, h.Ref, ok, c.want)
		}
	}
}
