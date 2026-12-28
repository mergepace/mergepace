package groupconnect

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/hostconnect"
	"github.com/mergepace/mergepace/internal/hosttoken"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/workspaces"
)

var clock = time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC)

// site is a server with one host, Forge, and everything it asks: ana (77) is
// signed in with it, Owner of top and Maintainer of lone/team.
type site struct {
	h    *Handler
	mux  *http.ServeMux
	view View // the last page shown
	code int

	user    *auth.User
	pending []byte
	token   error // what reading her sign-in gives
	groups  []Group
	owns    []string
	repos   map[string][]hostconnect.Repo
	allowed oauthclient.Identity // who allows it on the host

	conns   map[string]hostconnect.Connection
	sealed  map[string]string // a connection's ID to its pair
	picks   map[string][]byte
	orgs    map[string]workspaces.Workspace // by the top-level group linked
	made    []workspaces.Workspace
	taken   []string               // organizations' names in use
	admin   []workspaces.Workspace // organizations ana is an Admin of
	linked  int                    // accounts the organization ana administers already holds
	saving  error
	missing map[string][]hostconnect.Missing
	hooked  []string // the connections webhooks were added for
	active  []string // the connections a visit woke
	removed []string // the repositories they were taken away from, with which token
	left    int
	link    error
	by      workspaces.Person // who changed something last
}

func newSite(t *testing.T) *site {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, answer := http.StatusOK, `{"access_token":"wide","token_type":"Bearer","refresh_token":"r1"}`
		if r.PostFormValue("code") != "good" {
			status, answer = http.StatusBadRequest, `{"error":"invalid_grant","error_description":"OUTSIDE TEXT"}`
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	ana := oauthclient.Identity{ID: "77", Login: "ana"}
	s := &site{allowed: ana, owns: []string{"11"}, conns: map[string]hostconnect.Connection{}, sealed: map[string]string{}, picks: map[string][]byte{}, orgs: map[string]workspaces.Workspace{},
		user:   &auth.User{AccountID: 9, Session: &access.Session{SignIns: []access.SignIn{{Provider: "forge.example"}}}},
		groups: []Group{{"22", "lone/team", "21", "lone"}, {"12", "top/sub", "11", "top"}, {"11", "top", "11", "top"}},
		repos: map[string][]hostconnect.Repo{"11": {{ID: "102", Path: "top/web"}, {ID: "101", Path: "top/sub/app"}}, "12": {{ID: "101", Path: "top/sub/app"}},
			"22": {{ID: "201", Path: "lone/team/x"}}}}
	s.h = &Handler{Sessions: s, Tokens: s, GroupTokens: groupTokens{}, Hooks: s, Sealer: plain{}, Store: func() Store { return s }, Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return clock },
		Show: func(w http.ResponseWriter, _ *http.Request, code int, v View) {
			s.view, s.code = v, code
			w.WriteHeader(code)
		},
		Hosts: []Host{{ID: "forge.example", Title: "Forge",
			Flow: oauthclient.Config{AuthorizeURL: "https://example.com/authorize", TokenURL: srv.URL + "/token", ClientID: "app", RedirectURL: "https://mergepace.example" + CallbackPath("forge.example"),
				Client: &integration.Client{Name: "test", Title: "Forge", Retries: -1, HTTP: &safehttp.Client{ConfiguredHost: true, Transport: srv.Client().Transport}}},
			Identity: func(_ context.Context, token string) (oauthclient.Identity, error) {
				if token == "wide" {
					return s.allowed, nil
				}
				return ana, nil
			},
			Groups: func(_ context.Context, token string) ([]Group, error) { return slices.Clone(s.groups), own(token) },
			Owns: func(_ context.Context, token, id string) (bool, error) {
				return slices.Contains(s.owns, id), own(token)
			},
			Repos: func(_ context.Context, token, id string) ([]hostconnect.Repo, error) {
				return slices.Clone(s.repos[id]), own(token)
			}}}}
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET "+PagePath, s.h.Page)
	s.mux.HandleFunc("GET "+PartPath, s.h.Part)
	s.mux.HandleFunc("POST "+PagePath, s.h.Connect)
	s.mux.HandleFunc("POST "+DisconnectPath, s.h.Disconnect)
	s.mux.HandleFunc("GET "+FinishPath, s.h.Finish)
	return s
}

