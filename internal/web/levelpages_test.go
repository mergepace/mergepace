package web

import (
	"context"
	"html"
	htmltemplate "html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/workspaces"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// pageLevels is apiLevels with Recent changes read from its history, and
// the organization's owner ID as the page's test sets it ("50": acme; "1":
// octo's own account).
type pageLevels struct {
	*apiLevels
	ownerID string
}

func (p *pageLevels) ReadOrgChain(ctx context.Context, host, ownerID, login string) (store.StoredChain, error) {
	if ownerID != p.ownerID {
		return store.StoredChain{}, store.ErrProjectNotFound
	}
	return p.apiLevels.ReadOrgChain(ctx, host, "50", login)
}

// RecentChanges is store.DB.RecentChanges on the fake: every change at
// ref, newest first (by version, across settings in the order saved).
func (p *pageLevels) RecentChanges(_ context.Context, ref levels.Ref, limit int) ([]store.RecentChange, error) {
	f := p.apiLevels
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.RecentChange
	for i := len(f.saves) - 1; i >= 0 && len(out) < limit; i-- {
		sv := f.saves[i]
		if sv.level != ref {
			continue
		}
		for _, c := range sv.changes {
			hk := string(ref.Kind) + "|" + ref.ID + "|" + string(c.Setting)
			hist := f.history[hk]
			// The entry this save made: its position counted from the
			// oldest.
			n := 0
			for _, s2 := range f.saves[:i+1] {
				if s2.level == ref {
					for _, c2 := range s2.changes {
						if c2.Setting == c.Setting {
							n++
						}
					}
				}
			}
			idx := len(hist) - n
			if idx < 0 || idx >= len(hist) {
				continue
			}
			h := hist[idx]
			after := f.level(ref).Level.Settings[c.Setting].Value
			if idx > 0 {
				after = hist[idx-1].ValueBefore
			}
			out = append(out, store.RecentChange{Setting: c.Setting, Version: h.Version, By: h.By, At: apiChangedAt, Before: h.ValueBefore, After: after})
		}
	}
	return out, nil
}

// levelPageSite is a server with sign-in, octo (account ID 1) signed in and
// seeing acme/app, the organization's page and the settings API on it, and
// settings at levels on. role sets what the code host answers about
// octo's role in acme.
type levelPageSite struct {
	t        *testing.T
	app      *Server
	h        http.Handler
	fl       *pageLevels
	role     func(body string, status int)
	signedIn func(*http.Request) *http.Request
	// perm sets octo's permission on acme/app ("admin" until set).
	perm func(p string)
	// gh sets the code host's answer at path (200 with body).
	gh func(path, body string)
}

func newLevelPageSite(t *testing.T) *levelPageSite {
	t.Helper()
	app, _, signedIn := levelSite(t)
	var mu sync.Mutex
	role := struct {
		body   string
		status int
		perm   string
		paths  map[string]string
	}{acmeAdmin, http.StatusOK, "admin", map[string]string{}}
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/orgs/acme/memberships/octo":
			mu.Lock()
			body, status := role.body, role.status
			mu.Unlock()
			w.WriteHeader(status)
			io.WriteString(w, body)
		case "/repos/acme/app/installation":
			io.WriteString(w, `{"id":7,"account":{"login":"acme","id":50}}`)
		case "/repos/acme/app/collaborators/octo/permission":
			mu.Lock()
			perm := role.perm
			mu.Unlock()
			io.WriteString(w, `{"permission":"`+perm+`","user":{"login":"octo","id":1}}`)
		case "/app/installations":
			io.WriteString(w, `[{"id":5}]`)
		case "/app/installations/5/access_tokens", "/app/installations/7/access_tokens":
			io.WriteString(w, `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`)
		case "/installation/repositories":
			io.WriteString(w, `{"repositories":[{"full_name":"acme/app"}]}`)
		default:
			mu.Lock()
			body, ok := role.paths[r.URL.Path]
			mu.Unlock()
			if ok {
				io.WriteString(w, body)
				return
			}
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app.App = ghapp.New(1, testAppKey(t), gh.URL)
	app.App.HTTP = githubtest.HTTP(gh)
	app.Config = config.Default()
	if app.Router == nil {
		app.Router = &route.Router{}
	}
	// The server's rules for agents, as its file gives them (the starter
	// rules).
	app.Router.Config.AgentRules = app.Config.AgentRules
	app.pages = map[string]*htmltemplate.Template{}
	app.funcs = app.templateFuncs()
	fl := &pageLevels{apiLevels: newAPILevels(), ownerID: "50"}
	app.levelsRepoOf = func(_ context.Context, repo string, _ repoIDRead) (store.Repository, error) {
		if !strings.EqualFold(repo, "acme/app") {
			return store.Repository{}, store.ErrProjectNotFound
		}
		return store.Repository{Host: "github.com", OwnerID: fl.ownerID, RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	mux := http.NewServeMux()
	app.levelPagesRoutes(mux)
	app.levelsRoutes(mux)
	return &levelPageSite{t: t, app: app, h: mux, fl: fl, signedIn: signedIn, role: func(body string, status int) {
		mu.Lock()
		defer mu.Unlock()
		role.body, role.status = body, status
	}, perm: func(p string) {
		mu.Lock()
		defer mu.Unlock()
		role.perm = p
	}, gh: func(path, body string) {
		mu.Lock()
		defer mu.Unlock()
		role.paths[path] = body
	}}
}

// get shows target to octo: the status and the page's text, unescaped.
func (o *levelPageSite) get(target string) (int, string) {
	o.t.Helper()
	r := o.signedIn(httptest.NewRequest(http.MethodGet, target, nil))
	r.Host = "localhost"
	w := httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	return w.Code, html.UnescapeString(w.Body.String())
}

// getHX is get as htmx asks for a part.
func (o *levelPageSite) getHX(target string) (int, string) {
	o.t.Helper()
	r := asHX(o.signedIn(httptest.NewRequest(http.MethodGet, target, nil)))
	r.Host = "localhost"
	w := httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	return w.Code, html.UnescapeString(w.Body.String())
}

// post sends a form of the page as octo.
func (o *levelPageSite) post(target string, form url.Values, prep ...func(*http.Request) *http.Request) (int, string) {
	o.t.Helper()
	r := o.signedIn(httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode())))
	r.Host = "localhost"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, p := range prep {
		r = p(r)
	}
	w := httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	return w.Code, html.UnescapeString(w.Body.String())
}

var confirmField = regexp.MustCompile(`name="confirm" value="([^"]+)"`)

// confirmOf is the key a question's the yes button sends back.
func confirmOf(t *testing.T, page string) string {
	t.Helper()
	m := confirmField.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no question on the page: %s", page)
	}
	return m[1]
}

