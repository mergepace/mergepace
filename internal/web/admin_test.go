package web

import (
	"errors"
	"fmt"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
)

// adminSite is a server with sign-in with GitHub (octo, account 1) and the
// GitHub App mergepace-x, whose owner GitHub names as ownerJSON ("" for
// GitHub not answering). asked counts the reads of the owner.
func adminSite(t *testing.T, ownerJSON string) (site *httptest.Server, app *Server, c *http.Client, asked *atomic.Int32) {
	t.Helper()
	asked = new(atomic.Int32)
	oauth := fakeOAuth(t)
	t.Cleanup(oauth.Close)
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/apps/mergepace-x" {
			asked.Add(1)
			if ownerJSON == "" || r.Header.Get("Authorization") != "Bearer ghu_user" {
				http.Error(w, "no", http.StatusNotFound)
				return
			}
			fmt.Fprintf(w, `{"slug":"mergepace-x","owner":%s}`, ownerJSON)
			return
		}
		oauth.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(gh.Close)
	host := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			io.WriteString(w, `{"slug":"mergepace-x"}`)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(host.Close)
	app, err := New(&github.Client{BaseURL: host.URL, HTTP: githubtest.HTTP(host)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	key := testAppKey(t)
	app.rulesFlights.keep = -1 // tests here change who runs the server between loads (#4200)
	app.App = ghapp.New(1, key, host.URL)
	app.App.HTTP = githubtest.HTTP(host)
	site = httptest.NewUnstartedServer(nil)
	a, err := auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: "http://" + site.Listener.Addr().String(),
		GitHubURL: gh.URL, APIURL: gh.URL, HTTP: gh.Client()})
	if err != nil {
		t.Fatal(err)
	}
	app.Auth = a
	mountApp(t, site, app)
	site.Start()
	t.Cleanup(site.Close)
	c, _ = signIn(t, site, "good")
	return site, app, c, asked
}

// asSignedIn is a request carrying c's session on site.
func asSignedIn(t *testing.T, site *httptest.Server, c *http.Client) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, site.URL+"/", nil)
	for _, k := range c.Jar.Cookies(r.URL) {
		r.AddCookie(k)
	}
	return r
}

