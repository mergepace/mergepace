package web

import (
	"context"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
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

// An admin adds a pair: it is looser, so the "Looser:" line shows first
// and nothing is saved; Use it saves exactly that pair. Removing it saves
// at once (fewer statuses is stricter).
func TestCIStatusesAddAsksLooserFirst(t *testing.T) {
	t.Parallel()
	e := ciEnvOf(t, "admin")
	if f := e.fold(); !strings.Contains(f, "none") || strings.Contains(f, "Trusted CI statuses: ") || !strings.Contains(f, ciNoneText) {
		t.Errorf("empty fold:\n%s", f)
	}
	saves := len(e.fl.savesMade())
	_, ask := e.post(ciAdd("ci", "@octo-ci", e.version()))
	fold := ciFoldOf(t, ask)
	if !strings.Contains(fold, "Looser:") || !strings.Contains(fold, ">Use it</button>") || !strings.Contains(fold, "Keep the list as it is") {
		t.Fatalf("adding a pair didn't ask first:\n%s", fold)
	}
	if _, ok := e.saved(); ok || len(e.fl.savesMade()) != saves {
		t.Fatal("saved before Use it")
	}
	key := regexp.MustCompile(`name="confirm" value="([0-9a-f]+)"`).FindStringSubmatch(fold)
	if key == nil {
		t.Fatalf("Use it sends no key:\n%s", fold)
	}
	v := ciAdd("ci", "octo-ci", e.version())
	v.Set("confirm", "wrong")
	if _, again := e.post(v); !strings.Contains(ciFoldOf(t, again), "Looser:") {
		t.Fatal("a wrong key saved")
	}
	if _, ok := e.saved(); ok {
		t.Fatal("a wrong key saved")
	}
	v.Set("confirm", key[1])
	code, done := e.post(v)
	got, ok := e.saved()
	if code != http.StatusOK || !ok || len(got) != 1 || got[0].Name != "ci" || got[0].By != "octo-ci" || got[0].ByID != 77 {
		t.Fatalf("after Use it: %d %+v\n%s", code, got, ciFoldOf(t, done))
	}
	inOrder(t, ciFoldOf(t, done), "ci by octo-ci", "Added ci by octo-ci", "<code>ci</code> posted by <strong>octo-ci</strong>", ">Remove</button>")
	// The same pair again changes nothing.
	if _, same := e.post(ciAdd("ci", "octo-ci", e.version())); !strings.Contains(ciFoldOf(t, same), "Nothing changed") {
		t.Errorf("adding it twice:\n%s", ciFoldOf(t, same))
	}
	// Remove is stricter: saved at once, no question.
	rm := url.Values{"act": {ciActRemove}, "name": {"ci"}, "by": {"octo-ci"}, "v": {e.version()}}
	_, gone := e.post(rm)
	if got, ok := e.saved(); !ok || len(got) != 0 || strings.Contains(ciFoldOf(t, gone), "Looser:") || !strings.Contains(ciFoldOf(t, gone), "Removed ci by octo-ci") {
		t.Errorf("after Remove: %+v\n%s", got, ciFoldOf(t, gone))
	}
}

// The question's lines are the settings API's own: one function checks
// both.
func TestCIStatusesQuestionIsTheAPIs(t *testing.T) {
	t.Parallel()
	e := ciEnvOf(t, "admin")
	_, ask := e.post(ciAdd("ci", "octo-ci", e.version()))
	d, _ := levels.Lookup(levels.TrustedStatuses)
	c := e.app.undoCall(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil), "acme/app")
	ck, p := e.app.checkLevelChange(context.Background(), c, d, store.Change{Setting: d.Setting, Op: store.SetValue,
		Value: []config.TrustedStatus{{Name: "ci", By: "octo-ci", ByID: 77}}, Version: c.own.Version(d.Setting)})
	if p != nil || len(ck.allLooser()) == 0 {
		t.Fatalf("the shared check: %v %v", p, ck)
	}
	for _, l := range ck.allLooser() {
		if !strings.Contains(ask, template.HTMLEscapeString(l)) {
			t.Errorf("the page's question lacks the API's line %q", l)
		}
	}
}

