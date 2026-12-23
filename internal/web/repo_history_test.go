package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
)

// unknownCreated is RepoIDs whose creation time never arrives (until the test ends).
func unknownCreated(t *testing.T) *github.RepoIDs {
	t.Helper()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	return &github.RepoIDs{FetchCreated: func(ctx context.Context, _, _ string) (string, time.Time, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return "", time.Time{}, context.Canceled
	}}
}

// createdAt makes a RepoIDs whose repository acme/app has ID "9" and was
// created at created, and reads it once so it is kept (a page never waits
// for it).
func createdAt(t *testing.T, created time.Time) *github.RepoIDs {
	t.Helper()
	ids := &github.RepoIDs{FetchCreated: func(context.Context, string, string) (string, time.Time, error) {
		return "9", created, nil
	}}
	if _, err := ids.Current(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestOwnEvents(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	evs := []events.Event{{At: at.Add(-time.Hour)}, {At: at}, {At: at.Add(time.Hour)}}
	if got := ownEvents(evs, at); len(got) != 2 || !got[0].At.Equal(at) {
		t.Errorf("events from the creation time on are kept, earlier ones dropped: %v", got)
	}
	if got := ownEvents(evs, time.Time{}); len(got) != 3 {
		t.Errorf("no creation time keeps everything: %v", got)
	}
}

// #346: a new repository that took an old repository's name shows nothing
// of the old one's task #41 and pull request #7, and a renamed repository
// (created before its events) keeps its history.
func TestTaskPageCutsHistoryBeforeTheRepositoryWasCreated(t *testing.T) {
	t.Parallel()
	old := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	oldEvs := []events.Event{
		{At: old, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/builder-a", Task: "#41"},
		{At: old.Add(time.Minute), Repo: "acme/app", Kind: events.PROpened, Task: "#41", PR: 7},
		{At: old.Add(time.Hour), Repo: "acme/app", Kind: events.PRMerged, Task: "#41", PR: 7},
	}
	cases := []struct {
		name    string
		created time.Time
		path    string
		own     bool
	}{
		{"task, new repository", old.Add(24 * time.Hour), "/r/acme/app/task/%2341", false},
		{"pull request, new repository", old.Add(24 * time.Hour), "/r/acme/app/pr/7", false},
		{"task, renamed repository", old.Add(-24 * time.Hour), "/r/acme/app/task/%2341", true},
		{"pull request, renamed repository", old.Add(-24 * time.Hour), "/r/acme/app/pr/7", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, app, _, browser := signedInMergeSite(t)
			app.RepoIDs = createdAt(t, tc.created)
			app.Why = fakeWhy{evs: oldEvs}
			seedCards(app, liveData{Repo: "acme/app"})
			_, body := whyPage(t, browser, srv.URL, tc.path)
			if got := strings.Contains(body, "Pull request opened"); got != tc.own {
				t.Errorf("shows the saved history = %v, want %v:\n%s", got, tc.own, body)
			}
			if got := strings.Contains(body, "/undo/7") || strings.Contains(body, "Merged on"); got && !tc.own {
				t.Errorf("a repository created after the merge offers its undo or calls it merged")
			}
			if !tc.own && !strings.Contains(body, "Nothing saved about it yet") {
				t.Errorf("a new repository's page should say nothing is saved:\n%s", body)
			}
		})
	}
}

// #346: while the creation time isn't kept, the page shows no history, no
// merged state and no Undo, says it is still reading, and doesn't wait for
// the code host.
func TestTaskPageStillReadingWhileCreationTimeUnknown(t *testing.T) {
	t.Parallel()
	srv, app, _, browser := signedInMergeSite(t)
	app.RepoIDs = unknownCreated(t)
	old := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	app.Why = fakeWhy{evs: []events.Event{
		{At: old, Repo: "acme/app", Kind: events.PROpened, Task: "#41", PR: 7},
		{At: old.Add(time.Hour), Repo: "acme/app", Kind: events.PRMerged, Task: "#41", PR: 7},
	}}
	code, body := whyPage(t, browser, srv.URL, "/r/acme/app/pr/7")
	if code != http.StatusOK {
		t.Fatalf("%d", code)
	}
	for _, bad := range []string{"Pull request opened", "/undo/7", "Merged on"} {
		if strings.Contains(body, bad) {
			t.Errorf("shows %q from history that may be another repository's", bad)
		}
	}
	if !strings.Contains(body, "Reading its history") {
		t.Errorf("doesn't say it is still reading:\n%s", body)
	}
}