// own refuses any token but the person's own: nobody's role or groups are read
// with a connection's.
func own(token string) error {
	if token != "mine" {
		return errors.New("read with a token that isn't the person's")
	}
	return nil
}

type plain struct{}

func (plain) Seal(id, s string) []byte { return []byte(id + "|" + s) }
func (plain) Open(id string, b []byte) (string, error) {
	return strings.TrimPrefix(string(b), id+"|"), nil
}

func (s *site) Account(*http.Request) *auth.User { return s.user }
func (s *site) SessionHash(*http.Request) string { return "session" }
func (s *site) SetPending(_ http.ResponseWriter, _ *http.Request, p []byte) error {
	if len(p) > auth.MaxPending {
		return errors.New("too big for a cookie")
	}
	s.pending = p
	return nil
}
func (s *site) TakePending(http.ResponseWriter, *http.Request) ([]byte, time.Time, bool) {
	p := s.pending
	s.pending = nil
	return p, clock, p != nil
}
func (s *site) Token(_ context.Context, session, host string) (string, error) {
	if session != "session" || host != "forge.example" {
		return "", errors.New("another session or host")
	}
	return "mine", s.token
}
func (s *site) HostConnections(_ context.Context, _ string, owners []string) (out []hostconnect.Connection, _ error) {
	for _, c := range s.conns {
		if slices.Contains(owners, c.OwnerID) {
			out = append(out, c)
		}
	}
	return out, nil
}
func (s *site) SaveHostConnection(_ context.Context, c hostconnect.Connection, pair, _ []byte, by workspaces.Person) (out []hostconnect.Repo, _ error) {
	if s.saving != nil {
		return nil, s.saving
	}
	if _, ok := s.orgs[c.OwnerID]; !ok {
		return nil, hostconnect.ErrNotLinked
	}
	for _, r := range s.conns[c.ID()].Repos {
		if !slices.Contains(c.Repos, r) {
			out = append(out, r)
		}
	}
	s.conns[c.ID()], s.by = c, by
	s.sealed[c.ID()], _ = plain{}.Open(hosttoken.SealID(c.ID()), pair)
	return out, c.Check()
}
func (s *site) DeleteHostConnection(_ context.Context, id string, by workspaces.Person) (bool, error) {
	_, ok := s.conns[id]
	delete(s.conns, id)
	s.by = by
	return ok, nil
}
func (s *site) KeepHostPicks(_ context.Context, id string, p []byte, _, _ time.Time) error {
	s.picks[id] = p
	return nil
}
func (s *site) TakeHostPicks(_ context.Context, id string, _ time.Time) ([]byte, bool, error) {
	p, ok := s.picks[id]
	delete(s.picks, id)
	return p, ok, nil
}
func (s *site) WorkspaceOfAccount(_ context.Context, _, owner string) (workspaces.Workspace, bool, error) {
	o, ok := s.orgs[owner]
	return o, ok, nil
}
func (s *site) AdminWorkspaces(context.Context, workspaces.Person, int64) ([]workspaces.Workspace, error) {
	return s.admin, nil
}
func (s *site) WorkspaceAccounts(context.Context, string) ([]workspaces.Account, error) {
	return make([]workspaces.Account, s.linked), nil
}
func (s *site) MakeWorkspace(_ context.Context, name, _ string, by workspaces.Person) (workspaces.Workspace, error) {
	if slices.Contains(s.taken, name) {
		return workspaces.Workspace{}, workspaces.ErrNameTaken
	}
	o := workspaces.Workspace{ID: "org-" + name, Name: name, MadeBy: by}
	s.made = append(s.made, o)
	return o, nil
}
func (s *site) LinkWorkspaceSource(_ context.Context, id string, a workspaces.Account, _ workspaces.Person) error {
	if s.link == nil {
		s.orgs[a.OwnerID] = workspaces.Workspace{ID: id}
	}
	return s.link
}
func (s *site) DeleteWorkspace(_ context.Context, id string, _ workspaces.Person) error {
	s.made = slices.DeleteFunc(s.made, func(o workspaces.Workspace) bool { return o.ID == id })
	return nil
}

