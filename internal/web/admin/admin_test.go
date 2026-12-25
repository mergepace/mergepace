package admin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/admin/admintest"
)

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// fake is every store the page reads: the list, and the deletions.
type fake struct {
	*admintest.List
	mu         sync.Mutex
	rows       map[string]store.OrgDelete
	deleteAsks []store.OrgDelete
	reads      int
	owners     store.RepoOwners
	ownersErr  error
}

func (f *fake) AskOrgDelete(_ context.Context, d store.OrgDelete, now time.Time) (store.OrgDelete, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d.Reason, d.Asked, d.Due = store.OrgDeleteAsked, now, now
	f.deleteAsks = append(f.deleteAsks, d)
	f.rows[d.Org] = d
	return d, nil
}

func (f *fake) OrgDeleteOf(ctx context.Context, org string) (store.OrgDelete, bool, error) {
	rows, _ := f.OrgDeletesOf(ctx, []string{org})
	d, ok := rows[org]
	return d, ok, nil
}

func (f *fake) OrgDeletesOf(_ context.Context, orgs []string) (map[string]store.OrgDelete, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	out := map[string]store.OrgDelete{}
	for _, o := range orgs {
		if d, ok := f.rows[o]; ok {
			out[o] = d
		}
	}
	return out, nil
}

func (f *fake) OwnerIDOf(context.Context, string) (store.RepoOwners, error) {
	return f.owners, f.ownersErr
}

// rig is a mux with the page registered on fakes, and what it rendered.
// OrgsSearch finds the organizations whose name holds q.
func (f *fake) OrgsSearch(_ context.Context, q string, limit int) ([]store.OrgRow, error) {
	var out []store.OrgRow
	for _, o := range f.Orgs {
		if strings.Contains(o.Org, strings.ToLower(q)) && len(out) < limit {
			out = append(out, o)
		}
	}
	return out, nil
}

type rig struct {
	f      *fake
	mux    *http.ServeMux
	admin  bool
	host   string
	hx     bool
	kicks  int
	login  string
	caps   orglimits.Limits
	viewed []*View
	// signedIn is when the operator signed in; acts the log's lines.
	signedIn time.Time
	acts     []store.OperatorAct
}

func (g *rig) LogOperatorAct(_ context.Context, a store.OperatorAct) (int64, error) {
	g.acts = append(g.acts, a)
	return int64(len(g.acts)), nil
}

// newRig has a database (f), an admin and a code host, as a server runs.
func newRig(t *testing.T, f *fake) *rig {
	t.Helper()
	if f != nil && f.rows == nil {
		f.rows = map[string]store.OrgDelete{}
	}
	g := &rig{f: f, admin: true, host: "git.example", login: "octo", mux: http.NewServeMux(), caps: orglimits.ForServer(config.OrgLimits{}, false), signedIn: t0.Add(-time.Minute)}
	d := Deps{
		IsAdmin: func(*http.Request) bool { return g.admin },
		Login:   func(*http.Request) string { return g.login },
		Now:     func() time.Time { return t0 },
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		List: func() ListStore {
			if g.f == nil {
				return nil
			}
			return g.f
		},
		Deletes: func() DeleteStore {
			if g.f == nil {
				return nil
			}
			return g.f
		},
		Use: func() UseReader {
			if g.f == nil {
				return nil
			}
			return g.f
		},
		Owners: func() OwnerReader {
			if g.f == nil {
				return nil
			}
			return g.f
		},
		Caps:        func() orglimits.Limits { return g.caps },
		Off:         func() []Off { return []Off{{Name: "approval keys", Why: "no store"}} },
		Host:        func() string { return g.host },
		KickDeletes: func() { g.kicks++ },
		SignedInAt:  func(*http.Request) time.Time { return g.signedIn },
		SignInAgain: func(back string) string { return "/sign-in?back=" + url.QueryEscape(back) },
		Acts:        func() ActLog { return g },
		IsHX:        func(*http.Request) bool { return g.hx },
		Render: func(w http.ResponseWriter, _ *http.Request, v *View) {
			g.viewed = append(g.viewed, v)
			w.Header().Set("Cache-Control", "no-store")
			fmt.Fprintf(w, "page problem=%q rows=%d", v.Problem, len(v.Rows))
		},
		Wrap: func(h http.HandlerFunc) http.Handler { return h },
	}
	Register(g.mux, d)
	return g
}

