package web

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// #320: "Usage, last 7 days" sums what agents reported over the last 7
// days, says from how many repositories; each group's header gains its
// usage before the suggestions; "Usage per merged" divides each
// repository's usage by what it merged; and the page shows all three.
func TestOrgUsage(t *testing.T) {
	t.Parallel()

	app, _ := orgSite(t)
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	day := now.Truncate(24 * time.Hour)
	f := &fakeOrgUsage{days: []store.UsageDay{
		usageDay("acme/app", day, 2_000_000), usageDay("acme/app", day.AddDate(0, 0, -6), 1_800_000),
		usageDay("acme/app", day.AddDate(0, 0, -7), 9_000_000), // before the 7 days
		usageDay("acme/web", day.AddDate(0, 0, -1), 1_000_000),
		{Repo: "beta/api", Day: day, RunsNotKnown: 2}, // runs, none reported
	}}
	d := usageOrg()
	app.fillUsage(context.Background(), &d, f, func(string) bool { return true })
	if d.Usage == nil || d.Usage.Total != "about 4.8M" || d.Usage.Note != "From 2 of 4 repositories · 3 of 5 runs" || d.Usage.Hidden {
		t.Fatalf("total %+v", d.Usage)
	}
	want := map[string]string{"acme/app": "about 380k", "acme/web": "about 250k", "acme/new": "—", "beta/api": "not known"}
	if got := orgCells(d); !maps.Equal(got, want) {
		t.Errorf("cells %v, want %v", got, want)
	}
	if got := d.Groups[0].Summary; got != "3 repositories · merged · about 4.8M tokens · 1 suggestion" {
		t.Errorf("acme's header %q", got)
	}
	if got := d.Groups[1].Summary; got != "1 repository · merged · usage not known · 1 suggestion" {
		t.Errorf("beta's header %q", got)
	}
	body := renderOrg(t, app, d)
	for _, w := range []string{"Usage, last 7 days", "about 4.8M", "From 2 of 4 repositories", `<th scope="col">Usage of a merged pull request</th>`,
		`<td data-label="Usage of a merged pull request">about 380k</td>`, "Usage is a weighted count of tokens, so it won't match your agent's own number."} {
		if !strings.Contains(body, w) {
			t.Errorf("page lacks %q", w)
		}
	}
	if strings.Contains(body, "Usage is shown to people with write access.") {
		t.Error("says usage is hidden though every repository's is shown")
	}
	// The read can't be done: dashes, never a total that looks real.
	d = usageOrg()
	app.fillUsage(context.Background(), &d, &fakeOrgUsage{err: errors.New("database down")}, func(string) bool { return true })
	if d.Usage.Total != "—" || orgCells(d)["acme/app"] != "—" || strings.Contains(d.Groups[0].Summary, "usage") {
		t.Errorf("unreadable: %+v, %v, %q", d.Usage, orgCells(d), d.Groups[0].Summary)
	}
}

// #3016: runs that didn't report are counted, so a number never reads
// lower than it is without saying so.
func TestOrgUsageSaysHowManyRuns(t *testing.T) {
	t.Parallel()

	app, _ := orgSite(t)
	day := app.Now().UTC().Truncate(24 * time.Hour)
	n := func(v float64) *float64 { return &v }
	f := &fakeOrgUsage{days: []store.UsageDay{
		{Repo: "acme/app", Day: day, Usage: n(2_000_000), RunsReported: 52, RunsNotKnown: 8}, // 87%
		{Repo: "acme/web", Day: day, Usage: n(1_000_000), RunsReported: 8, RunsNotKnown: 12}, // 40%
	}}
	d := usageOrg()
	app.fillUsage(context.Background(), &d, f, func(string) bool { return true })
	cells := orgCells(d)
	if got, want := cells["acme/app"], "about 200k · from 52 of 60 runs"; got != want {
		t.Errorf("most runs report: %q, want %q", got, want)
	}
	if got, want := cells["acme/web"], "not known (8 of 20 runs report)"; got != want {
		t.Errorf("few runs report: %q, want %q", got, want)
	}
	if want := "From 2 of 4 repositories · 60 of 80 runs"; d.Usage.Note != want {
		t.Errorf("note %q, want %q", d.Usage.Note, want)
	}
}

