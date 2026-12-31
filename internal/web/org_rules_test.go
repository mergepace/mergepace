package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// #1259: GitHub out of reach while adding the admin bypass says it's safe
// to try again; right after the check was required, it says the bypass
// wasn't added (the check did change), not "Nothing was changed".
func TestAdminBypassUnreachableWording(t *testing.T) {
	t.Parallel()

	host := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"message":"boom"}`, http.StatusBadGateway)
	}))
	defer host.Close()
	app, err := New(&github.Client{BaseURL: host.URL, HTTP: githubtest.HTTP(host)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ unchanged, want, not string }{
		{bypassUnchanged, "Couldn't reach GitHub just now. Nothing was changed, so it's safe to try again in a minute.", "bypass wasn't added"},
		{bypassNotAdded, "Couldn't reach GitHub just now. The bypass wasn't added, so it's safe to try again in a minute.", "Nothing was changed"},
	} {
		status, problem := app.addAdminBypass(context.Background(), "acme/app", "octo", c.unchanged)
		if status != http.StatusUnprocessableEntity || problem != c.want || strings.Contains(problem, c.not) {
			t.Errorf("%s: got %d %q, want %q", c.unchanged, status, problem, c.want)
		}
	}
}

// #1259: a newer CI failure on a pull request (a re-run that really failed)
// forgets that the dispatcher last read it as clean-up only, so the Stuck
// page shows it failing until the dispatcher reads it again; a passing run
// leaves it. #1296: a late failure of an older head leaves the current
// head's mark alone; one with no head forgets it (fail closed).
func TestCIFailedForgetsCleanupOnly(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	run := func(head, conclusion string) string {
		return `{"action":"completed","repository":{"full_name":"acme/app","default_branch":"main"},` +
			`"workflow_run":{"id":11,"name":"go test","head_sha":"` + head + `","head_branch":"claude/x","event":"pull_request",` +
			`"conclusion":"` + conclusion + `","pull_requests":[{"number":1}]}}`
	}
	app.noteCleanup("acme/app", 1, "h1", cleanupStep)
	app.noteCleanup("acme/app", 2, "h2", noRunner)
	for _, c := range []struct {
		head, conclusion string
		kept             bool
	}{{"h1", "success", true}, {"h0", "failure", true}, {"h1", "failure", false}} {
		body := run(c.head, c.conclusion)
		if code := deliver(t, srv.URL, "workflow_run", body, sign("s3cret", body)); code != http.StatusNoContent && code != http.StatusOK {
			t.Fatalf("%s on %s: delivery %d", c.conclusion, c.head, code)
		}
		if got := app.cleanupHead("acme/app", 1, "h1") != needsNothing; got != c.kept {
			t.Errorf("after a %s run on %s: clean-up only %v, want %v", c.conclusion, c.head, got, c.kept)
		}
	}
	if app.cleanupHead("acme/app", 2, "h2") != noRunner {
		t.Error("another pull request's clean-up only was forgotten")
	}
	app.forgetCleanup("acme/app", 2, "")
	if app.cleanupHead("acme/app", 2, "h2") != needsNothing {
		t.Error("a failure with no head kept the clean-up only mark")
	}
}

// #363: the Rules column says what each repository gets, and a group says
// how many repositories miss required files, from the saved Setup result.
func TestOrgRulesColumnAndMissingFilesLine(t *testing.T) {
	t.Parallel()

	app, _ := orgSite(t)
	cfg := config.Default()
	cfg.RepoFiles = map[string]string{"agents": config.RepoFileRequired}
	app.Settings = &settings.Store{Base: cfg}
	app.RepoIDs = nil // settings by name, so the saved rules are readable
	app.Setup = &fakeSetup{ok: true, checked: setupChecked,
		rows: []setupcheck.Row{filesRow(setupcheck.RepoFile{Kind: "agents", Status: setupcheck.FileMissing})}}
	r := httptest.NewRequest("GET", "/", nil)
	o := app.orgFor(keptIDsOnly(context.Background()), r, []string{"acme/app", "acme/web"})
	body := renderOrg(t, app, o)
	for _, want := range []string{`<th scope="col">Rules</th>`, `<td data-label="Rules">Basic rules only</td>`,
		"2 repositories miss required files", "Missing: AGENTS.md", "/settings?repo=acme/app&amp;open=setup"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q\n%s", want, body)
		}
	}
}

// A repository that can't be told (no saved result, or "Can't check") is
// never counted as missing, and with nothing missing there is no line.
func TestOrgMissingFilesLineLeavesOutUnknown(t *testing.T) {
	t.Parallel()

	app, _ := orgSite(t)
	cfg := config.Default()
	cfg.RepoFiles = map[string]string{"agents": config.RepoFileRequired}
	app.Settings = &settings.Store{Base: cfg}
	app.RepoIDs = nil // settings by name, so the saved rules are readable
	app.Setup = &fakeSetup{ok: true, checked: setupChecked,
		rows: []setupcheck.Row{filesRow(setupcheck.RepoFile{Kind: "agents", Status: setupcheck.FileCantCheck})}}
	o := app.orgFor(keptIDsOnly(context.Background()), httptest.NewRequest("GET", "/", nil), []string{"acme/app", "acme/web"})
	if body := renderOrg(t, app, o); strings.Contains(body, "miss required files") {
		t.Error("a repository that can't be checked was counted as missing files")
	}
}

// A repository's own rules show as "Here N" next to what it gets from the
// server; a repository with none stays "Basic rules only".
func TestOrgRulesColumnCountsOwnRules(t *testing.T) {
	t.Parallel()

	app, _ := orgSite(t)
	app.Settings = &settings.Store{Base: config.Default()}
	app.RepoIDs = nil
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentRules = []agentrules.Block{{Title: "Tests first", Text: "Every change ships with its tests."}}
	}); err != nil {
		t.Fatal(err)
	}
	o := app.orgFor(keptIDsOnly(context.Background()), httptest.NewRequest("GET", "/", nil), []string{"acme/app", "acme/web"})
	cells := map[string]string{}
	for _, g := range o.Groups {
		for _, r := range g.Rows {
			cells[r.Name] = r.Rules
		}
	}
	if !strings.HasSuffix(cells["acme/app"], "Rules: 1 of its own") || cells["acme/web"] != "Basic rules only" {
		t.Errorf("Rules cells = %v, want acme/app ending in \"Rules: 1 of its own\" and acme/web \"Basic rules only\"", cells)
	}
}

// All repositories counts the signed-in person's unconfirmed "Looser:"
// changes as Today › Needs you does (#5507, follow-up of #5733): in the
// repository's Needs you cell, in Needs you and as a line of Needs
// you; another person's, and a repository not listed, count nothing.
func TestOrgCountsLooserChangesAsToday(t *testing.T) {
	t.Parallel()
	srv, app, c, st := notifySite(t)
	u, _ := url.Parse(srv.URL)
	now := time.Now()
	if _, err := st.AddItems(context.Background(), []notify.Item{
		{Person: 1, Repo: "acme/app", Kind: notify.KindSettingsLooser, Text: "Looser: reviewers now 1", Key: "settings_looser:acme/app:reviewers:1", At: now.Add(-time.Minute)},
		{Person: 1, Repo: "acme/gone", Kind: notify.KindSettingsLooser, Text: "Looser: not listed", Key: "settings_looser:acme/gone:x:2", At: now.Add(-time.Minute)},
		{Person: 2, Repo: "acme/app", Kind: notify.KindSettingsLooser, Text: "Looser: someone else's", Key: "settings_looser:acme/app:x:3", At: now.Add(-time.Minute)},
	}); err != nil {
		t.Fatal(err)
	}
	signed := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, k := range c.Jar.Cookies(u) {
		signed.AddCookie(k)
	}
	var builds atomic.Int64
	repos := []string{"acme/app", "acme/web"}
	row := func(o orgData, name string) orgRow {
		for _, g := range o.Groups {
			for _, r := range g.Rows {
				if r.Name == name {
					return r
				}
			}
		}
		t.Fatalf("no row %s", name)
		return orgRow{}
	}
	o := app.orgForView(context.Background(), signed, repos, orgView{Show: orgShowAll, Page: 1}, orgFakeBuild(app, nil, &builds))
	if got := row(o, "acme/app").Needs; got != "1" {
		t.Errorf("acme/app's Needs you: %q, want 1", got)
	}
	if got := row(o, "acme/web").Needs; got != goingNone {
		t.Errorf("acme/web's Needs you: %q, want %q", got, goingNone)
	}
	if o.Needs != 1 || len(o.NeedsYou) != 1 || o.NeedsYou[0].Text != "acme/app: Keep or undo: Looser: reviewers now 1" || o.NeedsYou[0].Link != "/settings?repo=acme/app&open=changes" {
		t.Errorf("Needs you %d, lines %+v; want the one Looser change", o.Needs, o.NeedsYou)
	}
	// Today lists the same one for acme/app (looserNeedRows).
	if got := app.looserNeedRows(context.Background(), signed, "acme/app"); len(got) != 1 {
		t.Errorf("Today lists %d, the page counts 1", len(got))
	}
	// Signed out: nothing is the person's.
	o = app.orgForView(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil), repos, orgView{Show: orgShowAll, Page: 1}, orgFakeBuild(app, nil, &builds))
	if got := row(o, "acme/app").Needs; got != goingNone || o.Needs != 0 {
		t.Errorf("signed out: Needs you %q, Needs you %d", got, o.Needs)
	}
}
