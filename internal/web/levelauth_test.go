package web

import (
	"context"
	"errors"
	htmltemplate "html/template"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// ownerAdminSite is a Server whose code host answers acme's (account ID
// 50) memberships with answer[login], counting the reads, on a fake clock.
func ownerAdminSite(t *testing.T) (app *Server, answer func(login, body string, status int), asked *atomic.Int32, clock *atomic.Int64) {
	t.Helper()
	var mu sync.Mutex
	answers := map[string]struct {
		body   string
		status int
	}{}
	asked = &atomic.Int32{}
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const prefix = "/orgs/acme/memberships/"
		if r.URL.Path == "/repos/acme/app/installation" {
			// The App's installation (answer("@installation", …)).
			mu.Lock()
			a, ok := answers["@installation"]
			mu.Unlock()
			if !ok {
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(a.status)
			io.WriteString(w, a.body)
			return
		}
		if len(r.URL.Path) <= len(prefix) || r.URL.Path[:len(prefix)] != prefix {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		asked.Add(1)
		mu.Lock()
		a, ok := answers[r.URL.Path[len(prefix):]]
		mu.Unlock()
		if !ok {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(a.status)
		io.WriteString(w, a.body)
	}))
	t.Cleanup(gh.Close)
	clock = &atomic.Int64{}
	clock.Store(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC).UnixNano())
	app = &Server{
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:    func() time.Time { return time.Unix(0, clock.Load()).UTC() },
		GitHub: &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)},
		// Its installation can't be read: the "can't tell" link is "".
		App: ghapp.New(1, testAppKey(t), "http://127.0.0.1:1"),
	}
	answer = func(login, body string, status int) {
		mu.Lock()
		defer mu.Unlock()
		answers[login] = struct {
			body   string
			status int
		}{body, status}
	}
	return app, answer, asked, clock
}

const (
	acmeAdmin  = `{"state":"active","role":"admin","user":{"login":"octo","id":1},"organization":{"login":"acme","id":50}}`
	acmeMember = `{"state":"active","role":"member","user":{"login":"octo","id":1},"organization":{"login":"acme","id":50}}`
)

// levelSite is ownerAdminSite with sign-in with GitHub on, octo (account
// ID 1, who can open acme/app) signed in: signedIn carries the browser's
// session cookie.
func levelSite(t *testing.T) (app *Server, answer func(login, body string, status int), signedIn func(*http.Request) *http.Request) {
	t.Helper()
	site, _, signin := signinApp(t)
	browser, _ := signIn(t, site, "good")
	u, _ := url.Parse(site.URL)
	cookies := browser.Jar.Cookies(u)
	if len(cookies) == 0 {
		t.Fatal("no session cookie after signing in")
	}
	app, answer, _, _ = ownerAdminSite(t)
	app.Auth = signin.Auth
	signedIn = func(r *http.Request) *http.Request {
		for _, c := range cookies {
			r.AddCookie(c)
		}
		return r
	}
	return app, answer, signedIn
}

// orgsFake is workspaces for the levels' fakes
// (workspaces.Store): org, with the code accounts linked to it.
type orgsFake struct {
	omu      sync.Mutex
	org      workspaces.Workspace
	accounts []workspaces.Account
}

// orgsLevels is apiLevels with organizations.
type orgsLevels struct {
	*apiLevels
	*orgsFake
}

var errNotInFake = errors.New("not in this fake")

func (o *orgsFake) link(a workspaces.Account) {
	o.omu.Lock()
	defer o.omu.Unlock()
	o.accounts = append(o.accounts, a)
}

func (o *orgsFake) unlinkAll() {
	o.omu.Lock()
	defer o.omu.Unlock()
	o.accounts = nil
}

func (o *orgsFake) WorkspaceOfAccount(_ context.Context, host, ownerID string) (workspaces.Workspace, bool, error) {
	o.omu.Lock()
	defer o.omu.Unlock()
	for _, a := range o.accounts {
		if a.Host == host && a.OwnerID == ownerID {
			return o.org, true, nil
		}
	}
	return workspaces.Workspace{}, false, nil
}

