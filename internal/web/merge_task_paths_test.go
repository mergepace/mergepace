package web

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// A merge decision reads the task's Paths from its saved first claim
// (#4325) and the files its agent added to its claim from the saved
// claim_paths_added events (#4389): after a restart, with more than 2,000
// newer events and the task off the list, a pull request inside its
// task's Paths or the added files gets the same decision as before the
// restart, and one outside still waits.
func TestMergeTaskPathsAfterRestart(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	first := events.Event{At: t0, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder", Task: "#12", Paths: events.ClaimPaths([]string{"docs/**"})}
	added := events.Event{At: t0.Add(time.Second), Repo: "acme/app", Kind: events.ClaimPathsAdded, Agent: "builder", Task: "#12", Paths: events.ClaimPaths([]string{"notes/b.md"})}
	fix := events.Event{At: t0.Add(time.Minute), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder", Task: "#12", Paths: events.ClaimPaths([]string{"web/x.go"})}
	if err := db.AddEvents(ctx, []events.Event{first, added, fix}, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	newer := make([]events.Event, 2001)
	for i := range newer {
		newer[i] = events.Event{At: t0.Add(time.Hour + time.Duration(i)*time.Second), Repo: "acme/app", Kind: events.MergeCheck, PR: 7, Detail: "waiting"}
	}
	if err := db.AddEvents(ctx, newer, t0.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	decide := func(memory []events.Event, files string) mergeAnswer {
		t.Helper()
		app, h := checkSite(t, "", "")
		app.FirstTaskClaim = db.FirstTaskClaim
		app.TaskAddedPaths = func(ctx context.Context, repo, task string) ([]string, error) {
			return db.TaskAddedPaths(ctx, repo, task, 200)
		}
		h.mu.Lock()
		h.files, h.body = files, "Closes #12"
		h.mu.Unlock()
		for _, e := range memory {
			app.Events.Add(e)
		}
		ans, err := app.decideMerge(ctx, "acme/app", 42)
		if err != nil {
			t.Fatal(err)
		}
		return ans
	}
	for _, tc := range []struct {
		files   string
		allowed bool
	}{
		{`[{"filename":"docs/a.md"}]`, true},
		{`[{"filename":"docs/a.md"},{"filename":"notes/b.md"}]`, true},
		{`[{"filename":"web/x.go"}]`, false},
	} {
		before := decide([]events.Event{first, added, fix}, tc.files) // the claims still in memory
		after := decide(newer, tc.files)                              // restarted: memory holds only the newest events
		if before.Allowed != tc.allowed || after.Allowed != before.Allowed || after.Why != before.Why {
			t.Errorf("%s: before the restart allowed %v (%s), after %v (%s), want %v", tc.files, before.Allowed, before.Why, after.Allowed, after.Why, tc.allowed)
		}
	}
}
