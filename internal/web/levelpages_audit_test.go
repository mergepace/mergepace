package web

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// auditLevels is a level store with an audit: lines for every level of
// the kind asked, 50 at a time (a cursor is the next line's index), or
// fail as its answer.
type auditLevels struct {
	*projectPageLevels
	lines []store.AuditLine
	fail  error
}

func (a *auditLevels) AuditPage(_ context.Context, level levels.Ref, before store.AuditCursor, limit int) ([]store.AuditLine, store.AuditCursor, error) {
	if a.fail != nil {
		return nil, "", a.fail
	}
	var mine []store.AuditLine
	for _, l := range a.lines {
		if l.Level.Kind == level.Kind {
			mine = append(mine, l)
		}
	}
	from, _ := strconv.Atoi(string(before))
	from = min(from, len(mine))
	end := min(from+limit, len(mine))
	next := store.AuditCursor("")
	if end < len(mine) {
		next = store.AuditCursor(strconv.Itoa(end))
	}
	return mine[from:end], next, nil
}

// projectAuditLine is one entry kept at project Mobile app, by alice.
func projectAuditLine(what, summary string) store.AuditLine {
	return store.AuditLine{AuditEntry: store.AuditEntry{ID: 9, At: auditAt, By: store.Who{ID: "7", Login: "alice"},
		Level: levels.Ref{Kind: levels.Project, ID: apiProjectID, Name: "Mobile app"}, What: what, Summary: summary}}
}

// withAudit makes o's level store (pl) answer with lines.
func withAudit(o *levelPageSite, pl *projectPageLevels, lines ...store.AuditLine) *auditLevels {
	a := &auditLevels{projectPageLevels: pl, lines: lines}
	o.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return a })
	return a
}

// auditFold is the page's Everything changed here, up to its end.
func auditFold(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `<details class="card" id="audit"`)
	if i < 0 {
		t.Fatalf("no Everything changed here:\n%s", page)
	}
	j := strings.Index(page[i:], "</details>")
	return page[i : i+j]
}

var auditAt = time.Date(2026, 11, 20, 14, 2, 0, 0, time.UTC)

// orgAuditLines are a project deleted, two repositories moved (acme/app,
// which octo sees, and acme/secret, which octo doesn't) and a lock, each
// with words a reader may not see after its first ones.
func orgAuditLines() []store.AuditLine {
	merge, _ := levels.Lookup(levels.Merge)
	return []store.AuditLine{
		{AuditEntry: store.AuditEntry{ID: 4, At: auditAt, By: store.Who{ID: "7", Login: "alice"}, Level: apiOrg, What: "project deleted",
			Summary: "Deleted project Mobile app; its 2 repositories are now in no project. acme/secret now follows organization acme. Looser: rules for agents: 1 rule no longer sent: Keep it quiet."},
			Also: []levels.Ref{{Kind: levels.Project, ID: apiProjectID, Name: "Mobile app"}}},
		{AuditEntry: store.AuditEntry{ID: 3, At: auditAt.Add(-time.Hour), By: store.Who{ID: "8", Login: "bob"}, Level: apiOrg, What: "repository moved",
			Summary: "Moving acme/app from project Mobile app to project Client X changes: Looser: usage budgets: the budget of 900 a day is removed."},
			Also: []levels.Ref{{Kind: levels.Repo, ID: "github.com:9", Name: "acme/app"}}},
		{AuditEntry: store.AuditEntry{ID: 2, At: auditAt.Add(-2 * time.Hour), By: store.Who{ID: "8", Login: "bob"}, Level: apiOrg, What: "repository moved",
			Summary: "Moving acme/secret from project Mobile app to project Client X changes: Nothing gets looser."},
			Also: []levels.Ref{{Kind: levels.Repo, ID: "github.com:10", Name: "acme/secret"}}},
		{AuditEntry: store.AuditEntry{ID: 1, At: auditAt.Add(-3 * time.Hour), By: store.ServerWho, Level: apiOrg, What: string(levels.Merge),
			Summary: lockSummary(apiOrg, merge, levels.Locked) + " Looser: repository acme/secret applies again; it is looser than the locked value."}},
	}
}

// Rules › Everything changed here: folded, every entry with who and when;
// the organization's admins read each in full, anyone else its first
// words, with no name of a repository they can't see.
func TestLevelAuditFold(t *testing.T) {
	t.Parallel()
	o, pl := newProjectPageSite(t)
	withAudit(o, pl, orgAuditLines()...)
	_, page := o.get("/w/acme/rules")
	fold := auditFold(t, page)
	wantIn(t, "admin", fold, "Everything changed here", "alice · ", "bob · ", "Mergepace · ", `datetime="2026-11-20T14:02:00Z"`,
		"Deleted project Mobile app; its 2 repositories are now in no project. acme/secret now follows organization acme. Looser: rules for agents",
		"Moving acme/secret from project Mobile app", "Looser: repository acme/secret applies again")
	wantNotIn(t, "admin", fold, ` open>`, "Show older", "shortened", "Restore")
	if !strings.Contains(page[strings.Index(page, "Recent changes here"):], `id="audit"`) {
		t.Errorf("the fold isn't under Recent changes here")
	}
	if _, page := o.get("/w/acme/team"); strings.Contains(page, "Everything changed here") {
		t.Errorf("the fold on How much")
	}

	// A member of acme (a fresh site: the admin answer is kept a while).
	o, pl = newProjectPageSite(t)
	withAudit(o, pl, orgAuditLines()...)
	o.role(acmeMember, http.StatusOK)
	_, page = o.get("/w/acme/rules")
	fold = auditFold(t, page)
	wantIn(t, "member", fold, "Deleted project Mobile app.", "Moved acme/app.", "A repository you can't see was moved.",
		"Merge rules: locked by organization acme.", "alice · ", "bob · ",
		"Some entries are shortened here: the admins of workspace acme see each one in full.")
	wantNotIn(t, "member", fold, "acme/secret", "Keep it quiet", "900", "Looser:")
}

