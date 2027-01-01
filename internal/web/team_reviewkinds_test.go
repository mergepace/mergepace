package web

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/web/reviewkindsui"
)

// foundStore is the site's store that also says what each kind found, from
// saved facts: it counts its calls and the window it was asked for.
type foundStore struct {
	fakeLaunchers
	found map[string]stats.KindFound
	calls int
	since time.Time
}

func (f *foundStore) KindsFound(_ context.Context, _ string, since time.Time) (map[string]stats.KindFound, error) {
	f.calls++
	f.since = since
	return f.found, nil
}

// The Reviewers panel says, for each kind, how many pull requests it read and
// how often it asked for a change in 30 days (#1237), and a kind that read 50
// and asked for nothing says so on its own panel, where Turn off asks
// "Looser:" first. The Builders panel says nothing about it.
func TestReviewersPanelShowsWhatKindsFound(t *testing.T) {
	t.Parallel()
	p, _ := kindSite(t)
	fs := &foundStore{fakeLaunchers: fakeLaunchers{saved: map[string]launcher.Launcher{}}, found: map[string]stats.KindFound{"database": {Read: 12, Asked: 2}}}
	p.app.Launch.Store = fs
	p.raw(http.MethodPost, "/panel/"+reviewkindsui.AddID, databaseOn(p))

	wantIn(t, "reviewers", panelText(p.open("reviewers")), "Database", "read 12 pull requests, asked for a change 2 times in 30 days")
	wantNotIn(t, "builders", panelText(p.open("builders")), "asked for a change")
	if fs.calls == 0 || fs.since.IsZero() {
		t.Fatalf("the saved counts weren't read: %+v", fs)
	}
	body := panelText(p.open(reviewkindsui.ID("Database")))
	wantNotIn(t, "kind panel", body, "asked for no change")

	// Found nothing in 50: the panel says why Turn off is there, and the press asks first.
	fs.found = map[string]stats.KindFound{"database": {Read: 50}}
	_, _, panel := p.hx(http.MethodGet, "/r/acme/app/panel/"+reviewkindsui.ID("Database")+"?from=reviewers", nil)
	wantIn(t, "idle kind", panelText(panel), "Database read 50 pull requests in 30 days and asked for no change", "Turn off")
	fs.found = map[string]stats.KindFound{"database": {Read: 49}}
	_, _, panel = p.hx(http.MethodGet, "/r/acme/app/panel/"+reviewkindsui.ID("Database")+"?from=reviewers", nil)
	wantNotIn(t, "49 reads", panelText(panel), "asked for no change")
	off := p.form(reviewkindsui.ID("Database"))
	off.Set("turn", "off")
	wantIn(t, "turn off", p.raw(http.MethodPost, "/panel/"+reviewkindsui.ID("Database"), url.Values(off)), `class="ui-looser"`)
}

// The saved counts are read only for the Reviewers panel: opening the
// Builders panel, or a kind from it, never reads them.
func TestBuildersPanelDoesNotReadWhatKindsFound(t *testing.T) {
	t.Parallel()
	p, _ := kindSite(t)
	fs := &foundStore{fakeLaunchers: fakeLaunchers{saved: map[string]launcher.Launcher{}}, found: map[string]stats.KindFound{"database": {Read: 12, Asked: 2}}}
	p.app.Launch.Store = fs
	p.raw(http.MethodPost, "/panel/"+reviewkindsui.AddID, databaseOn(p))

	p.open("builders")
	p.hx(http.MethodGet, "/r/acme/app/panel/"+reviewkindsui.ID("Database")+"?from=builders", nil)
	if fs.calls != 0 {
		t.Fatalf("the Builders panel read the saved counts %d times", fs.calls)
	}
	p.open("reviewers")
	if fs.calls == 0 {
		t.Fatal("the Reviewers panel didn't read the saved counts")
	}
}