func (s *site) HostHooksMissing(context.Context, string, []string) (map[string][]hostconnect.Missing, error) {
	return s.missing, nil
}
func (s *site) HostConnectionsActive(_ context.Context, ids []string, at time.Time) error {
	if !at.Equal(clock) {
		return errors.New("not the page's clock")
	}
	s.active = append(s.active, ids...)
	return nil
}
func (s *site) Added(_ context.Context, id string) { s.hooked = append(s.hooked, id) }
func (s *site) Remove(_ context.Context, _, token string, repos []hostconnect.Repo) int {
	for _, r := range repos {
		s.removed = append(s.removed, r.Path+" with "+token)
	}
	return s.left
}

// groupTokens gives the connected groups' own access.
type groupTokens struct{}

func (groupTokens) Token(_ context.Context, group, host string) (string, error) {
	return "group " + group + "'s on " + host, nil
}

const page = "/connect/host/forge.example"

func (s *site) do(method, path string, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	s.view, s.code = View{}, 0
	s.mux.ServeHTTP(w, r)
	return w
}

// read opens the page at path, which answers with its frame alone, and then
// the part it loads, as htmx does.
func (s *site) read(t *testing.T, path string) {
	t.Helper()
	s.do("GET", path, nil)
	if s.view.Reading == "" || s.view.Groups != nil || s.view.Picked != nil || s.code != http.StatusOK {
		t.Fatalf("%s: not the frame: %d %+v", path, s.code, s.view)
	}
	r := httptest.NewRequest("GET", s.view.Reading, nil)
	r.Header.Set("HX-Request", "true")
	s.view, s.code = View{}, 0
	s.mux.ServeHTTP(httptest.NewRecorder(), r)
	if !s.view.Part || s.code != http.StatusOK {
		t.Fatalf("%s: its part: %d %+v", path, s.code, s.view)
	}
}

// start picks a group's repositories and returns the state the host is sent.
func (s *site) start(t *testing.T, group string, repos ...string) string {
	t.Helper()
	w := s.do("POST", page, url.Values{"group": {group}, "repo": repos})
	to, _ := url.Parse(w.Header().Get("Location"))
	if w.Code != http.StatusSeeOther || to.Host != "example.com" || to.Query().Get("state") == "" {
		t.Fatalf("connect: %d %s %q", w.Code, to, s.view.Problem)
	}
	return to.Query().Get("state")
}

func (s *site) finish(query string) *httptest.ResponseRecorder {
	return s.do("GET", "/auth/host/forge.example/connected?"+query, nil)
}

