package web

import (
	"net/url"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
)

// closedCount is how many closes of change 7 the event log holds.
func closedCount(app *Server, repo string) int {
	n := 0
	for _, e := range app.Events.Recent(repo, 100) {
		if e.Kind == events.PRClosed && e.PR == 7 {
			n++
		}
	}
	return n
}

// Closes of a change on another host whose time can't be read are each
// recorded once: a later close isn't taken for the first, and a delivery
// sent again right after is not recorded twice.
func TestHostClosesWithNoTimeAreRecordedOnceEach(t *testing.T) {
	t.Parallel()
	w := newWebTest(t)
	app := w.App
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.EventOnce = &fakeOnce{}
	const repo = "forge.example:acme/web"
	step := codehost.Step{What: codehost.StepClosed, Head: "mp-1", Base: "main", DefaultBranch: "main"}
	RecordHostStep(t.Context(), app, repo, 7, step)
	now = now.Add(10 * time.Second) // the host's retry
	RecordHostStep(t.Context(), app, repo, 7, step)
	if n := closedCount(app, repo); n != 1 {
		t.Fatalf("the same delivery sent twice was recorded %d times, want 1", n)
	}
	now = now.Add(time.Hour) // closed again later
	RecordHostStep(t.Context(), app, repo, 7, step)
	if n := closedCount(app, repo); n != 2 {
		t.Fatalf("two closes were recorded %d times, want 2", n)
	}
}

// A change closed without merging on another host finishes the repository
// files task it names, as GitHub's webhook does.
func TestHostClosedEndsTheFilesTask(t *testing.T) {
	t.Parallel()
	srv, app, c, list := filesSite(t)
	pressFiles(t, c, srv, url.Values{})
	HostClosed(t.Context(), app, "acme/app", "Adds the files.\n\nFixes repo-files\n")
	if open := openFilesTasks(t, list); len(open) != 0 {
		t.Fatalf("the task is still open: %+v", open)
	}
}
