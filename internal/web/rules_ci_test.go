package web

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// ---- Rules › Trusted CI statuses (#5888) ----

// ciEnv is a site with settings at levels and octo signed in with perm on
// acme/app.
type ciEnv struct {
	t       *testing.T
	site    string
	browser *http.Client
	fl      *fakeLevels
	app     *Server
	users   *ciUsers
}

// ciUsers answers the code host's /users/{login} (the account lookup of
// Add): the logins in ids exist, those in down fail, others are unknown;
// every other request goes on to the site's own fake host.
type ciUsers struct {
	inner http.RoundTripper
	mu    sync.Mutex
	ids   map[string]int64
	down  map[string]bool
	calls int
}

func (u *ciUsers) RoundTrip(r *http.Request) (*http.Response, error) {
	login, ok := strings.CutPrefix(r.URL.Path, "/users/")
	if !ok {
		return u.inner.RoundTrip(r)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls++
	code, body := http.StatusNotFound, `{"message":"Not Found"}`
	if u.down[login] {
		code, body = http.StatusBadGateway, `{"message":"oops"}`
	} else if id, ok := u.ids[login]; ok {
		code, body = http.StatusOK, `{"login":"`+login+`","id":`+strconv.FormatInt(id, 10)+`}`
	}
	return &http.Response{StatusCode: code, Status: http.StatusText(code), Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func ciEnvOf(t *testing.T, perm string) ciEnv {
	t.Helper()
	site, app := connectorApp(t, perm)
	fl := &fakeLevels{version: 1}
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	users := &ciUsers{ids: map[string]int64{"octo-ci": 77}, down: map[string]bool{"flaky": true}}
	users.inner = app.GitHub.HTTP.Transport
	app.GitHub.HTTP = &http.Client{Transport: users, CheckRedirect: app.GitHub.HTTP.CheckRedirect}
	browser, _ := signIn(t, site, "good")
	return ciEnv{t: t, site: site.URL, browser: browser, fl: fl, app: app, users: users}
}

// fold is the Trusted CI statuses fold of the Rules page.
func (e ciEnv) fold() string {
	e.t.Helper()
	e.app.LevelsChanged()
	code, body := get(e.t, e.browser, e.site+"/r/acme/app/rules?open="+ciStatusesJump)
	if code != http.StatusOK {
		e.t.Fatalf("Rules page: %d\n%s", code, body)
	}
	return ciFoldOf(e.t, body)
}

func ciFoldOf(t *testing.T, body string) string {
	t.Helper()
	_, after, ok := strings.Cut(body, `id="ci-statuses"`)
	if !ok {
		t.Fatalf("no Trusted CI statuses fold:\n%s", body)
	}
	fold, _, _ := strings.Cut(after, "</details>")
	return fold
}

// version is the version the fold's form sends.
func (e ciEnv) version() string {
	e.t.Helper()
	m := regexp.MustCompile(`name="v" value="(\d+)"`).FindStringSubmatch(e.fold())
	if m == nil {
		e.t.Fatal("the fold has no form")
	}
	return m[1]
}

func (e ciEnv) post(v url.Values) (int, string) {
	e.t.Helper()
	e.app.LevelsChanged()
	code, _, body := postHX(e.t, e.browser, e.site, "/r/acme/app/"+ciStatusesPost, v)
	return code, body
}

// saved is the repository's own ci.trusted_statuses, and whether it has one.
func (e ciEnv) saved() ([]config.TrustedStatus, bool) {
	e.fl.mu.Lock()
	defer e.fl.mu.Unlock()
	if e.fl.repo == nil {
		return nil, false
	}
	en, ok := e.fl.repo.Level.Settings[levels.TrustedStatuses]
	l, _ := en.Value.([]config.TrustedStatus)
	return l, ok && en.IsSet()
}

func ciAdd(name, by, v string) url.Values {
	return url.Values{"act": {ciActAdd}, "name": {name}, "by": {by}, "v": {v}}
}
