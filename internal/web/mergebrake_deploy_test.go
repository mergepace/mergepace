package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

// mainRuns sets acme/app's default-branch runs for app's router.
func mainRuns(app *Server, runs ...github.Run) {
	app.Router.Src = brakeHost{Client: app.GitHub, runs: runs}
	app.Router.Invalidate("acme/app")
}

// #270: a deploy workflow failing on main while "ci" passes still holds
// merges (nothing gets looser), but the hold names it instead of saying
// tests fail, so a person can tell the two apart; a failing "ci" holds as
// before, and runs with no name keep the old words.
func TestMainRedNamesTheFailingWorkflow(t *testing.T) {
	t.Parallel()

	at := time.Now()
	// run is one of main's runs: its workflow, conclusion, commit and age.
	run := func(name, conclusion, sha string, ago time.Duration) github.Run {
		return github.Run{Name: name, Conclusion: conclusion, HeadSHA: sha, CreatedAt: at.Add(-ago)}
	}
	for _, c := range []struct {
		name               string
		runs               []github.Run
		title, why, needs  string
		notTitle, notNeeds string
	}{{
		name: "deploy fails, ci passes",
		runs: []github.Run{
			run("ci", "success", "bad0bad0bad0", 2*time.Minute),
			run("deploy", "failure", "bad0bad0bad0", time.Minute),
			run("deploy", "success", "good00good00", time.Hour),
		},
		title:    `in_progress  Waiting: "deploy" failed on main (since `,
		why:      `"deploy" failed on main (since `,
		needs:    `"deploy" passes on main again. If no code change can fix it (a deploy's settings, say), fix what made it fail and re-run it on main.`,
		notTitle: "tests are failing",
		notNeeds: "isn't a test",
	}, {
		name: "ci fails",
		runs: []github.Run{
			run("ci", "failure", "bad0bad0bad0", time.Minute),
			run("deploy", "success", "bad0bad0bad0", 2*time.Minute),
			run("ci", "success", "good00good00", time.Hour),
		},
		title:    `in_progress  Waiting: "ci" failed on main (since `,
		why:      `"ci" failed on main (since `,
		needs:    `"ci" passes on main again.`,
		notTitle: "deploy",
		// Mergepace can't tell whether "ci" is a test (#309): the hint
		// doesn't call it one that might not be.
		notNeeds: "isn't a test",
	}, {
		name: "both fail",
		runs: []github.Run{
			run("ci", "failure", "bad0bad0bad0", time.Minute),
			run("deploy", "failure", "bad0bad0bad0", 2*time.Minute),
		},
		title:    `in_progress  Waiting: "ci" and "deploy" failed on main (since `,
		why:      `"ci" and "deploy" failed on main (since `,
		needs:    `"ci" and "deploy" pass on main again. If no code change can fix one`,
		notNeeds: "isn't a test",
	}, {
		name: "no names",
		runs: []github.Run{
			run("", "failure", "bad0bad0bad0", time.Minute),
		},
		title:    "in_progress  Waiting: tests are failing on main (since ",
		why:      "Tests are failing on main (since ",
		needs:    "Tests pass on main again. Meanwhile",
		notNeeds: "a deploy",
	}} {
		app, h := approvedSite(t, true)
		mainRuns(app, c.runs...)
		app.runCheck(context.Background(), "acme/app", 42, 0)
		if got := merges(h); len(got) != 0 {
			t.Errorf("%s: merged while main is red: %v", c.name, got)
		}
		if got := lastPosted(h); !strings.Contains(got, c.title) || c.notTitle != "" && strings.Contains(got, c.notTitle) {
			t.Errorf("%s: check %q, want %q", c.name, got, c.title)
		}
		ans, held := canMergeNow(t, app)
		if ans.Allowed || ans.MergeWith != "" || !held || !strings.HasPrefix(ans.Why, c.why) ||
			!strings.HasPrefix(ans.Needs, c.needs) || c.notNeeds != "" && strings.Contains(ans.Needs, c.notNeeds) {
			t.Errorf("%s: can_merge why %q needs %q (held %v)", c.name, ans.Why, ans.Needs, held)
		}
		greenMain(app)
		app.runCheck(context.Background(), "acme/app", 42, 0)
		if got := merges(h); len(got) != 1 {
			t.Errorf("%s: green again: merges %v", c.name, got)
		}
	}
}

// Workflow names come from the git host: quoted, so a name can't pass
// for Mergepace's own words.
func TestMainFailingWordsQuoteNames(t *testing.T) {
	t.Parallel()

	w := mainFailingWords([]string{`de"ploy`, "lint", "test"})
	if want := `"de\"ploy", "lint" and "test" failed`; w.what != want {
		t.Fatalf("what %q, want %q", w.what, want)
	}
}