func TestServerAdmin(t *testing.T) {
	t.Parallel()

	const person = `{"login":"octo","id":1,"type":"User"}`
	for _, tc := range []struct {
		name   string
		owner  string
		admins []string
		hosted bool
		want   bool
	}{
		{"the App's owner, a person", person, nil, false, true},
		{"the App's owner, renamed (same account)", `{"login":"octo-old","id":1,"type":"User"}`, nil, false, true},
		{"someone else owns the App", `{"login":"other","id":2,"type":"User"}`, nil, false, false},
		{"an organization owns the App", `{"login":"octo","id":1,"type":"Organization"}`, nil, false, false},
		{"nothing known", "", nil, false, false},
		{"in MERGEPACE_SERVER_ADMINS", "", []string{"someone", "OCTO"}, false, true},
		{"not in MERGEPACE_SERVER_ADMINS, though the App's owner", person, []string{"someone"}, false, false},
		// #1907: on the hosted server, only the logins listed; never the
		// App's owner; nobody when the list isn't set.
		{"hosted, listed", "", []string{"someone", "OCTO"}, true, true},
		{"hosted, not listed, though the App's owner", person, []string{"someone"}, true, false},
		{"hosted, no list, though the App's owner", person, nil, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site, app, c, _ := adminSite(t, tc.owner)
			app.ServerAdmins, app.Hosted = tc.admins, tc.hosted
			if got := app.serverAdmin(asSignedIn(t, site, c)); got != tc.want {
				t.Errorf("serverAdmin = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestServerAdminNotSignedIn(t *testing.T) {
	t.Parallel()

	site, app, _, asked := adminSite(t, `{"login":"octo","id":1,"type":"User"}`)
	if app.serverAdmin(httptest.NewRequest(http.MethodGet, site.URL+"/", nil)) {
		t.Error("someone not signed in counts as server admin")
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("asked GitHub for the App's owner %d times, want 0", n)
	}
}

// The App's owner is read once and kept.
func TestServerAdminOwnerKept(t *testing.T) {
	t.Parallel()

	site, app, c, asked := adminSite(t, `{"login":"octo","id":1,"type":"User"}`)
	for range 3 {
		if !app.serverAdmin(asSignedIn(t, site, c)) {
			t.Fatal("the App's owner isn't server admin")
		}
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("asked GitHub for the App's owner %d times, want 1", n)
	}
}

// Without sign-in with GitHub, whoever reaches the pages runs the server,
// except on the hosted server.
func TestServerAdminWithoutSignIn(t *testing.T) {
	t.Parallel()

	s := &Server{}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if !s.serverAdmin(r) {
		t.Error("without sign-in, not server admin")
	}
	s.Hosted = true
	if s.serverAdmin(r) {
		t.Error("hosted server: server admin")
	}
}

func TestParseServerAdmins(t *testing.T) {
	t.Parallel()

	got := ParseServerAdmins(" octo, @hub ,,")
	if len(got) != 2 || got[0] != "octo" || got[1] != "hub" {
		t.Errorf("got %q", got)
	}
	if got := ParseServerAdmins(""); got != nil {
		t.Errorf("empty: got %q", got)
	}
}

// Pages name server settings only to whoever runs the server.
func TestServerSettingsOnlyForServerAdmin(t *testing.T) {
	t.Parallel()

	const setting = "DATABASE_URL"
	t.Run("admin sees", func(t *testing.T) {
		site, _, c, _ := adminSite(t, `{"login":"octo","id":1,"type":"User"}`)
		_, body := get(t, c, site.URL+"/notifications")
		has(t, body, setting)
	})
	t.Run("someone else doesn't", func(t *testing.T) {
		site, _, c, _ := adminSite(t, `{"login":"other","id":2,"type":"User"}`)
		_, body := get(t, c, site.URL+"/notifications")
		has(t, body, "Ask whoever runs this server to turn them on.")
		lacks(t, body, setting)
	})
	t.Run("hosted hides from those not listed", func(t *testing.T) {
		site, app, c, _ := adminSite(t, `{"login":"octo","id":1,"type":"User"}`)
		app.Hosted, app.ServerAdmins = true, []string{"someone"}
		_, body := get(t, c, site.URL+"/notifications")
		lacks(t, body, setting)
	})
	t.Run("hosted shows the listed", func(t *testing.T) {
		site, app, c, _ := adminSite(t, "")
		app.Hosted, app.ServerAdmins = true, []string{"octo"}
		_, body := get(t, c, site.URL+"/notifications")
		has(t, body, setting)
	})
	t.Run("nothing known hides", func(t *testing.T) {
		site, _, c, _ := adminSite(t, "")
		_, body := get(t, c, site.URL+"/notifications")
		lacks(t, body, setting)
	})
}

// The worker sign-in page, with no access keys on this server.
func TestKeysOffNamesSettingOnlyForServerAdmin(t *testing.T) {
	t.Parallel()

	site, app, c, _ := adminSite(t, `{"login":"other","id":2,"type":"User"}`)
	app.Tokens = nil
	_, body := get(t, c, site.URL+"/cli/setup")
	has(t, body, "Ask whoever runs it to turn them on.")
	lacks(t, body, "MERGEPACE_TOKEN_KEY")
	app.ServerAdmins = []string{"octo"}
	_, body = get(t, c, site.URL+"/cli/setup")
	has(t, body, "MERGEPACE_TOKEN_KEY")
}

// Setup's cards: the App owner's pages and the database setting show only
// to the server admin.
func TestSetupCardsForServerAdmin(t *testing.T) {
	t.Parallel()

	events := setupcheck.Row{Key: setupcheck.KeyEvents, State: setupcheck.Problem, Problem: "github_cant_reach"}
	db := setupcheck.Row{Key: setupcheck.KeyRestart, State: setupcheck.Problem, Problem: "no_database", Detail: "No database."}
	for _, admin := range []bool{false, true} {
		d := setupRows("https://github.com", "acme/app", "", []setupcheck.Row{events, db}, setupCan{Admin: admin}, nil)
		var links, words string
		for _, r := range d.Todo {
			words += r.Detail
			for _, l := range r.Links {
				links += l.Href
			}
		}
		if got := strings.Contains(links, "github.com/settings/apps"); got != admin {
			t.Errorf("admin %v: App owner's link shown %v", admin, got)
		}
		if got := strings.Contains(words, "DATABASE_URL"); got != admin {
			t.Errorf("admin %v: DATABASE_URL shown %v", admin, got)
		}
	}
}

// A repository the GITHUB_TOKEN can't read (sign-in on, no GitHub App):
// only whoever runs the server reads the setting's name.
func TestUnreadableRepoNamesTokenOnlyForServerAdmin(t *testing.T) {
	t.Parallel()

	site, app, c, _ := adminSite(t, "")
	app.App = nil
	store, _ := lease.Open("")
	app.Router = &route.Router{Src: app.GitHub, Leases: store, Config: config.Default(), Now: time.Now}
	code, body := get(t, c, site.URL+"/r/acme/app/live")
	if code != 286 {
		t.Fatalf("got %d, want 286: %s", code, body)
	}
	has(t, body, "ask whoever runs this server to give it access to acme/app.")
	lacks(t, body, "GITHUB_TOKEN")
	app.ServerAdmins = []string{"octo"}
	_, body = get(t, c, site.URL+"/r/acme/app/live")
	has(t, body, "GITHUB_TOKEN")
}

// Each page that names a server setting, an API path or a tool name shows
// it only to whoever runs the server; everyone else reads whom to ask.
func TestPagesNameSettingsOnlyForServerAdmin(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		path    string
		setup   func(t *testing.T, app *Server)
		admin   []string // only the admin reads these
		someone []string // everyone else reads these
	}{
		{
			name: "Settings, starts paused",
			path: "/r/acme/app/rules",
			setup: func(t *testing.T, app *Server) {
				app.Settings = &settings.Store{Base: config.Default()}
				if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.StartsPaused = true }); err != nil {
					t.Fatal(err)
				}
			},
			admin:   []string{"next_task"},
			someone: []string{`id="starts-paused"`, "Mergepace starts no agent here until starts are resumed. Agents that ask for work on their own still get tasks."},
		},
		{
			name:    "Agents, task routing off",
			path:    "/r/acme/app/agents?open=addagent",
			admin:   []string{"MERGEPACE_TOKEN_KEY"},
			someone: []string{"Task routing is off on this server.", "Ask whoever runs this server to turn on handing out tasks."},
		},
		{
			name: "Agents, the server-wide access key",
			path: "/r/acme/app/agents?open=addagent",
			setup: func(t *testing.T, app *Server) {
				host := fakeHost(t)
				t.Cleanup(host.Close)
				app.GitHub = &github.Client{BaseURL: host.URL, HTTP: githubtest.HTTP(host)}
				store, _ := lease.Open("")
				app.Router = &route.Router{Src: app.GitHub, Leases: store, Config: config.Default(), Now: time.Now}
				app.APIToken = "tok"
			},
			admin:   []string{"MERGEPACE_TOKEN_KEY"},
			someone: []string{"ask whoever runs this server to turn on access keys for each repository and sign-in with GitHub."},
		},
		{
			name:    "Repository, task routing off",
			path:    "/r/acme/app/today",
			admin:   []string{"MERGEPACE_TOKEN_KEY"},
			someone: []string{"Task routing is off on this server.", "Ask whoever runs this server to turn on handing out tasks, to see agents working here."},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			site, app, c, _ := adminSite(t, `{"login":"other","id":2,"type":"User"}`)
			app.App = nil // the fake host can't say the App is installed; who runs the server is listed below
			if tc.setup != nil {
				tc.setup(t, app)
			}
			code, body := get(t, c, site.URL+tc.path)
			if code != http.StatusOK {
				t.Fatalf("got %d, want 200: %s", code, body)
			}
			has(t, body, tc.someone...)
			lacks(t, body, tc.admin...)
			app.ServerAdmins = []string{"octo"}
			_, body = get(t, c, site.URL+tc.path)
			has(t, body, tc.admin...)
			// Only the "turn it on" sentences: the Overview's failed-job notice
			// also says "ask whoever runs this server" and reads a record
			// shared by every test in the package, so another test's failed
			// job must not turn this one red.
			lacks(t, body, "Ask whoever runs this server to turn on", "ask whoever runs this server to turn on")
		})
	}
}