func (g *rig) get(path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	g.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

// post presses Remove with v, picking a reason when v has none.
func (g *rig) post(v url.Values) *httptest.ResponseRecorder {
	if !v.Has("why") {
		v.Set("why", "they_asked")
	}
	r := httptest.NewRequest(http.MethodPost, "/admin/remove", strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	g.mux.ServeHTTP(w, r)
	return w
}

func (g *rig) last(t *testing.T) *View {
	t.Helper()
	if len(g.viewed) == 0 {
		t.Fatal("nothing rendered")
	}
	return g.viewed[len(g.viewed)-1]
}

func TestListsAPageAtATime(t *testing.T) {
	t.Parallel()
	var orgs []store.OrgRow
	for i := range PageSize + 1 {
		orgs = append(orgs, store.OrgRow{Org: fmt.Sprintf("org%03d", i), Repos: 1, Added: t0})
	}
	orgs[0] = store.OrgRow{Org: "acme", Repos: 450, Added: t0}
	f := &fake{List: &admintest.List{Orgs: orgs, Today: 3, Use: map[string]orglimits.Counts{"acme": {orglimits.Repositories: 450}}, Agents: map[string]int{"acme": 2}}}
	g := newRig(t, f)
	if w := g.get("/admin/workspaces"); w.Code != http.StatusOK {
		t.Fatalf("%d", w.Code)
	}
	v := g.last(t)
	if len(v.Rows) != PageSize || v.Rows[0].Org != "acme" || v.Rows[0].Repos != 450 || v.Rows[0].Agents != 2 {
		t.Fatalf("rows: %d, first %+v", len(v.Rows), v.Rows[0])
	}
	if len(v.Rows[0].Near) != 1 || !strings.Contains(v.Rows[0].Near[0], "450 of 500 repositories") {
		t.Errorf("near: %v", v.Rows[0].Near)
	}
	if v.NewToday != 3 || v.Next != "org099" || v.After != "" || len(v.Off) != 1 || !v.CanFillHost || !v.CanSearch {
		t.Errorf("view: %+v", v)
	}
	if f.Limits[0] != PageSize {
		t.Errorf("asked for %d a page, want %d", f.Limits[0], PageSize)
	}
	// Agents are counted for the page's organizations only, in one read.
	if len(f.Asked) != 1 || len(f.Asked[0]) != PageSize || f.Asked[0][0] != "acme" {
		t.Errorf("agents counted for %v", f.Asked)
	}
	g.get("/admin/workspaces?after=org099")
	v = g.last(t)
	if len(v.Rows) != 1 || v.Rows[0].Org != "org100" || v.Next != "" || v.After != "org099" {
		t.Errorf("last page: %+v", v)
	}
}

func TestStates(t *testing.T) {
	t.Parallel()
	g := newRig(t, &fake{List: &admintest.List{Today: 4}})
	n := 10
	g.caps = orglimits.ForServer(config.OrgLimits{NewOrgsPerDay: &n}, false)
	g.get("/admin/workspaces")
	if v := g.last(t); v.NewToday != 4 || v.NewCap != 10 || len(v.Rows) != 0 {
		t.Errorf("daily cap: %+v", v)
	}
	// Agents that can't be counted are unread, not 0.
	g = newRig(t, &fake{List: &admintest.List{Orgs: []store.OrgRow{{Org: "acme", Repos: 1}}, AgentsDown: true}})
	g.get("/admin/workspaces")
	if v := g.last(t); !v.AgentsUnread || len(v.Rows) != 1 {
		t.Errorf("agents down: %+v", v)
	}
	g = newRig(t, &fake{List: &admintest.List{Down: true}})
	g.get("/admin/workspaces")
	if v := g.last(t); !v.Unread || !v.NewUnread {
		t.Errorf("down: %+v", v)
	}
	// No database: no list, nothing to remove.
	g = newRig(t, nil)
	g.get("/admin/workspaces")
	if v := g.last(t); !v.NoDB {
		t.Errorf("no database: %+v", v)
	}
}

// Only whoever runs the server opens the page or removes: everyone else
// gets 404, and nothing is asked to be deleted (fail closed).
func TestAdminsOnly(t *testing.T) {
	t.Parallel()
	f := &fake{List: &admintest.List{Orgs: []store.OrgRow{{Org: "acme", Repos: 1}}}}
	g := newRig(t, f)
	g.admin = false
	if w := g.get("/admin/workspaces"); w.Code != http.StatusNotFound {
		t.Errorf("GET: %d", w.Code)
	}
	if w := g.post(url.Values{"org": {"acme"}}); w.Code != http.StatusNotFound {
		t.Errorf("POST: %d", w.Code)
	}
	if len(f.deleteAsks) != 0 || len(g.viewed) != 0 || g.kicks != 0 {
		t.Errorf("asked %+v, rendered %d, kicked %d", f.deleteAsks, len(g.viewed), g.kicks)
	}
}

func TestRemove(t *testing.T) {
	t.Parallel()
	f := &fake{List: &admintest.List{Orgs: []store.OrgRow{{Org: "acme", Repos: 1}}}}
	g := newRig(t, f)
	w := g.post(url.Values{"org": {" Acme "}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/admin/workspaces?removed=acme" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Location"))
	}
	if len(f.deleteAsks) != 1 || f.deleteAsks[0].Org != "acme" || f.deleteAsks[0].By != "octo" || f.deleteAsks[0].Host != "git.example" || g.kicks != 1 {
		t.Fatalf("asked %+v, kicks %d", f.deleteAsks, g.kicks)
	}
	// A name that isn't an organization: refused, nothing asked, not kept.
	w = g.post(url.Values{"org": {"a/b"}})
	if w.Code != http.StatusBadRequest || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(g.last(t).Problem, "Pick an organization from the list") {
		t.Errorf("bad name: %d %q", w.Code, g.last(t).Problem)
	}
	if w = g.post(url.Values{"org": {""}}); w.Code != http.StatusBadRequest {
		t.Errorf("empty: %d", w.Code)
	}
	if len(f.deleteAsks) != 1 {
		t.Errorf("asked again: %+v", f.deleteAsks)
	}
	// Without a database, nothing can be removed.
	g = newRig(t, nil)
	if w = g.post(url.Values{"org": {"acme"}}); w.Code != http.StatusServiceUnavailable || !strings.Contains(g.last(t).Problem, "needs Mergepace's database") {
		t.Errorf("no database: %d", w.Code)
	}
}

// An htmx press is answered with the block, 200 whatever happened, the
// problem inside it; on success, the progress of the removal asked for.
func TestRemoveSwapsItsBlock(t *testing.T) {
	t.Parallel()
	f := &fake{List: &admintest.List{Orgs: []store.OrgRow{{Org: "acme", Repos: 1}}}}
	g := newRig(t, f)
	g.hx = true
	w := g.post(url.Values{"org": {"a/b"}})
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || g.last(t).Problem == "" {
		t.Fatalf("refused: %d %q", w.Code, g.last(t).Problem)
	}
	w = g.post(url.Values{"org": {"acme"}})
	if w.Code != http.StatusOK || g.last(t).Removing == nil || g.last(t).Removing.Org != "acme" {
		t.Fatalf("removed: %d %+v", w.Code, g.last(t).Removing)
	}
}

// Remove asks with the organization's account ID when every repository
// recorded the same; with none, or two, without one; when the IDs can't be
// read, nothing is asked and the admin is told to press again.
func TestRemoveRecordedOwner(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		owners store.RepoOwners
		err    error
		want   string // the owner ID asked with; "-" for nothing asked
	}{
		{"recorded", store.RepoOwners{IDs: []int64{7}}, nil, "7"},
		{"a repository without one", store.RepoOwners{IDs: []int64{7}, Unrecorded: true}, nil, ""},
		{"two accounts", store.RepoOwners{IDs: []int64{7, 8}}, nil, ""},
		{"none", store.RepoOwners{}, nil, ""},
		{"unread", store.RepoOwners{}, errors.New("database down"), "-"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := &fake{List: &admintest.List{}, owners: tc.owners, ownersErr: tc.err}
			g := newRig(t, f)
			w := g.post(url.Values{"org": {"acme"}})
			if tc.want == "-" {
				if w.Code != http.StatusServiceUnavailable || len(f.deleteAsks) != 0 || !strings.Contains(g.last(t).Problem, "press Remove again in a minute") {
					t.Fatalf("%d, asked %+v", w.Code, f.deleteAsks)
				}
				return
			}
			if w.Code != http.StatusSeeOther || len(f.deleteAsks) != 1 || f.deleteAsks[0].OwnerID != tc.want {
				t.Fatalf("%d, asked %+v", w.Code, f.deleteAsks)
			}
		})
	}
	// Without a code host, the owners aren't read at all.
	f := &fake{List: &admintest.List{}, ownersErr: errors.New("never read")}
	g := newRig(t, f)
	g.host = ""
	if w := g.post(url.Values{"org": {"acme"}}); w.Code != http.StatusSeeOther {
		t.Errorf("no host: %d", w.Code)
	}
}

