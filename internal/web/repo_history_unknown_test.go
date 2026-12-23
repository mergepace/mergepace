package web

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
)

// #346: "Undo this merge" is offered only from this repository's own
// merge: not from one saved before the repository was created, and not
// while its creation time isn't known (fail closed).
func TestUndoFactsUseOnlyTheRepositorysOwnMerge(t *testing.T) {
	t.Parallel()
	merged := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name        string
		created     time.Time
		wantRefused bool
	}{
		{"created before the merge (renamed)", merged.Add(-24 * time.Hour), false},
		{"created after the merge (name reused)", merged.Add(24 * time.Hour), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, app, _, _ := undoMergeSite(t, "write", events.MergedByMergepace())
			app.RepoIDs = createdAt(t, tc.created)
			if v := app.undoFacts("acme/app", 7); (v.Refused != "") != tc.wantRefused {
				t.Errorf("Refused = %q, want refused %v", v.Refused, tc.wantRefused)
			}
		})
	}
	t.Run("creation time not known yet", func(t *testing.T) {
		t.Parallel()
		_, app, _, _ := undoMergeSite(t, "write", events.MergedByMergepace())
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		app.RepoIDs = &github.RepoIDs{FetchCreated: func(ctx context.Context, _, _ string) (string, time.Time, error) {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return "", time.Time{}, context.Canceled
		}}
		if v := app.undoFacts("acme/app", 7); v.Refused != historyReading || !v.Merged.IsZero() {
			t.Errorf("Refused = %q, Merged = %v: nothing may be offered while it is unknown", v.Refused, v.Merged)
		}
	})
}