func form(kv ...string) url.Values {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return v
}

func wantIn(t *testing.T, name, page string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(page, w) {
			t.Errorf("%s: no %q on the page:\n%s", name, w, page)
		}
	}
}

func wantNotIn(t *testing.T, name, page string, unwanted ...string) {
	t.Helper()
	for _, w := range unwanted {
		if strings.Contains(page, w) {
			t.Errorf("%s: %q on the page, want none", name, w)
		}
	}
}

// mustGet is the page at target for octo, which must open.
func mustGet(t *testing.T, o *levelPageSite, target string) string {
	t.Helper()
	code, page := o.get(target)
	if code != http.StatusOK {
		t.Fatalf("%s: %d", target, code)
	}
	return page
}

// An organization's address in another letter case redirects to its one
// address (query kept, reads only), and an organization renamed away from
// a slug another organization now holds still links to its own pages: the
// links the other callers build (budgets, Setup, header) come from the
// slug in the chain, never from the login (#5961, #5505).
func TestOrgSlugCaseRedirectAndLinks(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", nil, nil)
	for _, tc := range []struct{ from, to string }{
		{"/w/FABRIKAM", "/w/fabrikam"},
		{"/w/Fabrikam/defaults?open=who", "/w/fabrikam/defaults?open=who"},
	} {
		r := o.signedIn(httptest.NewRequest(http.MethodGet, tc.from, nil))
		w := httptest.NewRecorder()
		o.h.ServeHTTP(w, r)
		if w.Code != http.StatusFound || w.Header().Get("Location") != tc.to {
			t.Errorf("%s: %d to %q, want a redirect to %s", tc.from, w.Code, w.Header().Get("Location"), tc.to)
		}
	}
	if code, _ := o.get("/w/fabrikam"); code != http.StatusOK {
		t.Errorf("/w/fabrikam: %d, want the page itself", code)
	}

	// FABRIKAM is renamed; another organization takes its old slug.
	ctx := context.Background()
	if _, err := f.RenameWorkspace(ctx, fabrikamID, "Fabrikam Inc", "fabrikam-inc", workspaces.Person{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	f.add(workspaces.Workspace{ID: "0192f0a0-0000-7000-8000-0000000000b3", Name: "Fabrikam", Slug: "fabrikam"})
	o.app.levels.cache.Changed()
	if got := o.app.orgPageKept(ctx, "acme/app"); got != "/w/fabrikam-inc" {
		t.Errorf("the organization's page from its chain: %q, want /w/fabrikam-inc", got)
	}
	if got := o.app.refLevelPage(ctx, "acme/app", refLevel{level: store.RefLevelOrganization}); got != "/w/fabrikam-inc/knowledge?open=docs2" {
		t.Errorf("a reference's Rules page: %q, want its documents", got)
	}
	if got := budgetChangeHref("/w/fabrikam-inc", levels.Ref{Kind: levels.Org}); got != "/w/fabrikam-inc/defaults?open=budget" {
		t.Errorf("a budget's change link: %q", got)
	}
}