// A row whose removal is under way says so, read in one go for the page,
// and the page's own kick starts a stopped one again; one waiting for its
// day after an uninstall, one due but not yet checked with the code host,
// and one with nothing started, keep Remove.
func TestRowsRemoving(t *testing.T) {
	t.Parallel()
	f := &fake{
		List: &admintest.List{Orgs: []store.OrgRow{{Org: "acme", Repos: 1}, {Org: "due", Repos: 1}, {Org: "later", Repos: 2}, {Org: "nohost", Repos: 1}}},
		rows: map[string]store.OrgDelete{
			"acme":   {Org: "acme", Host: "git.example", Reason: store.OrgDeleteAsked, Asked: t0, Due: t0, Started: t0, Done: 1, Total: 2},
			"due":    {Org: "due", Reason: store.OrgDeleteUninstalled, Asked: t0.Add(-store.OrgDeleteWait), Due: t0.Add(-time.Minute), Total: 2},
			"later":  {Org: "later", Reason: store.OrgDeleteUninstalled, Asked: t0, Due: t0.Add(store.OrgDeleteWait), Total: 2},
			"nohost": {Org: "nohost", Reason: store.OrgDeleteAsked, Asked: t0, Due: t0, Started: t0, Done: 1, Total: 2},
		},
	}
	g := newRig(t, f)
	g.get("/admin/workspaces")
	rows := map[string]Org{}
	for _, r := range g.last(t).Rows {
		rows[r.Org] = r
	}
	if !rows["acme"].Removing || rows["due"].Removing || rows["later"].Removing {
		t.Errorf("removing: %+v", rows)
	}
	// This server can give nohost its code host, so its removal reads as
	// not under way, and Remove on its page stays.
	if rows["nohost"].Removing {
		t.Errorf("host: %+v", rows)
	}
	if f.reads != 1 {
		t.Errorf("removals read %d times, want once for the page", f.reads)
	}
	if g.kicks != 1 {
		t.Errorf("kicked %d times, want once", g.kicks)
	}
}