// #320, no_data_yet: no agent has reported usage, so the total says so,
// and the column shows dashes and "not known", never 0.
func TestOrgUsageNoDataYet(t *testing.T) {
	t.Parallel()

	app, _ := orgSite(t)
	d := usageOrg()
	app.fillUsage(context.Background(), &d, &fakeOrgUsage{}, func(string) bool { return true })
	if d.Usage.Total != "not known yet" || d.Usage.Note != "No agent has reported usage yet" {
		t.Fatalf("total %+v", d.Usage)
	}
	if got := orgCells(d)["acme/app"]; got != "not known" {
		t.Errorf("a repository that merged but reported nothing: %q", got)
	}
	body := renderOrg(t, app, d)
	if !strings.Contains(body, "not known yet") || !strings.Contains(body, "No agent has reported usage yet") {
		t.Error("the page doesn't say no usage is known yet")
	}
	// Without a store of usage, none of it shows.
	d = usageOrg()
	app.withUsage(context.Background(), httptest.NewRequest("GET", "/", nil), &d)
	if body := renderOrg(t, app, d); d.Usage != nil || strings.Contains(body, "Usage per merged") || strings.Contains(body, "Usage, last 7 days") {
		t.Error("usage shows without a store of usage")
	}
}

// #320, "Who sees usage": a repository whose usage the person may not see
// isn't read, summed or shown, and the page says usage is shown to people
// with write access.
func TestOrgUsageOnlyWhatThePersonMaySee(t *testing.T) {
	t.Parallel()

	app, _ := orgSite(t)
	day := app.Now().UTC().Truncate(24 * time.Hour)
	f := &fakeOrgUsage{days: []store.UsageDay{usageDay("acme/app", day, 1_000_000), usageDay("acme/web", day, 4_000_000)}}
	d := usageOrg()
	app.fillUsage(context.Background(), &d, f, func(repo string) bool { return repo != "acme/web" })
	for _, asked := range f.asked {
		if slices.Contains(asked, "acme/web") {
			t.Fatalf("read the usage of a repository the person may not see: %v", asked)
		}
	}
	if d.Usage.Total != "about 1M" || d.Usage.Note != "From 1 of 3 repositories" || !d.Usage.Hidden {
		t.Fatalf("total %+v", d.Usage)
	}
	if got := orgCells(d)["acme/web"]; got != "—" {
		t.Errorf("hidden repository's cell %q", got)
	}
	if got := d.Groups[0].Summary; !strings.Contains(got, "about 1M tokens") {
		t.Errorf("acme's header %q counts what the person may not see", got)
	}
	if body := renderOrg(t, app, d); !strings.Contains(body, "Usage is shown to people with write access.") || strings.Contains(body, "about 4M") {
		t.Error("the page shows hidden usage, or doesn't say why some is missing")
	}
}

