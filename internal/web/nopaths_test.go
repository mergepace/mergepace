package web

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/principles"
)

// A task that names no files has nothing its change could be outside of, so
// the outside-Paths line never holds it (T1-03). What it does name still
// does, wherever that is read: the claim it was handed out with holds after
// its Paths line is taken off. While the list, its Paths line or the claim
// can't be read, the line holds (fail closed).
func TestMergeTaskNamesNoFiles(t *testing.T) {
	t.Parallel()
	claim := func(paths ...string) events.Event {
		return events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder", Task: "#12", Paths: events.ClaimPaths(paths)}
	}
	for name, tc := range map[string]struct {
		body     string // the task's text; "-": it isn't on the list
		saved    []events.Event
		claimErr bool
		listErr  bool
		cached   bool // the list was read just before
		allowed  bool
		summary  string
	}{
		"no Paths line":                          {body: "Tidy the guide", saved: []events.Event{claim()}, allowed: true},
		"Paths: **":                              {body: "Tidy\n\nPaths: **", saved: []events.Event{claim()}, allowed: true},
		"no claim saved":                         {body: "Tidy", allowed: true},
		"inside what its agent claimed":          {body: "Tidy", saved: []events.Event{claim("docs/**")}, allowed: true},
		"outside what it was claimed with":       {body: "Tidy", saved: []events.Event{claim("web/**")}, summary: "Outside #12's Paths: docs/a.md."},
		"its Paths line can't be read":           {body: "Paths: and their files in b/**", saved: []events.Event{claim("docs/**")}, cached: true, summary: "Can't tell which files are outside #12's Paths just now."},
		"the claim can't be read":                {body: "Tidy", claimErr: true, summary: "Can't tell which files are outside #12's Paths just now."},
		"not on the list, claimed without files": {body: "-", saved: []events.Event{claim()}, summary: "Can't tell which files are outside #12's Paths just now."},
		"the list can't be read":                 {body: "Tidy", saved: []events.Event{claim()}, listErr: true, summary: "Can't tell which files are outside #12's Paths just now."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, h := checkSite(t, "", "")
			h.mu.Lock()
			h.files, h.body, h.tasks = `[{"filename":"docs/a.md"}]`, "Closes #12", listedTask(tc.body)
			if tc.listErr {
				h.tasks = "error"
			}
			h.mu.Unlock()
			app.FirstTaskClaim = savedFirstClaims(tc.saved, tc.claimErr)
			if tc.cached {
				if _, err := app.Router.ReadyRefs(context.Background(), "acme/app"); err != nil {
					t.Fatal(err)
				}
			}
			ans, err := app.decideMerge(context.Background(), "acme/app", 42)
			if err != nil {
				t.Fatal(err)
			}
			sum := app.checkRun(ans).Output.Summary
			if ans.Allowed != tc.allowed || !strings.Contains(sum, tc.summary) || tc.allowed && strings.Contains(sum, "Paths") {
				t.Errorf("allowed %v, want %v: %s", ans.Allowed, tc.allowed, sum)
			}
		})
	}
}

// listedTask is the code host's list of ready issues with #12 saying body, or
// none with "-".
func listedTask(body string) string {
	if body == "-" {
		return `[]`
	}
	b, _ := json.Marshal(body)
	return `[{"number":12,"title":"Tidy","author_association":"OWNER","user":{"login":"octo"},"labels":[{"name":"agent-ready"}],"body":` + string(b) + `}]`
}

// A rule that keeps agents to their task's files has nothing to say about a
// task that names none, and still fails while that can't be told.
func TestPrincipleTaskNamesNoFiles(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		tasks string
		err   error
		fails bool
	}{
		"names none":      {tasks: listedTask("Tidy")},
		"can't be told":   {tasks: "error", fails: true},
		"claim not known": {tasks: listedTask("Tidy"), err: errors.New("database down"), fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, h, _, sums, _ := principleSite(t, []agentrules.Block{
				rulePrinciple("p1", "Stay in the task's files", agentrules.Warn, principles.Check{Kind: principles.OutsidePaths})})
			h.mu.Lock()
			h.body, h.tasks = "Fixes #12", c.tasks
			h.mu.Unlock()
			app.FirstTaskClaim = savedFirstClaims(nil, c.err != nil)
			run42(t, app)
			if sum := lastOf(t, sums()); strings.Contains(sum, "- ⚠ Stay in the task's files") != c.fails {
				t.Errorf("want it to fail %v:\n%s", c.fails, sum)
			}
		})
	}
}
