package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/reviewkindsui"
)

// resultsStore is the site's store that also counts, from saved facts, the
// tasks of each kind a review sent back (#1737): it keeps what it was asked.
type resultsStore struct {
	fakeLaunchers
	results map[string]stats.BuilderKindResult
	asked   []stats.BuilderKind
	calls   int
}

func (f *resultsStore) BuilderKindResults(_ context.Context, _ string, kinds []stats.BuilderKind, _ time.Time) (map[string]stats.BuilderKindResult, error) {
	f.calls++
	f.asked = kinds
	return f.results, nil
}

// The Builders panel says, for each kind, how many tasks were sent back
// before and since it was on, from the saved counts alone; a side under 30
// tasks says "Too few to tell yet", never a percentage; a kind with no
// "before" says only what happened since. The Reviewers panel says none of it.
func TestBuildersPanelShowsIfAKindHelps(t *testing.T) {
	t.Parallel()
	p, _ := kindSite(t)
	fs := &resultsStore{fakeLaunchers: fakeLaunchers{saved: map[string]launcher.Launcher{}}}
	p.app.Launch.Store = fs
	p.raw(http.MethodPost, "/panel/"+reviewkindsui.AddID, databaseOn(p))
	side := func(tasks, back int) stats.BuilderSide { return stats.BuilderSide{Tasks: tasks, SentBack: back} }
	builders := func() string { return panelText(p.open("builders")) }

	fs.results = map[string]stats.BuilderKindResult{"database": {Known: true, Before: side(40, 6), Since: side(35, 3)}}
	body := builders()
	wantIn(t, "both sides", body, "Database", "before it was on: 6 of 40 tasks sent back; since: 3 of 35 tasks sent back")
	wantNotIn(t, "both sides", body, "%")
	if len(fs.asked) != 1 || fs.asked[0].Name != "Database" || fs.asked[0].OnSince.IsZero() {
		t.Fatalf("asked for %+v, want Database with the time it was turned on", fs.asked)
	}

	fs.results = map[string]stats.BuilderKindResult{"database": {Known: true, Before: side(40, 6), Since: side(29, 3)}}
	body = builders()
	wantIn(t, "few since", body, "before it was on: 6 of 40 tasks sent back; since: Too few to tell yet")
	wantNotIn(t, "few since", body, "%", "3 of 29")

	fs.results = map[string]stats.BuilderKindResult{"database": {Known: true, Since: side(31, 2)}}
	wantIn(t, "no before", builders(), "2 of 31 tasks sent back since it was on")

	fs.results = map[string]stats.BuilderKindResult{"database": {Known: true, Before: side(4, 1), Since: side(5, 0)}}
	body = builders()
	wantIn(t, "both few", body, "Too few to tell yet")
	wantNotIn(t, "both few", body, "%", "sent back")

	fs.results = nil // the store can't say: the row says nothing more
	wantNotIn(t, "none", builders(), "sent back", "Too few")

	calls := fs.calls
	if body := panelText(p.open("reviewers")); strings.Contains(body, "sent back") || fs.calls != calls {
		t.Fatalf("the Reviewers panel read or showed what the Builders panel does: calls %d→%d", calls, fs.calls)
	}
}