func TestConnectAGroup(t *testing.T) {
	t.Parallel()
	s := newSite(t)

	s.read(t, page)
	var paths []string
	for _, g := range s.view.Groups {
		paths = append(paths, g.Path)
	}
	if !slices.Equal(paths, []string{"lone/team", "top", "top/sub"}) || s.view.Login != "ana" || s.view.Host != "Forge" {
		t.Fatalf("the list: %q, as %q on %q", paths, s.view.Login, s.view.Host)
	}
	// All of its repositories are ticked, and it says an organization is made.
	s.read(t, s.view.Groups[1].Pick)
	if p := s.view.Picked; p == nil || !slices.Equal(p.Repos, []Repo{{"101", "top/sub/app", true}, {"102", "top/web", true}}) || !p.MakesOrg || p.Top != "top" || p.Again {
		t.Fatalf("the group: %+v %q", p, s.view.Problem)
	}

	state := s.start(t, "11", "101", "102")
	if len(s.conns) != 0 || len(s.made) != 0 {
		t.Fatal("something was made before the host was asked")
	}
	w := s.finish("code=good&state=" + state)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != page+"?done=11" {
		t.Fatalf("back: %d %s %q", w.Code, w.Header().Get("Location"), s.view.Problem)
	}
	c := s.conns["11:forge.example"]
	if c.GroupPath != "top" || c.OwnerID != "11" || c.Account != 9 || c.Login != "ana" || len(c.Repos) != 2 || !c.Made.Equal(clock) {
		t.Errorf("saved %+v", c)
	}
	if want := hosttoken.Encode(oauthclient.Token{Access: "wide", Refresh: "r1"}); s.sealed[c.ID()] != want {
		t.Errorf("its tokens %q, want the ones just allowed", s.sealed[c.ID()])
	}
	// Never plain 77: that is somebody else on the main host.
	if want := (workspaces.Person{ID: "forge.example:77", Login: "ana"}); s.by != want || len(s.made) != 1 || s.made[0].MadeBy != want || s.made[0].Name != "top" {
		t.Errorf("by %+v, made %+v", s.by, s.made)
	}
	s.read(t, w.Header().Get("Location"))
	if s.view.Done != "top is connected, with 2 repositories. Next: open one below and add its first task." || s.view.Groups[1].Repos != 2 {
		t.Errorf("after: %q %+v", s.view.Done, s.view.Groups)
	}
	if want := []Link{{"top/sub/app", "/r/forge.example:top/sub:app/today"}, {"top/web", "/r/forge.example:top/web/today"}}; !slices.Equal(s.view.Groups[1].Open, want) || s.view.Groups[0].Open != nil {
		t.Errorf("links %+v, want %+v", s.view.Groups[1].Open, want)
	}
	if !slices.Equal(s.hooked, []string{"11:forge.example"}) || len(s.removed) != 0 {
		t.Errorf("webhooks added for %q, taken from %q", s.hooked, s.removed)
	}
	// Used once.
	if s.finish("code=good&state=" + state); s.code != http.StatusBadRequest {
		t.Errorf("a second return: %d", s.code)
	}

	// Its subgroup's repositories left out, then changed: what was picked is
	// ticked, and no second organization is made.
	s.finish("code=good&state=" + s.start(t, "11", "102"))
	if !slices.Equal(s.removed, []string{"top/sub/app with wide"}) {
		t.Errorf("webhooks taken from %q, want the one left out, with the access just given", s.removed)
	}
	s.removed, s.left = nil, 1
	s.read(t, page+"?group=11")
	if p := s.view.Picked; !p.Again || p.MakesOrg || p.Repos[0].On || !p.Repos[1].On || len(s.made) != 1 {
		t.Errorf("changing it: %+v, %d organizations", p, len(s.made))
	}
	s.do("POST", page+"/disconnect", url.Values{"group": {"11"}})
	if len(s.conns) != 0 || s.view.Done != "top is disconnected. Mergepace deleted its access to it. Its webhooks are still on Forge in 1 repository. They do nothing now; you can delete them there." ||
		!slices.Equal(s.removed, []string{"top/web with group 11's on forge.example"}) || len(s.view.Groups) != 3 {
		t.Errorf("disconnected: %d left, %q, webhooks taken from %q", len(s.conns), s.view.Done, s.removed)
	}
}

func TestConnectRefused(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		group  string
		repos  []string
		change func(s *site)
		code   int
		says   string
	}{
		"not their group":            {"99", []string{"1"}, nil, http.StatusForbidden, "You need to be Maintainer or Owner of that group on Forge"},
		"no repository":              {"11", nil, nil, http.StatusBadRequest, "Pick at least one repository of top."},
		"another group's repository": {"12", []string{"101", "102"}, nil, http.StatusConflict, "The repositories of top/sub changed on Forge."},
		"nobody added its top group, and not an Owner of it": {"22", []string{"201"}, nil, http.StatusForbidden,
			"Nobody has added lone to Mergepace yet, and only one of its Owners on Forge can."},
		"the host can't be read": {"11", []string{"101"}, func(s *site) { s.token = errors.New("down") }, http.StatusBadGateway, "Mergepace couldn't do that with Forge just now."},
		"no database":            {"11", []string{"101"}, func(s *site) { s.h.Store = func() Store { return nil } }, http.StatusServiceUnavailable, "Mergepace can't reach its database just now."},
	} {
		s := newSite(t)
		if c.change != nil {
			c.change(s)
		}
		w := s.do("POST", page, url.Values{"group": {c.group}, "repo": c.repos})
		if s.code != c.code || !strings.HasPrefix(s.view.Problem, c.says) || w.Header().Get("Location") != "" || len(s.picks) != 0 {
			t.Errorf("%s: %d %q; want %d %q", name, s.code, s.view.Problem, c.code, c.says)
		}
	}
	// Linked already, a Maintainer of a group in it may connect that group.
	s := newSite(t)
	s.orgs["21"] = workspaces.Workspace{ID: "o"}
	if s.finish("code=good&state=" + s.start(t, "22", "201")); len(s.conns) != 1 || len(s.made) != 0 {
		t.Errorf("a Maintainer's group: %d connected, %d organizations made: %q", len(s.conns), len(s.made), s.view.Problem)
	}
}