// Someone who isn't an admin sees the list but no form, and a post is
// refused with nothing saved.
func TestCIStatusesNeedsAdmin(t *testing.T) {
	t.Parallel()
	e := ciEnvOf(t, "write")
	if f := e.fold(); strings.Contains(f, "<form") {
		t.Errorf("a non-admin gets a form:\n%s", f)
	}
	code, body := e.post(ciAdd("ci", "octo-ci", "1"))
	if code != http.StatusForbidden && code != http.StatusOK {
		t.Errorf("a non-admin's add: %d", code)
	}
	if !strings.Contains(ciFoldOf(t, body), "admins can change") {
		t.Errorf("the refusal doesn't say who can:\n%s", ciFoldOf(t, body))
	}
	if _, ok := e.saved(); ok || len(e.fl.savesMade()) != 0 {
		t.Error("a non-admin saved")
	}
}

// A list the organization locks shows the lock and no form; a post
// changes nothing.
func TestCIStatusesLocked(t *testing.T) {
	t.Parallel()
	e := ciEnvOf(t, "admin")
	e.fl.set(&e.fl.org, levelsOrg, levels.TrustedStatuses, levels.Entry{Value: []config.TrustedStatus{{Name: "build", By: "ci-bot"}}, Lock: levels.Locked})
	f := e.fold()
	if !strings.Contains(f, "Set by the workspace") || !strings.Contains(f, "build by ci-bot") || strings.Contains(f, "<form") {
		t.Errorf("locked fold:\n%s", f)
	}
	_, body := e.post(ciAdd("ci", "octo-ci", "1"))
	if _, ok := e.saved(); ok || !strings.Contains(ciFoldOf(t, body), "Nothing was saved") {
		t.Errorf("a locked list changed:\n%s", ciFoldOf(t, body))
	}
}

// An empty name or account is refused with what to type; nothing saved.
func TestCIStatusesNeedsBothFields(t *testing.T) {
	t.Parallel()
	e := ciEnvOf(t, "admin")
	for _, c := range []struct{ name, by, want string }{{"", "octo-ci", ciNameMissing}, {"ci", " ", ciByMissing}} {
		_, body := e.post(ciAdd(c.name, c.by, e.version()))
		if !strings.Contains(ciFoldOf(t, body), template.HTMLEscapeString(c.want)) {
			t.Errorf("%q by %q:\n%s", c.name, c.by, ciFoldOf(t, body))
		}
	}
	if _, ok := e.saved(); ok {
		t.Error("saved with a missing field")
	}
}

// Add keeps the account's ID, read from the code host only when Add is
// pressed: a login that isn't an account is refused, and so is an add
// while the lookup fails (nothing is saved without an ID).
func TestCIStatusesAddKeepsAccountID(t *testing.T) {
	t.Parallel()
	e := ciEnvOf(t, "admin")
	e.fold()
	if e.users.calls != 0 {
		t.Fatalf("opening the page looked an account up %d times", e.users.calls)
	}
	for _, c := range []struct {
		by, want string
		code     int
	}{{"ghost", "there&#39;s no account ghost", http.StatusUnprocessableEntity}, {"flaky", "Try again in a minute", http.StatusServiceUnavailable}} {
		code, body := e.post(ciAdd("ci", c.by, e.version()))
		if code != c.code || !strings.Contains(ciFoldOf(t, body), c.want) || strings.Contains(ciFoldOf(t, body), "Looser:") {
			t.Errorf("%s: %d\n%s", c.by, code, ciFoldOf(t, body))
		}
		if _, ok := e.saved(); ok {
			t.Fatalf("%s: saved without an ID", c.by)
		}
	}
}

// A pair inherited from above has Remove with a hint that the others stay;
// once the repository has its own list the hint is gone (#6306).
func TestCIStatusesInheritedRemoveHint(t *testing.T) {
	t.Parallel()
	e := ciEnvOf(t, "admin")
	const hint = "Removing it here keeps the others for this repository."
	e.fl.set(&e.fl.org, levelsOrg, levels.TrustedStatuses, levels.Entry{Value: []config.TrustedStatus{{Name: "build", By: "ci-bot"}, {Name: "ci", By: "octo-ci"}}})
	if f := e.fold(); !strings.Contains(f, ">Remove</button>") || !strings.Contains(f, hint) {
		t.Errorf("inherited pairs:\n%s", f)
	}
	// Removing one saves the repository's own list with the other.
	if _, body := e.post(url.Values{"act": {ciActRemove}, "name": {"build"}, "by": {"ci-bot"}, "v": {e.version()}}); !strings.Contains(ciFoldOf(t, body), "Removed build by ci-bot") {
		t.Fatalf("remove:\n%s", ciFoldOf(t, body))
	}
	if f := e.fold(); !strings.Contains(f, "ci</code> posted by") || !strings.Contains(f, ">Remove</button>") || strings.Contains(f, hint) {
		t.Errorf("own list:\n%s", f)
	}
}