// ?removed= says how far the removal asked for got, and starts one that is
// due or stopped partway; one waiting for its day, or finished, isn't
// started.
func TestRemovedShowsProgress(t *testing.T) {
	t.Parallel()
	f := &fake{List: &admintest.List{}, rows: map[string]store.OrgDelete{
		"acme":     {Org: "acme", Host: "git.example", Reason: store.OrgDeleteAsked, Asked: t0.Add(-time.Hour), Due: t0.Add(-time.Hour), Started: t0.Add(-time.Hour), Done: 1, Total: 2},
		"later":    {Org: "later", Host: "git.example", Reason: store.OrgDeleteAsked, Asked: t0, Due: t0.Add(24 * time.Hour), Total: 2},
		"uninst":   {Org: "uninst", Reason: store.OrgDeleteUninstalled, Asked: t0, Due: t0.Add(24 * time.Hour)},
		"finished": {Org: "finished", Host: "git.example", Reason: store.OrgDeleteAsked, Asked: t0, Due: t0, Finished: t0},
		"nohost":   {Org: "nohost", Reason: store.OrgDeleteAsked, Asked: t0, Due: t0, Started: t0},
	}}
	g := newRig(t, f)
	g.get("/admin/workspaces?removed=later")
	if v := g.last(t); v.Removing == nil || !v.RemovingLater || g.kicks != 0 {
		t.Errorf("later: %+v, kicks %d", v, g.kicks)
	}
	g.get("/admin/workspaces?removed=acme")
	if v := g.last(t); v.Removing == nil || v.RemovingLater || v.RemovingNoHost || g.kicks != 1 {
		t.Errorf("acme: %+v, kicks %d", v, g.kicks)
	}
	g.get("/admin/workspaces?removed=uninst")
	if v := g.last(t); !v.RemovingCheck || !v.RemovingLater {
		t.Errorf("uninstalled: %+v", v)
	}
	g.get("/admin/workspaces?removed=nohost")
	if v := g.last(t); !v.RemovingNoHost || !v.CanFillHost {
		t.Errorf("nohost: %+v", v)
	}
	kicks := g.kicks
	g.get("/admin/workspaces?removed=finished")
	if v := g.last(t); v.RemovingNoHost || g.kicks != kicks {
		t.Errorf("finished: %+v, kicks %d", v, g.kicks)
	}
	// One that isn't there says nothing.
	g.get("/admin/workspaces?removed=nobody")
	if v := g.last(t); v.Removing != nil {
		t.Errorf("unknown: %+v", v.Removing)
	}
}