func TestReturnRefused(t *testing.T) {
	t.Parallel()
	expired := "That took longer than 10 minutes, or was started in another browser."
	for name, c := range map[string]struct {
		change func(s *site)
		query  string
		says   string
	}{
		"nothing started here":    {func(s *site) { s.pending = nil }, "code=good&state=STATE", expired},
		"another state":           {nil, "code=good&state=other", expired},
		"no state":                {nil, "code=good", expired},
		"a sign-in's":             {func(s *site) { s.pending = []byte(`{"h":"forge.example","s":"x","v":"y"}`) }, "code=good&state=x", expired},
		"too late":                {func(s *site) { clear(s.picks) }, "code=good&state=STATE", expired},
		"another account by now":  {func(s *site) { s.user.AccountID = 10 }, "code=good&state=STATE", expired},
		"cancelled":               {nil, "error=access_denied&error_description=OUTSIDE+TEXT&state=STATE", "It was cancelled on Forge, so nothing is connected."},
		"a wrong code":            {nil, "code=bad&state=STATE", "Forge didn't give Mergepace the access it needs"},
		"someone else allowed it": {func(s *site) { s.allowed.ID = "78" }, "code=good&state=STATE", "You're signed in here as ana, but someone else allowed it on Forge."},
		"no longer their group":   {func(s *site) { s.groups = nil }, "code=good&state=STATE", "You need to be Maintainer or Owner"},
		"no longer its Owner":     {func(s *site) { s.owns = nil }, "code=good&state=STATE", "Nobody has added top to Mergepace yet"},
		"a repository gone":       {func(s *site) { s.repos["11"] = s.repos["11"][:1] }, "code=good&state=STATE", "The repositories of top changed on Forge."},
		"a repository taken":      {func(s *site) { s.saving = hostconnect.ErrRepoTaken }, "code=good&state=STATE", "Another connected group already has one of these repositories."},
	} {
		s := newSite(t)
		state := s.start(t, "11", "101", "102")
		if c.change != nil {
			c.change(s)
		}
		w := s.finish(strings.Replace(c.query, "STATE", state, 1))
		if !strings.HasPrefix(s.view.Problem, c.says) || strings.Contains(s.view.Problem, "OUTSIDE") || w.Header().Get("Location") != "" || s.code < 400 {
			t.Errorf("%s: %d %q; want %q", name, s.code, s.view.Problem, c.says)
		}
		if len(s.conns) != 0 {
			t.Errorf("%s: connected", name)
		}
	}
}

// Someone who is already an Admin of one organization has the group linked
// to it, and no second one is made; with two it can't tell which, so it makes
// one as before.
func TestAnAdminHasTheGroupLinkedToTheirOrganization(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.admin = []workspaces.Workspace{{ID: "mine", Name: "Mine"}}
	// The page says so before anything is connected.
	s.read(t, page+"?group=11")
	if p := s.view.Picked; p == nil || p.Joins != "Mine" || p.MakesOrg {
		t.Errorf("before connecting, it says: %+v", p)
	}
	s.finish("code=good&state=" + s.start(t, "11", "101"))
	if got := s.orgs["11"].ID; got != "mine" || len(s.made) != 0 || len(s.conns) != 1 {
		t.Errorf("linked to %q, made %+v, %d connected: %q", got, s.made, len(s.conns), s.view.Problem)
	}
	s = newSite(t)
	s.admin = []workspaces.Workspace{{ID: "a"}, {ID: "b"}}
	s.read(t, page+"?group=11")
	if p := s.view.Picked; p == nil || p.Joins != "" || !p.MakesOrg {
		t.Errorf("with two, it says: %+v", p)
	}
	s.finish("code=good&state=" + s.start(t, "11", "101"))
	if len(s.made) != 1 || len(s.conns) != 1 {
		t.Errorf("with two: made %+v, %d connected", s.made, len(s.conns))
	}
}