func (o *orgsFake) WorkspaceAccounts(_ context.Context, id string) ([]workspaces.Account, error) {
	o.omu.Lock()
	defer o.omu.Unlock()
	if id != o.org.ID {
		return nil, workspaces.ErrNotFound
	}
	return append([]workspaces.Account(nil), o.accounts...), nil
}

func (o *orgsFake) MakeWorkspace(context.Context, string, string, workspaces.Person) (workspaces.Workspace, error) {
	return workspaces.Workspace{}, errNotInFake
}
func (o *orgsFake) RenameWorkspace(context.Context, string, string, string, workspaces.Person, time.Time) (workspaces.Workspace, error) {
	return workspaces.Workspace{}, errNotInFake
}
func (o *orgsFake) LinkWorkspaceSource(context.Context, string, workspaces.Account, workspaces.Person) error {
	return errNotInFake
}
func (o *orgsFake) UnlinkWorkspaceSource(context.Context, string, workspaces.Account, workspaces.Person) error {
	return errNotInFake
}
func (o *orgsFake) DeleteWorkspace(context.Context, string, workspaces.Person) error {
	return errNotInFake
}
func (o *orgsFake) WorkspaceByID(context.Context, string) (workspaces.Workspace, error) {
	return o.org, nil
}
func (o *orgsFake) WorkspaceBySlug(_ context.Context, slug string, _ time.Time) (workspaces.Workspace, bool, error) {
	if !strings.EqualFold(slug, o.org.Slug) {
		return workspaces.Workspace{}, false, workspaces.ErrNotFound
	}
	return o.org, false, nil
}

// fabrikamOrgs is organization FABRIKAM (made by the account ID maker; "" for
// none) with acme (github.com, 50) linked to it.
func fabrikamOrgs(maker string) *orgsFake {
	o := &orgsFake{org: workspaces.Workspace{ID: "0192f0a0-0000-7000-8000-0000000000a1", Name: "FABRIKAM", Slug: "fabrikam", MadeBy: workspaces.Person{ID: maker}}}
	o.link(workspaces.Account{Host: "github.com", OwnerID: "50", Login: "acme"})
	return o
}

// orgsLevelsSite is ownerLevelsSite with acme (github.com, 50) linked to
// organization FABRIKAM, made by maker (an account ID; "" for none).
func orgsLevelsSite(t *testing.T, maker string) (h http.Handler, ol *orgsLevels, answer func(login, body string, status int), signedIn func(*http.Request) *http.Request) {
	t.Helper()
	app, h, fl, answer, signedIn := ownerLevelsApp(t)
	ol = &orgsLevels{apiLevels: fl, orgsFake: fabrikamOrgs(maker)}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return ol })
	return h, ol, answer, signedIn
}

// ---- A session signed in only with a company (#5376) ----

// companyBackend is the sessions' database for tests: it keeps what is
// saved and gives every identity its own account, from 42 up.
type companyBackend struct {
	auth.Backend
	mu       sync.Mutex
	saved    map[string]auth.SavedSession
	accounts map[string]int64
}

func (b *companyBackend) SaveSignIn(_ context.Context, s auth.SavedSession, _ int) (int64, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.saved == nil {
		b.saved, b.accounts = map[string]auth.SavedSession{}, map[string]int64{}
	}
	key := s.Identity.Provider + "|" + s.Identity.Subject
	if b.accounts[key] == 0 {
		b.accounts[key] = int64(42 + len(b.accounts))
	}
	s.User.AccountID = b.accounts[key]
	b.saved[s.ID] = s
	return b.accounts[key], nil
}

func (b *companyBackend) LoadSignIn(_ context.Context, id string, _ time.Time) (auth.SavedSession, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s, ok := b.saved[id]
	return s, ok, nil
}