// A search lists the workspaces whose name holds the words, on one page
// with no next one; a store that can't search shows the list as it is.
func TestSearchByName(t *testing.T) {
	t.Parallel()
	f := &fake{List: &admintest.List{Orgs: []store.OrgRow{{Org: "acme", Repos: 1}, {Org: "acorn", Repos: 1}, {Org: "zeta", Repos: 1}}}}
	g := newRig(t, f)
	g.get("/admin/workspaces?q=+AC+")
	v := g.last(t)
	if v.Query != "AC" || !v.CanSearch || v.Next != "" || len(v.Rows) != 2 || v.Rows[0].Org != "acme" || v.Rows[1].Org != "acorn" {
		t.Errorf("search: %+v", v)
	}
	if len(f.Limits) != 0 {
		t.Errorf("a search listed the pages %v", f.Limits)
	}
	g.get("/admin/workspaces?q=nothing")
	if v := g.last(t); len(v.Rows) != 0 || v.Unread {
		t.Errorf("no match: %+v", v)
	}
	// Long words are cut, and none still lists.
	g.get("/admin/workspaces?q=" + strings.Repeat("a", 500))
	if v := g.last(t); len([]rune(v.Query)) != queryMax {
		t.Errorf("query kept %d characters, want %d", len([]rune(v.Query)), queryMax)
	}
	// A store without a search lists the pages, and says it can't search.
	g = newRig(t, f)
	g.mux = http.NewServeMux()
	Register(g.mux, Deps{
		IsAdmin: func(*http.Request) bool { return true }, Now: func() time.Time { return t0 },
		Log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
		List:    func() ListStore { return struct{ ListStore }{f} },
		Deletes: func() DeleteStore { return nil }, Use: func() UseReader { return nil }, Owners: func() OwnerReader { return nil },
		Caps: func() orglimits.Limits { return g.caps }, Off: func() []Off { return nil }, Host: func() string { return "" },
		KickDeletes: func() {}, IsHX: func(*http.Request) bool { return false },
		Render: func(w http.ResponseWriter, _ *http.Request, v *View) { g.viewed = append(g.viewed, v) },
		Wrap:   func(h http.HandlerFunc) http.Handler { return h },
	})
	g.get("/admin/workspaces?q=ac")
	if v := g.last(t); v.CanSearch || len(v.Rows) != 3 {
		t.Errorf("no search store: CanSearch %v, %d rows", v.CanSearch, len(v.Rows))
	}
}