// Home with no GitHub App and no repositories yet: the line on what to type
// names the GITHUB_TOKEN only to whoever runs the server. (Signed in, the
// fake GitHub always lists a repository, so this runs without sign-in, where
// the hosted server decides.)
func TestHomeNamesTokenOnlyForServerAdmin(t *testing.T) {
	t.Parallel()

	host := fakeHost(t)
	t.Cleanup(host.Close)
	app, err := New(&github.Client{BaseURL: host.URL, HTTP: githubtest.HTTP(host)}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	site := serveApp(t, app)
	app.Hosted = true
	_, body := get(t, site.Client(), site.URL+"/")
	has(t, body, "Type a repository this server can read.")
	lacks(t, body, "GITHUB_TOKEN")
	app.Hosted = false
	_, body = get(t, site.Client(), site.URL+"/")
	has(t, body, "Type a repository your GITHUB_TOKEN can read.")
}

// #2260: a removal started without its code host offers Remove in its own
// line, as the organization may be on another page of the list.
func TestAdminPageNoHostRemoveInHint(t *testing.T) {
	t.Parallel()
	now := time.Now()
	deletes := &fakeOrgDeletes{rows: map[string]store.OrgDelete{
		"nohost": {Org: "nohost", Reason: store.OrgDeleteAsked, Asked: now, Due: now.Add(time.Hour), Started: now, Done: 3, Total: 9},
	}}
	// nohost isn't on this page of the list.
	app, site := adminApp(t, &fakeOrgList{Orgs: []store.OrgRow{{Org: "acme", Repos: 1}}}, deletes)
	_, body := get(t, noFollow(), site.URL+"/admin/workspaces?removed=nohost")
	app.orgDeleter().wg.Wait()
	inOrder(t, body, "without knowing its GitHub server", `<a href="/admin/workspace/nohost">nohost</a> and press Remove again`, `<a href="/admin/workspace/acme">acme</a></th>`)
}

// #2260: on a server that doesn't know its code host, Remove's
// confirmation says projects and settings stay, rather than listing them
// as going; with the code host it lists them.
func TestAdminPageRemoveConfirmWithoutHost(t *testing.T) {
	t.Parallel()
	list := &fakeOrgList{Orgs: []store.OrgRow{{Org: "acme", Repos: 1}}}
	app, site, c := removeWorkspaceSite(t, list, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	_, body := get(t, c, site.URL+"/admin/workspace/acme")
	app.orgDeleter().wg.Wait()
	if !strings.Contains(body, "<li>Settings of its repositories</li>") || strings.Contains(body, "settings stay") {
		t.Errorf("with the code host:\n%s", body)
	}

	app, site, c = removeWorkspaceSite(t, list, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	app.GitHub = nil
	_, body = get(t, c, site.URL+"/admin/workspace/acme")
	app.orgDeleter().wg.Wait()
	if !strings.Contains(body, "Its projects and its repositories' settings stay: this server isn't connected to GitHub") ||
		strings.Contains(body, "<li>Settings of its repositories</li>") || !strings.Contains(body, "Remove acme?") {
		t.Errorf("without the code host:\n%s", body)
	}

	// A deletion saved before with its code host (an uninstall, an earlier
	// Remove, a finished one) keeps that host when Remove is pressed again
	// (store.AskOrgDelete): projects and settings go, and the confirmation
	// says so, even on a server not connected to its code host.
	finished := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for name, d := range map[string]store.OrgDelete{
		"finished": {Org: "acme", Host: "github.com", Reason: store.OrgDeleteAsked, Asked: finished, Due: finished, Finished: finished},
		"uninstalled, waiting": {Org: "acme", Host: "github.com", Reason: store.OrgDeleteUninstalled, Asked: finished,
			Due: time.Now().Add(30 * 24 * time.Hour)},
	} {
		app, site, c = removeWorkspaceSite(t, list, &fakeOrgDeletes{rows: map[string]store.OrgDelete{"acme": d}})
		app.GitHub = nil
		_, body = get(t, c, site.URL+"/admin/workspace/acme")
		app.orgDeleter().wg.Wait()
		if !strings.Contains(body, "<li>Settings of its repositories</li>") || strings.Contains(body, "settings stay") || !strings.Contains(body, "Remove acme?") {
			t.Errorf("without the code host, %s with its host saved:\n%s", name, body)
		}
	}
	// One saved without a host: they stay, as without any.
	app, site, c = removeWorkspaceSite(t, list, &fakeOrgDeletes{rows: map[string]store.OrgDelete{"acme": {Org: "acme", Reason: store.OrgDeleteAsked,
		Asked: finished, Due: finished, Finished: finished}}})
	app.GitHub = nil
	_, body = get(t, c, site.URL+"/admin/workspace/acme")
	app.orgDeleter().wg.Wait()
	if !strings.Contains(body, "settings stay: this server isn't connected to GitHub") || strings.Contains(body, "<li>Settings of its repositories</li>") {
		t.Errorf("without the code host, saved without one:\n%s", body)
	}
	// Saved deletions that can't be read: never "they stay".
	app, site, c = removeWorkspaceSite(t, list, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, readErr: errors.New("db down")})
	app.GitHub = nil
	_, body = get(t, c, site.URL+"/admin/workspace/acme")
	app.orgDeleter().wg.Wait()
	if strings.Contains(body, "settings stay") || !strings.Contains(body, "<li>Settings of its repositories</li>") {
		t.Errorf("without the code host, deletions unread:\n%s", body)
	}
}