// #2842, "Who sees usage": a private repository's usage shows to anyone
// who can see it, a public one's only to people with write access, as
// sign-in's repository list says; the page says usage is shown to people
// with write access only when some public repository's is hidden.
func TestOrgUsagePrivateToEveryoneWhoSeesIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		repos  map[string]string
		shown  map[string]bool
		hidden bool
	}{
		{"a public repository read only", map[string]string{
			"acme/app": `{"push":true}`,                 // public, write access
			"acme/web": `{"pull":true},"private":true`,  // private, read only
			"acme/new": `{"pull":false},"private":true`, // private, no permissions said
			"beta/api": `{"pull":true,"triage":true}`,   // public, read only
		}, map[string]bool{"acme/app": true, "acme/web": true, "acme/new": true, "beta/api": false}, true},
		{"write access to every public one", map[string]string{
			"acme/app": `{"admin":true}`,
			"acme/web": `{"pull":true},"private":true`,
			"acme/new": `{"pull":true},"private":true`,
			"beta/api": `{"push":true},"private":false`,
		}, map[string]bool{"acme/app": true, "acme/web": true, "acme/new": true, "beta/api": true}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int64
			site, _, app := signinAppOn(t, alertsOAuth(t, &calls, c.repos))
			browser, _ := signIn(t, site, "good")
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			for _, ck := range browser.Jar.Cookies(httptest.NewRequest(http.MethodGet, site.URL, nil).URL) {
				r.AddCookie(ck)
			}
			// Before the list is read nothing is known: nothing shows.
			if app.usageShown(r, "acme/web") || app.usageShown(r, "acme/app") {
				t.Fatal("usage shown before sign-in's list was read")
			}
			if _, err := app.Auth.Repos(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			for repo, want := range c.shown {
				if got := app.usageShown(r, repo); got != want {
					t.Errorf("usageShown(%q) = %v, want %v", repo, got, want)
				}
			}
			if app.usageShown(r, "acme/elsewhere") {
				t.Error("usage shown for a repository the list doesn't hold")
			}
			day := app.Now().UTC().Truncate(24 * time.Hour)
			f := &fakeOrgUsage{days: []store.UsageDay{usageDay("acme/app", day, 1_000_000), usageDay("acme/web", day, 2_000_000), usageDay("beta/api", day, 4_000_000)}}
			d := usageOrg()
			app.fillUsage(context.Background(), &d, f, func(repo string) bool { return app.usageShown(r, repo) })
			if d.Usage.Hidden != c.hidden {
				t.Errorf("Hidden = %v, want %v", d.Usage.Hidden, c.hidden)
			}
			body := renderOrg(t, app, d)
			if got := strings.Contains(body, "Usage is shown to people with write access."); got != c.hidden {
				t.Errorf("the write access sentence shows: %v, want %v", got, c.hidden)
			}
			if got := orgCells(d)["acme/web"]; got == "—" {
				t.Errorf("a private repository's usage is hidden from someone who can see it: %q", got)
			}
			if got := orgCells(d)["beta/api"]; (got == "—") != c.hidden {
				t.Errorf("the public repository's cell %q", got)
			}
		})
	}
}

// #3974: runs in a repository where no run reported count in the note as
// not reported.
func TestOrgUsageTotalCountsRunsThatDidNotReport(t *testing.T) {
	t.Parallel()

	by := map[string]orgRepoUsage{
		"acme/app": {usage: 1_000_000, reported: true, rows: true, cover: usage.Coverage{Ran: 8, Unknown: 2}},
		"acme/web": {rows: true, cover: usage.Coverage{Unknown: 5}},
	}
	got := orgUsageTotal([]string{"acme/app", "acme/web"}, by, true)
	if want := "From 1 of 2 repositories · 8 of 15 runs"; got.Note != want {
		t.Errorf("note %q, want %q", got.Note, want)
	}
	none := orgUsageTotal([]string{"acme/web"}, by, true)
	if none.Total != "not known yet" {
		t.Errorf("none reported: total %q, want \"not known yet\"", none.Total)
	}
}

// #5801: "usage not known" only when nothing reported usage; otherwise the
// usage is shown.
func TestOrgGroupUsageNotKnownOnlyWhenNothingReported(t *testing.T) {
	t.Parallel()

	rows := []orgRow{{Name: "a/x", merged: 1}, {Name: "a/y", merged: 1}}
	shown := map[string]bool{"a/x": true, "a/y": true}
	if got := orgGroupUsage(rows, map[string]orgRepoUsage{}, shown, true); got != " · usage not known" {
		t.Errorf("nothing reported: %q", got)
	}
	by := map[string]orgRepoUsage{"a/y": {reported: true, usage: 2_000_000}}
	if got := orgGroupUsage(rows, by, shown, true); got != " · about 2M tokens" {
		t.Errorf("one reported: %q", got)
	}
}