// RemoveState: under way hides Remove (unless it waits for this server to
// give it its code host); a saved code host is kept; unread never says
// "they stay".
func TestRemoveState(t *testing.T) {
	t.Parallel()
	under := store.OrgDelete{Org: "a", Host: "git.example", Reason: store.OrgDeleteAsked, Asked: t0, Due: t0, Started: t0, Done: 1, Total: 2}
	noHost := under
	noHost.Host = ""
	for _, c := range []struct {
		name                  string
		d                     store.OrgDelete
		found, unread, canFil bool
		removing, kept        bool
	}{
		{"none saved", store.OrgDelete{}, false, false, false, false, false},
		{"under way with its host", under, true, false, false, true, true},
		{"under way without it, server can give it", noHost, true, false, true, false, false},
		{"under way without it, server can't", noHost, true, false, false, true, false},
		{"unread", under, true, true, false, false, true},
	} {
		if removing, kept := RemoveState(c.d, c.found, c.unread, c.canFil, t0); removing != c.removing || kept != c.kept {
			t.Errorf("%s: removing %v kept %v, want %v %v", c.name, removing, kept, c.removing, c.kept)
		}
	}
}

// Remove needs a signed-in operator, a sign-in from the last 15 minutes
// and a reason, and writes a line in the operator's log (#832). A press
// without one deletes nothing.
func TestRemoveNeedsAReasonAFreshSignInAndLogsIt(t *testing.T) {
	t.Parallel()
	f := &fake{List: &admintest.List{Orgs: []store.OrgRow{{Org: "acme", Repos: 1}}}}
	g := newRig(t, f)

	if w := g.post(url.Values{"org": {"acme"}, "why": {""}}); w.Code != http.StatusBadRequest || !strings.Contains(g.last(t).Problem, "Pick why") {
		t.Fatalf("no reason: %d %q", w.Code, g.last(t).Problem)
	}
	if w := g.post(url.Values{"org": {"acme"}, "why": {"because I said so"}}); w.Code != http.StatusBadRequest {
		t.Fatalf("a reason not on the list: %d", w.Code)
	}

	g.signedIn = t0.Add(-FreshFor)
	w := g.post(url.Values{"org": {"acme"}})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/sign-in?back=%2Fadmin%2Fworkspace%2Facme" {
		t.Fatalf("old sign-in: %d %q", w.Code, w.Header().Get("Location"))
	}
	g.hx = true
	if w := g.post(url.Values{"org": {"acme"}}); w.Code != http.StatusOK || w.Header().Get("HX-Redirect") != "/sign-in?back=%2Fadmin%2Fworkspace%2Facme" {
		t.Fatalf("old sign-in, htmx: %d %q", w.Code, w.Header().Get("HX-Redirect"))
	}
	g.hx = false
	g.signedIn = time.Time{}
	if w := g.post(url.Values{"org": {"acme"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("no sign-in time: %d", w.Code)
	}

	g.signedIn, g.login = t0, ""
	if w := g.post(url.Values{"org": {"acme"}}); w.Code != http.StatusForbidden || !strings.Contains(g.last(t).Problem, "signed in") {
		t.Fatalf("not signed in: %d %q", w.Code, g.last(t).Problem)
	}
	if len(f.deleteAsks) != 0 || len(g.acts) != 0 || g.kicks != 0 {
		t.Fatalf("a refused press did something: %+v %+v %d", f.deleteAsks, g.acts, g.kicks)
	}

	g.login = "octo"
	if w := g.post(url.Values{"org": {"acme"}, "why": {"misuse"}}); w.Code != http.StatusSeeOther || len(f.deleteAsks) != 1 {
		t.Fatalf("removed: %d %+v", w.Code, f.deleteAsks)
	}
	if want := (store.OperatorAct{At: t0, By: "octo", Owner: "acme", What: "Removed the workspace's data", Why: "Misuse of this server"}); len(g.acts) != 1 || g.acts[0] != want {
		t.Fatalf("log: %+v", g.acts)
	}
}

func TestFreshAndReasonText(t *testing.T) {
	t.Parallel()
	if Fresh(time.Time{}, t0) || Fresh(t0.Add(-FreshFor), t0) || !Fresh(t0.Add(-FreshFor+time.Second), t0) {
		t.Error("Fresh")
	}
	if ReasonText(ActReasons, "") != "" || ReasonText(ActReasons, "they_asked") != "They asked for it" {
		t.Error("ReasonText")
	}
}