func (b *companyBackend) TouchSignIn(context.Context, string, time.Time) error { return nil }
func (b *companyBackend) DeleteSignIn(context.Context, string) error           { return nil }

// companyPeople is the grants' store: grants by level, and no invites.
type companyPeople struct {
	PeopleStore
	grants []store.Grant
}

func (p companyPeople) AccountGrants(_ context.Context, account int64, _ []levels.Ref) ([]store.Grant, error) {
	var out []store.Grant
	for _, g := range p.grants {
		if g.GranteeKind == store.GranteeAccount && g.Grantee == strconv.FormatInt(account, 10) {
			out = append(out, g)
		}
	}
	return out, nil
}

func (p companyPeople) LevelGrants(_ context.Context, level levels.Kind, id string) ([]store.Grant, error) {
	var out []store.Grant
	for _, g := range p.grants {
		if g.Level == level && g.LevelID == id {
			out = append(out, g)
		}
	}
	return out, nil
}

func (p companyPeople) AccountNames(context.Context, []int64) (map[int64]string, error) {
	return map[int64]string{}, nil
}
func (p companyPeople) OpenInvites(context.Context, levels.Kind, string, time.Time) ([]store.Invite, error) {
	return nil, nil
}
func (p companyPeople) OwnedBy(context.Context, store.Account, bool) (store.Owned, error) {
	return store.Owned{}, nil
}
func (p companyPeople) ProjectRepos(context.Context, string) ([]store.Repository, error) {
	return nil, nil
}

// companyLevels is the levels' store of companyLevelsSite: project Mobile
// app holding acme/app (for the project's pages), in organization FABRIKAM.
type companyLevels struct {
	*projectPageLevels
	*orgsFake
}

// companyLevelsSite is a server whose organization FABRIKAM (acme linked to
// it, with its own sign-in, provider p-fabrikam) gives account 42's grants
// as given; the browser it returns is signed in only with its company
// (through FABRIKAM's provider, or through another organization's when
// other is set), with no GitHub sign-in at all.
func companyLevelsSite(t *testing.T, grants []store.Grant, other bool) (*httptest.Server, *http.Client) {
	t.Helper()
	app := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now}
	_, fl := levelsAPIServer(t, app)
	pl := &projectPageLevels{pageLevels: &pageLevels{apiLevels: fl, ownerID: "50"}}
	pl.setRepos("acme/app")
	ol := &companyLevels{projectPageLevels: pl, orgsFake: fabrikamOrgs("")}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return ol })
	app.People = companyPeople{grants: grants}
	// The pages (#5583), as newLevelPageSite sets them.
	app.pages = map[string]*htmltemplate.Template{}
	app.funcs = app.templateFuncs()
	site := httptest.NewUnstartedServer(nil)
	a, err := auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: "http://" + site.Listener.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	sealer, _ := secret.NewSealer(testKey)
	a.UseDatabase(func() auth.Backend { return &companyBackend{} }, sealer)
	app.Auth = a
	orgID := ol.org.ID
	if other {
		orgID = "0192f0a0-0000-7000-8000-0000000000b2"
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /test/company-sign-in", func(w http.ResponseWriter, r *http.Request) {
		err := a.SignInAccount(w, r, auth.AccountSignIn{
			Identity: auth.Identity{Provider: "p-fabrikam", Issuer: "t1", Subject: "oid-ana", Display: "Ana"},
			SignIn:   access.SignIn{Provider: "p-fabrikam", Org: access.Org(orgID, "FABRIKAM"), Tenant: "t1", At: time.Now()},
			Started:  time.Now(),
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
	mux.Handle("/", app.Handler())
	site.Config.Handler = mux
	site.Start()
	t.Cleanup(site.Close)
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Get(site.URL + "/test/company-sign-in")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("company sign-in: %d", resp.StatusCode)
	}
	return site, c
}

func getStatus(t *testing.T, c *http.Client, url string) (int, string) {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}
