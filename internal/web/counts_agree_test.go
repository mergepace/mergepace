package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// The account menu says the badge's number, and the messages not read yet
// have their own name and link: here one of two is about a repository the
// person no longer lists, so it is unread and asks nothing.
func TestBellMenuSaysTheBadgesNumber(t *testing.T) {
	t.Parallel()
	srv, app, c, st := notifySite(t)
	withMyRepos(t, app)
	addLooserChangeIn(t, st, "acme/app")
	addLooserChangeIn(t, st, "acme/gone")
	_, page := get(t, c, srv.URL+"/settings")
	if n := pillOf(t, page); n != 1 {
		t.Fatalf("the badge says %d, want 1", n)
	}
	menu := between(page, `<ul role="menu" aria-label="Account">`, `</ul>`)
	wantAll(t, menu, `href="/needs">Needs you (1)</a>`, `href="/needs#notes-more">What you were told (2 new)</a>`)
}

// sentStarts is a store whose reads stop at 1,000 starts, while its database
// counts all sent of them.
type sentStarts struct {
	*fakeLaunchers
	sent int
}

func (s sentStarts) SentStarts(context.Context, string, time.Time) (int, error) { return s.sent, nil }

// 201 runs that did nothing are a fifth of 1,000 starts and under a tenth of
// 2,500: the item goes by every start of the week, not by those one read
// answers with.
func TestEmptyRunsShareIsOfAllStarts(t *testing.T) {
	t.Parallel()
	now := tokenNow
	evs := make([]stats.Event, 201)
	for i := range evs {
		evs[i] = stats.Event{Kind: events.StartEmpty, Detail: events.StartEmptyDetailFor("-", "-", nil, "new_work", "no_free_task"), At: now.Add(-time.Hour)}
	}
	for sent, want := range map[int]string{2500: "", 1900: "Runs that did nothing: 201 of 1900 in the last 7 days."} {
		s := &Server{Now: func() time.Time { return now }, Usage: &fakePrevented{fakeReportUsage: usageRows(), evs: evs}}
		s.Launch.Store = sentStarts{&fakeLaunchers{}, sent}
		got := ""
		if e := s.emptyRunsNeed(context.Background(), "acme/app"); e != nil {
			got = liveData{Repo: "acme/app"}.emptyRunsRow(*e).Line
		}
		if (got == "") != (want == "") || !strings.HasPrefix(got, want) {
			t.Errorf("of %d starts: %q, want %q", sent, got, want)
		}
	}
}

// A workspace with no connected account says the plan it is on and that
// plan's cap, or that it isn't known yet: never that it has no cap.
func TestPlanOfAnEmptyWorkspace(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name        string
		merges      int
		line, value string
	}{
		{"a cap", 300, "Free: 300 merged agent pull requests a month, once an account is connected", ">Free<"},
		{"no cap known", 0, "This workspace's plan isn't known until an account is connected", ">Not known yet<"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			o, f := newOrgPageSite(t, "", nil, nil)
			p := planRowsServer(nil, "")
			o.app.Plans, o.app.OrgCapState = p.Plans, p.OrgCapState
			l := orglimits.From(config.OrgLimits{MergesPerMonth: &c.merges})
			o.app.limits().caps = &l
			f.add(workspaces.Workspace{ID: freshID, Name: "Fresh", Slug: "fresh", MadeBy: workspaces.Person{ID: "1", Login: "octo"}})
			for where, page := range map[string]string{"the row": mustGet(t, o, "/w/fresh/settings"), "the panel": mustGet(t, o, "/w/fresh/settings?open=plan")} {
				wantIn(t, where, page, c.line)
				wantNotIn(t, where, page, "No monthly cap", "No cap<")
			}
			wantIn(t, "the row", mustGet(t, o, "/w/fresh/settings"), c.value)
		})
	}
}

// The Plan row says how many are left, and "Capped" only once none is.
func TestPlanRowSaysHowManyAreLeft(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		state orglimits.CapState
		want  string
	}{
		{orglimits.CapState{Used: 62, Cap: 300}, "238 left"},
		{orglimits.CapState{Used: 299, Cap: 300}, "1 left"},
		{orglimits.CapState{Used: 300, Cap: 300}, "Capped"},
		{orglimits.CapState{Used: 3200, Cap: 3000}, "Capped"},
		{orglimits.CapState{Cap: 5000}, "5,000 left"},
		{orglimits.CapState{Cap: 1, Unread: true}, "Unknown"},
		{orglimits.CapState{}, "No cap"},
	} {
		if got := capValue(c.state); got != c.want {
			t.Errorf("%+v: %q, want %q", c.state, got, c.want)
		}
	}
	o, _ := newOrgPageSite(t, "", nil, nil)
	p := planRowsServer(nil, "")
	o.app.Plans, o.app.OrgCapState = p.Plans, p.OrgCapState
	code, page := o.get("/w/fabrikam/settings")
	if code != http.StatusOK {
		t.Fatal(code)
	}
	wantIn(t, "the workspace's row", page, "41 of 50 merged agent pull requests this month", ">9 left<")
	wantNotIn(t, "the workspace's row", page, ">Capped<")
	wantIn(t, "its panel", mustGet(t, o, "/w/fabrikam/settings?open=plan"), "41 of 50 merged agent pull requests used this month on Free, 9 left")
}