func TestAFullOrganizationIsNotPromised(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.admin = []workspaces.Workspace{{ID: "mine", Name: "Mine"}}
	s.linked = workspaces.MaxAccounts - 1
	s.read(t, page+"?group=11")
	if p := s.view.Picked; p == nil || p.Joins != "Mine" || p.MakesOrg {
		t.Errorf("with room for one more, it says: %+v", p)
	}
	// Full: the page says a new one is made, and that is what happens.
	s = newSite(t)
	s.admin = []workspaces.Workspace{{ID: "mine", Name: "Mine"}}
	s.linked = workspaces.MaxAccounts
	s.read(t, page+"?group=11")
	if p := s.view.Picked; p == nil || p.Joins != "" || !p.MakesOrg {
		t.Errorf("when full, it says: %+v", p)
	}
	s.finish("code=good&state=" + s.start(t, "11", "101"))
	if len(s.made) != 1 || s.orgs["11"].ID != s.made[0].ID || len(s.conns) != 1 {
		t.Errorf("when full: made %+v, linked to %q, %d connected: %q", s.made, s.orgs["11"].ID, len(s.conns), s.view.Problem)
	}
}

func TestTheOrganizationMade(t *testing.T) {
	t.Parallel()
	// Its name is in use: another one that says which it is.
	s := newSite(t)
	s.taken = []string{"top"}
	s.finish("code=good&state=" + s.start(t, "11", "101"))
	if len(s.made) != 1 || s.made[0].Name != "top (Forge)" || len(s.conns) != 1 {
		t.Errorf("made %+v, %d connected: %q", s.made, len(s.conns), s.view.Problem)
	}
	// It couldn't be linked: no empty one is left.
	s = newSite(t)
	s.link = errors.New("down")
	s.finish("code=good&state=" + s.start(t, "11", "101"))
	if len(s.made) != 0 || len(s.conns) != 0 || s.view.Problem == "" {
		t.Errorf("after a failed link: %+v, %d connected, %q", s.made, len(s.conns), s.view.Problem)
	}
}

func TestSignInFirst(t *testing.T) {
	t.Parallel()
	want := "/login/host/forge.example?next=%2Fconnect%2Fhost%2Fforge.example"
	for name, change := range map[string]func(s *site){
		"signed out":             func(s *site) { s.user = nil },
		"signed in with another": func(s *site) { s.user.Session.SignIns[0].Provider = "other.example" },
	} {
		s := newSite(t)
		change(s)
		s.do("GET", page, nil)
		if s.view.SignIn != want || s.view.Groups != nil || s.view.Reading != "" || s.view.Host != "Forge" {
			t.Errorf("%s: %+v", name, s.view)
		}
	}
	// Ended on the host: the part says so.
	s := newSite(t)
	s.token = oauthclient.ErrSignInAgain
	s.read(t, page)
	if s.view.SignIn != want || s.view.Groups != nil {
		t.Errorf("their sign-in there is ended: %+v", s.view)
	}
}

