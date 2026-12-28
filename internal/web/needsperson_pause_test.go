package web

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/web/needslist"
)

// pausedFacts is a repository paused as p says, with n approved pull requests
// that wait and one whose requested changes nobody made.
func pausedFacts(now time.Time, p string, n int) stuck.Facts {
	f := stuck.Facts{Now: now, Repo: "acme/app", LastAsked: now, Starting: true, Paused: p}
	passed := now.Add(-5 * time.Hour)
	for i := range n {
		f.PRs = append(f.PRs, stuck.PR{Number: 10 + i, HeadPushed: passed, Tests: stuck.TestsPassing, TestsSince: passed, Needs: stuck.NeedsReviewer, Needed: 1})
	}
	f.PRs = append(f.PRs, stuck.PR{Number: 7, HeadPushed: passed, ChangesAsked: now.Add(-4 * time.Hour), Tests: stuck.TestsPassing, TestsSince: passed})
	return f
}

// One pause is one thing that needs the person, in every list and number:
// "Resume: 14 changes wait", with Resume for an admin and who can for
// everyone else. What waits for another reason keeps its own line.
func TestOnePauseIsOneNeed(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		pause             string
		n                 int
		title, label, who string
		open              string
	}{
		{stuck.PauseAll, 14, "Resume: 14 changes wait", "Resume", "Only an admin of this repository can resume it.", "/r/acme/app/panel/pause"},
		{stuck.PauseAll, 1, "Resume: 1 change waits", "Resume", "Only an admin of this repository can resume it.", "/r/acme/app/panel/pause"},
		{stuck.PauseStarts, 3, "Resume starts: 3 changes wait", "Resume starts", "Only an admin of this repository can resume starts.", "/r/acme/app/panel/z_nostart"},
	} {
		d := liveData{Repo: "acme/app", CanResume: true, Stuck: stuckLines(changeLinks{}, "acme/app", stuck.Find(pausedFacts(now, c.pause, c.n)))}
		rows := d.Needs().All
		if len(rows) != 2 || d.stuckNeedsYou() != 2 || len(needLinesOf(d)) != 2 {
			t.Fatalf("%s: %d rows, %d for the digest, %d for Home: %+v", c.title, len(rows), d.stuckNeedsYou(), len(needLinesOf(d)), rows)
		}
		var row, other uiRow
		for _, r := range rows {
			if strings.HasPrefix(r.Title, "Resume") {
				row = r
			} else {
				other = r
			}
		}
		if row.Title != c.title || row.Pill == nil || row.Pill.Text != "Paused" || row.Fold == nil || strings.Count(string(row.Fold.Extra), "<li>") != c.n {
			t.Errorf("%s: %+v", c.title, row)
		}
		if a := row.Action; a == nil || a.Label != c.label || a.Get != c.open || a.Target != "#panel" || a.Post != "" {
			t.Errorf("%s: action %+v, want %s in its panel, which asks first", c.title, row.Action, c.label)
		}
		if !strings.HasSuffix(other.Title, "#7") {
			t.Errorf("%s: the pull request with changes asked has no line of its own: %+v", c.title, other)
		}
		d.CanResume = false
		for _, r := range d.Needs().All {
			if r.Title == "Ask an admin to "+lowerFirst(c.title) && (r.Action != nil || !strings.HasPrefix(r.Line, c.who)) {
				t.Errorf("%s, not an admin: %q, %+v", c.title, r.Line, r.Action)
			}
		}
		if _, pulls := workStuck(d.Stuck); len(pulls) != 1 || !pulls[7] {
			t.Errorf("%s: the board marks %v, want #7 alone", c.title, pulls)
		}
	}
	// Nothing but new work waits.
	d := liveData{Repo: "acme/app", Stuck: []stuckLine{{Item: stuck.Item{Kind: stuck.PausedWork, Ref: "acme/app", Since: now, Fix: stuck.ResumeFix}}}}
	if r := d.Needs().All; len(r) != 1 || r[0].Title != "Ask an admin to resume: new work waits" || r[0].Fold != nil {
		t.Errorf("only new work: %+v", r)
	}
}

// A paused repository says "Paused" in the menu and on Home, never "All
// good", and tests failing on main come first.
func TestPausedRepositorySaysSo(t *testing.T) {
	t.Parallel()
	app, _, _ := launcherServer(t)
	ctx := context.Background()
	now := time.Now()
	pause := func(repo string, f func(st *settings.Settings)) {
		t.Helper()
		if _, _, err := app.Settings.Update(repo, f); err != nil {
			t.Fatal(err)
		}
	}
	pause("acme/all", func(st *settings.Settings) { st.Paused = &settings.Pause{By: "octo", Since: now.Add(-time.Hour)} })
	pause("acme/red", func(st *settings.Settings) { st.Paused = &settings.Pause{By: "octo", Since: now.Add(-time.Hour)} })
	pause("acme/over", func(st *settings.Settings) {
		st.Paused = &settings.Pause{By: "octo", Since: now.Add(-time.Hour), Until: now.Add(-time.Minute)}
	})
	pause("acme/starts", func(st *settings.Settings) { st.StartsPaused = true })
	pause("acme/watch", func(st *settings.Settings) { st.StartsPaused, st.Mode = true, settings.ModeWatch })

	repos := []string{"acme/all", "acme/red", "acme/over", "acme/starts", "acme/watch", "acme/on"}
	want := map[string][2]string{ // in the menu, and on Home
		"acme/all": {"Paused", "Paused"}, "acme/red": {"Tests failing", goingRed}, "acme/over": {"All good", "All good"},
		"acme/starts": {"Starts paused", "Starts paused"}, "acme/watch": {"All good", "All good"}, "acme/on": {"All good", "All good"},
	}
	needs := needslist.New(nil)
	var rows []orgBuilt
	for _, repo := range repos {
		going, tone := orgStateOf(repo == "acme/red", 0, true, 1)
		row := orgRow{Name: repo, Link: repoPath(repo), hasData: true, red: repo == "acme/red", Going: going, Tone: tone}
		app.orgLast.put(repo, row, nil, app.Now())
		rows = append(rows, orgBuilt{row: row, at: app.Now()})
		if got := app.menuStatus(repo, &needs); got.Text != want[repo][0] {
			t.Errorf("menu: %s says %q, want %q", repo, got.Text, want[repo][0])
		}
	}
	o := app.orgAssemble(httptest.NewRequest("GET", "/", nil).WithContext(ctx), repos, rows, orgReads{})
	seen := map[string]string{}
	for _, g := range o.Groups {
		for _, r := range g.Rows {
			seen[r.Name] = workspaceRepoRow(r, workspaceWeek{}).Value
		}
		for i, r := range g.Short() {
			if r.Pill == nil || !strings.Contains(fmt.Sprint(want), r.Pill.Text) {
				t.Errorf("short row %d: %+v", i, r.Pill)
			}
		}
	}
	for repo, w := range want {
		if seen[repo] != w[1] {
			t.Errorf("Home: %s says %q, want %q", repo, seen[repo], w[1])
		}
	}
}