// "Show older" gives the next 50: in place with htmx (that page alone), a
// page with the fold open without script.
func TestLevelAuditShowOlder(t *testing.T) {
	t.Parallel()
	o, pl := newProjectPageSite(t)
	var lines []store.AuditLine
	for i := range 60 {
		lines = append(lines, store.AuditLine{AuditEntry: store.AuditEntry{ID: int64(60 - i), At: auditAt.Add(-time.Duration(i) * time.Minute),
			By: store.Who{ID: "7", Login: "alice"}, Level: apiOrg, What: "project made", Summary: fmt.Sprintf("Made project P%d.", i)}})
	}
	withAudit(o, pl, lines...)
	_, page := o.get("/w/acme/rules")
	fold := auditFold(t, page)
	wantIn(t, "first page", fold, "Made project P0.", "Made project P49.", `href="/w/acme/rules?audit=50#audit"`, `hx-get="/w/acme/rules?audit=50"`, "Show older")
	wantNotIn(t, "first page", fold, "Made project P50.")
	r := o.signedIn(httptest.NewRequest(http.MethodGet, "/w/acme/rules?audit=50", nil))
	r.Host = "localhost"
	r.Header.Set("HX-Request", "true")
	w := httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	part := html.UnescapeString(w.Body.String())
	if w.Code != http.StatusOK || strings.Contains(part, "<html") || strings.Contains(part, "Rules for every repository here") {
		t.Fatalf("htmx page: %d, want the next page alone:\n%s", w.Code, part)
	}
	wantIn(t, "htmx page", part, `class="audit-page"`, "Made project P50.", "Made project P59.")
	wantNotIn(t, "htmx page", part, "Made project P49.", "Show older")
	_, page = o.get("/w/acme/rules?audit=50")
	fold = auditFold(t, page)
	wantIn(t, "plain page", fold, `id="audit" open>`, "Made project P50.")
	wantNotIn(t, "plain page", fold, "Made project P0.", "Show older")
}

// A read that fails says so in words, with the rest of the page as it is;
// someone who can't open the Rules tab gets no list.
func TestLevelAuditStates(t *testing.T) {
	t.Parallel()
	o, opl := newProjectPageSite(t)
	a := withAudit(o, opl)
	_, page := o.get("/w/acme/rules")
	wantIn(t, "none", auditFold(t, page), "Nothing has changed here yet.")
	a.fail = errors.New("db down")
	_, page = o.get("/w/acme/rules")
	wantIn(t, "failed", auditFold(t, page), "Couldn't read the changes. Reload the page in 1 minute.")
	wantIn(t, "failed", page, "Rules for every repository here")

	// A project of repositories octo can't see: no page, so no list.
	p, pl := newProjectPageSite(t)
	withAudit(p, pl, orgAuditLines()...)
	pl.setRepos("acme/secret")
	p.role(acmeMember, http.StatusOK)
	if code, page := p.get(projectPage); code != http.StatusNotFound || strings.Contains(page, "Everything changed here") {
		t.Errorf("project octo can't see: %d\n%s", code, page)
	}
	if code, page := p.get(projectPage + "?audit=1"); code != http.StatusNotFound || strings.Contains(page, "Moving") {
		t.Errorf("a page of it: %d\n%s", code, page)
	}
	// One octo sees: the project's own entries, its name from the level.
	pl.setRepos("acme/app")
	withAudit(p, pl, projectAuditLine("project brought back",
		"Brought back project Mobile app with its settings and locks and its 2 repositories. acme/secret follows it again."))
	_, page = p.get(projectPage)
	fold := auditFold(t, page)
	wantIn(t, "project", fold, "Brought back project Mobile app.", "the admins of project Mobile app")
	wantNotIn(t, "project", fold, "acme/secret")
}

// Where the plan doesn't include the audit log download, the fold says so
// in place of Download (CSV), with Settings › Plan; its entries stay for
// every plan. A plan that can't be read says to try again.
func TestLevelAuditDownloadNotInPlan(t *testing.T) {
	t.Parallel()
	o, pl := newProjectPageSite(t)
	withAudit(o, pl, orgAuditLines()...)
	plan := &switchPlans{}
	withPlans(plan)(o.app)
	_, page := o.get("/w/acme/rules")
	fold := auditFold(t, page)
	wantIn(t, "not included", fold, "acme's plan doesn't include the audit log download.", `href="/settings#plan"`, "Open Settings › Plan", "Keep it quiet")
	wantNotIn(t, "not included", fold, "Download (CSV)")
	plan.set(plans.Plan{}, false, true)
	_, page = o.get(projectPage)
	fold = auditFold(t, page)
	wantIn(t, "unread", fold, "Try again in a minute.")
	wantNotIn(t, "unread", fold, "Download (CSV)", "Open Settings › Plan")
	plan.set(plans.Plan{AuditLog: true}, true, false)
	_, page = o.get("/w/acme/rules")
	fold = auditFold(t, page)
	wantIn(t, "included", fold, "Download (CSV)")
	wantNotIn(t, "included", fold, "plan doesn")
}