// The page's first answer reads nothing from the host, whatever it is
// asked: a host that never answers still gets the frame, saying what it
// reads, and the part behind it gives up after its wait.
func TestPageAnswersBeforeTheHost(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	block := func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-stuck:
			return errors.New("closed")
		}
	}
	host := &s.h.Hosts[0]
	host.Identity = func(ctx context.Context, _ string) (oauthclient.Identity, error) {
		return oauthclient.Identity{}, block(ctx)
	}
	host.Groups = func(ctx context.Context, _ string) ([]Group, error) { return nil, block(ctx) }
	host.Owns = func(ctx context.Context, _, _ string) (bool, error) { return false, block(ctx) }
	host.Repos = func(ctx context.Context, _, _ string) ([]hostconnect.Repo, error) { return nil, block(ctx) }
	read := 0
	s.h.Tokens = tokensFunc(func(context.Context, string, string) (string, error) {
		read++
		return "mine", nil
	})
	for path, want := range map[string]struct{ part, says string }{
		page:                    {"/part", "Reading your groups on Forge…"},
		page + "?group=11":      {"/part?group=11", "Reading the group's repositories on Forge…"},
		page + "?done=11&x=OUT": {"/part?done=11", "Reading your groups on Forge…"},
	} {
		s.do("GET", path, nil)
		if s.code != http.StatusOK || s.view.Reading != page+want.part ||
			s.view.ReadingText != want.says || s.view.Groups != nil || s.view.Picked != nil {
			t.Errorf("%s: %d %+v", path, s.code, s.view)
		}
	}
	if read != 0 {
		t.Errorf("the frame read the person's sign-in %d times", read)
	}

	// The part, past its wait, on fake time: a host that never answers
	// holds the part only until its wait ends.
	synctest.Test(t, func(t *testing.T) {
		never := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
		host.Identity = func(ctx context.Context, _ string) (oauthclient.Identity, error) {
			return oauthclient.Identity{}, never(ctx)
		}
		host.Groups = func(ctx context.Context, _ string) ([]Group, error) { return nil, never(ctx) }
		s.h.Wait = 5 * time.Second
		// With script: a sentence, and a 200 for htmx to show.
		r := httptest.NewRequest("GET", "/connect/host/forge.example/part", nil)
		r.Header.Set("HX-Request", "true")
		s.mux.ServeHTTP(httptest.NewRecorder(), r)
		if s.code != http.StatusOK || !s.view.Part || s.view.Problem != "Forge is slow to answer just now. Reload the page to try again." {
			t.Errorf("the part past its wait: %d %+v", s.code, s.view)
		}
		// Without script, the part's address is the whole page, with its status.
		s.do("GET", "/connect/host/forge.example/part", nil)
		if s.code != http.StatusGatewayTimeout || s.view.Part {
			t.Errorf("the part without script: %d %+v", s.code, s.view)
		}
	})
}

type tokensFunc func(ctx context.Context, session, host string) (string, error)

func (f tokensFunc) Token(ctx context.Context, session, host string) (string, error) {
	return f(ctx, session, host)
}

func TestOffers(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	if title, href := s.h.Offers(s.user); title != "Forge" || href != page {
		t.Errorf("offers %q at %q", title, href)
	}
	if _, href := s.h.Offers(nil); href != "" {
		t.Errorf("signed out: %q", href)
	}
	s.h.Store = nil
	if _, href := s.h.Offers(s.user); href != "" {
		t.Errorf("with no database: %q", href)
	}
	if w := s.do("GET", page, nil); w.Code != http.StatusNotFound {
		t.Errorf("the page with no database: %d", w.Code)
	}
	if _, href := (*Handler)(nil).Offers(s.user); href != "" {
		t.Errorf("with no hosts: %q", href)
	}
}

// The list says how the webhooks are: a few that couldn't be added by name,
// and nothing about them for a group whose access is lost.
func TestRowsSayHowWebhooksAre(t *testing.T) {
	t.Parallel()
	s := newSite(t)
	s.finish("code=good&state=" + s.start(t, "11", "101", "102"))
	var list []hostconnect.Missing
	for range maxProblems + 2 {
		list = append(list, hostconnect.Missing{Path: "top/x", Why: "The host said no."})
	}
	s.missing = map[string][]hostconnect.Missing{"11": append(list, hostconnect.Missing{Path: "top/y"})}
	s.active = nil
	s.read(t, page)
	// Looking at the list wakes the groups it shows, so a quiet one's
	// webhooks are looked at again.
	if !slices.Equal(s.active, []string{"11:forge.example"}) {
		t.Errorf("the visit woke %q", s.active)
	}
	if r := s.view.Groups[1]; r.Waiting != 1 || len(r.Problems) != maxProblems || r.More != 2 {
		t.Errorf("%d waiting, %d named, %d more", r.Waiting, len(r.Problems), r.More)
	}
	c := s.conns["11:forge.example"]
	c.Ended = clock
	s.conns[c.ID()] = c
	s.read(t, page)
	if r := s.view.Groups[1]; r.Waiting != 0 || r.Problems != nil {
		t.Errorf("ended: %+v", r)
	}
}
