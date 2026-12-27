package web

import (
	"context"
	"strings"
	"testing"
)

// The pull request's page lists what its agent read, from the lines its
// last check kept: one "Read:" line each, never a claim that it was
// followed, and nothing for a pull request whose check kept none.
func TestTaskPageListsWhatWasRead(t *testing.T) {
	t.Parallel()
	app, _, ans := mustReadCheckApp(t)
	if _, err := mcpTool(t, app, "next_task")(connectorCtx("octo", 1), `{"repo":"acme/app","agent":"b1"}`); err != nil {
		t.Fatal(err)
	}
	lines, _, err := mustReadLines(context.Background(), app, ans)
	if err != nil || len(lines) == 0 {
		t.Fatalf("lines %d, err %v", len(lines), err)
	}
	if got := mustReadOn(app, ans.Repo, ans.PR); got != nil {
		t.Fatalf("before any check: %q", got)
	}
	done := make(chan struct{})
	close(done)
	app.mu.Lock()
	if app.merges == nil {
		app.merges = map[string]*mergeEntry{}
	}
	app.merges[rulesFactsKey(ans.Repo, ans.PR)] = &mergeEntry{ans: ans, done: done}
	app.mu.Unlock()
	keepMustRead(app, ans.Repo, ans.PR, ans.Head, principleReport{Lines: lines}, nil)
	got := mustReadOn(app, ans.Repo, ans.PR)
	if len(got) != len(lines) {
		t.Fatalf("%d lines, want %d: %q", len(got), len(lines), got)
	}
	for _, l := range got {
		if strings.HasPrefix(l, "·") || strings.HasPrefix(l, " ") || !strings.Contains(l, "Not received") && !strings.HasPrefix(l, "✓ Read: ") {
			t.Errorf("line %q", l)
		}
		if strings.Contains(strings.ToLower(l), "followed") {
			t.Errorf("line %q says it was followed", l)
		}
	}
}
