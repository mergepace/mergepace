package web

import (
	"context"
	"strings"
	"testing"
)

// Today's answer card names the failing run on main, as the merge hold
// does (#309): a failing deploy doesn't read as failing tests. With no
// name known it says what it always said.
func TestTodayNamesTheFailingRun(t *testing.T) {
	t.Parallel()

	c := overviewStatus(overviewIn{Over: overview{MainRed: &overviewMainRed{Failing: []string{"deploy"}}}})
	if c.Title != `"deploy" failed on main` || c.Tone != "bad" || !strings.Contains(c.Text, `When "deploy" passes again, this turns green`) {
		t.Errorf("deploy: %+v", c)
	}
	if strings.Contains(strings.ToLower(c.Title+c.Text), "test") {
		t.Errorf("deploy: %+v says tests fail", c)
	}
	c = overviewStatus(overviewIn{Over: overview{MainRed: &overviewMainRed{Failing: []string{"ci", "deploy"}}}})
	if c.Title != `"ci" and "deploy" failed on main` || !strings.Contains(c.Text, `When "ci" and "deploy" pass again`) {
		t.Errorf("two runs: %+v", c)
	}
	c = overviewStatus(overviewIn{Over: overview{MainRed: &overviewMainRed{}}})
	if c.Title != "Tests are failing on main" || !strings.Contains(c.Text, "When tests pass again") {
		t.Errorf("no names: %+v", c)
	}

	// The names come with the link from the router's status.
	s := overviewServer(t)
	o := s.overviewOf(context.Background(), overviewRepo, nil, true, func(context.Context) (string, []string) {
		return "https://ci.example/run/9", []string{"deploy"}
	})
	if o.MainRed == nil || o.MainRed.RunLink != "https://ci.example/run/9" || len(o.MainRed.Failing) != 1 || o.MainRed.Failing[0] != "deploy" {
		t.Fatalf("MainRed = %+v", o.MainRed)
	}

	// All repositories' Needs you line names it too.
	if n := mainRedNeed("acme/app", &overviewMainRed{Failing: []string{"deploy"}}); n.Text != `acme/app: "deploy" failed on main` || n.Link != repoPath("acme/app") || !n.red {
		t.Errorf("needs line: %+v", n)
	}
	if n := mainRedNeed("acme/app", &overviewMainRed{RunLink: "https://ci.example/run/9"}); n.Text != "acme/app: tests are failing on main" || n.Link != "https://ci.example/run/9" {
		t.Errorf("needs line without names: %+v", n)
	}
}
