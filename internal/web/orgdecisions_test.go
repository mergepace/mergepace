package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/launcher"
)

// orgDecisionsFake is decisionsFake with DecisionsIn. Like a broken store,
// it answers every repository's decisions, asked or not, so the page's own
// filter is what keeps the others out.
type orgDecisionsFake struct {
	*decisionsFake
	asked [][]string
}

func (f *orgDecisionsFake) DecisionsIn(_ context.Context, repos []string, limit int) ([]decisions.Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, append([]string(nil), repos...))
	if f.err != nil {
		return nil, f.err
	}
	var out []decisions.Decision
	for i := len(f.rows) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, f.rows[i])
	}
	return out, nil
}

func newOrgDecisionsFake(err error) *orgDecisionsFake {
	return &orgDecisionsFake{decisionsFake: &decisionsFake{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, err: err}}
}

// The organization's Decisions page lists, newest first, the decisions of
// the organization's repositories the person can read, each leading to it
// on its repository's page, and never a decision of a repository they
// can't read (a private one included), even when the store answers it.
// The organization's Rules tab leads there; the page itself only lists.
func TestOrgDecisionsPage(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	fake := newOrgDecisionsFake(nil)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for i, d := range []decisions.Decision{
		{Repo: "acme/app", Issue: 12, Text: "Use Postgres, not SQLite", Who: "alex"},
		{Repo: "acme/secret", Text: "Private plan nobody else may read", Who: "alex"},
		{Repo: "acme/app", Text: "Docs changes need no second review", Who: "octo"},
	} {
		d.When = at.Add(time.Duration(i) * time.Hour)
		if _, err := fake.SaveDecision(context.Background(), d); err != nil {
			t.Fatal(err)
		}
	}
	fake.rows[0] = fake.rows[0].Strike("octo", at.AddDate(0, 0, 2))
	o.app.Launch.Store = fake

	page := mustGet(t, o, "/w/acme/decisions")
	wantIn(t, "decisions", page, "Recorded decisions", "Use Postgres, not SQLite", "Docs changes need no second review",
		"acme/app · alex · ", "answers #12", "replaced on 2026-12-03",
		`href="/r/acme/app/knowledge?open=dec#decision-1"`, `href="/r/acme/app/knowledge?open=dec#decision-3"`,
		"1 repository you can see here", "open its repository's Knowledge page")
	wantNotIn(t, "decisions", page, "Private plan", "acme/secret", ">Strike<", "Record a decision")
	if i, j := strings.Index(page, "Docs changes"), strings.Index(page, "Use Postgres"); i < 0 || j < i {
		t.Errorf("not newest first")
	}
	// Only the repositories the person can read are asked for.
	if len(fake.asked) != 1 || strings.Join(fake.asked[0], ",") != "acme/app" {
		t.Errorf("asked for %v, want acme/app only", fake.asked)
	}
	// Rules is the tab it is under, and Rules leads to it.
	wantIn(t, "tab", page, `href="/w/acme/rules" aria-current="page"`)
	rules := mustGet(t, o, "/w/acme/rules")
	wantIn(t, "rules", rules, `<a href="/w/acme/decisions">Decisions</a>`)
	if how := mustGet(t, o, "/w/acme/team"); strings.Contains(how, `href="/w/acme/decisions"`) {
		t.Errorf("How much links to Decisions; only Rules does")
	}
}

// Nothing to list, no database, a store that can't be reached and one
// that fails each say so on the page in plain words.
func TestOrgDecisionsPageStates(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		store LauncherStore
		want  string
	}{
		"none yet":    {newOrgDecisionsFake(nil), "No decisions recorded yet in the repositories you can see here."},
		"no database": {&fakeLaunchers{saved: map[string]launcher.Launcher{}}, ErrDecisionsNeedDatabase.Error()},
		"unreached":   {newOrgDecisionsFake(ErrNoDatabase), ErrDecisionsNeedDatabase.Error()},
		"failing":     {newOrgDecisionsFake(context.DeadlineExceeded), orgDecisionsUnread},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := newLevelPageSite(t)
			o.app.Launch.Store = c.store
			wantIn(t, name, mustGet(t, o, "/w/acme/decisions"), c.want)
		})
	}
}

// A project has no Decisions page, and an organization the person can't
// see has none either.
func TestOrgDecisionsPageNotFound(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	o.app.Launch.Store = newOrgDecisionsFake(nil)
	for _, target := range []string{"/w/acme/p/mobile/decisions", "/w/other/decisions"} {
		if code, _ := o.get(target); code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", target, code)
		}
	}
}
