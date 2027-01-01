package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/store"
)

// hostOfRepos is a code host with a fakeChanges for each repository.
type hostOfRepos struct {
	changeHost // nil: what isn't below isn't called
	repos      map[string]*mainFiles
	// stuck, when set, is waited for before any answer.
	stuck chan struct{}
}

func (h *hostOfRepos) at(owner, name string) *mainFiles {
	if h.stuck != nil {
		<-h.stuck
	}
	return h.repos[owner+"/"+name]
}

func (h *hostOfRepos) DefaultHead(ctx context.Context, o, n string) (string, string, error) {
	return h.at(o, n).DefaultHead(ctx, o, n)
}
func (h *hostOfRepos) BranchRef(ctx context.Context, o, n, b string) (string, bool, error) {
	return h.at(o, n).BranchRef(ctx, o, n, b)
}
func (h *hostOfRepos) CreateBranch(ctx context.Context, o, n, b, sha string) error {
	return h.at(o, n).CreateBranch(ctx, o, n, b, sha)
}
func (h *hostOfRepos) FileAt(ctx context.Context, o, n, ref, path string) ([]byte, string, bool, error) {
	return h.at(o, n).FileAt(ctx, o, n, ref, path)
}
func (h *hostOfRepos) PutFile(ctx context.Context, o, n, b, path, msg string, content []byte, sha string) error {
	return h.at(o, n).PutFile(ctx, o, n, b, path, msg, content, sha)
}
func (h *hostOfRepos) OpenPullFrom(ctx context.Context, o, n, b string) (github.OpenedPull, bool, error) {
	return h.at(o, n).OpenPullFrom(ctx, o, n, b)
}
func (h *hostOfRepos) CreatePull(ctx context.Context, o, n, b, base, title, body string) (github.OpenedPull, error) {
	return h.at(o, n).CreatePull(ctx, o, n, b, base, title, body)
}
func (h *hostOfRepos) ReadFile(ctx context.Context, o, n, ref, path string) ([]byte, bool, error) {
	return h.at(o, n).ReadFile(ctx, o, n, ref, path)
}

// namedHost is a branchHost that says its name, as Home asks for it.
type namedHost struct{ branchHost }

func (*namedHost) Info() codehost.Info { return codehost.Info{Title: "GitHub"} }

// severalSite is workspace acme with five repositories: app is private, site
// public, web one the person only reads, shut one whose code host refuses the
// App's writes, and done has the token counts already.
func severalSite(t *testing.T) (*levelPageSite, *hostOfRepos) {
	t.Helper()
	o, _ := projectsPageSite(t)
	names := []string{"acme/app", "acme/done", "acme/shut", "acme/site", "acme/web"}
	o.app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return names, nil }
	o.app.levelsRepoOf = func(_ context.Context, repo string, _ repoIDRead) (store.Repository, error) {
		i := slices.Index(names, strings.ToLower(repo))
		if i < 0 {
			return store.Repository{}, store.ErrProjectNotFound
		}
		return store.Repository{Host: "github.com", OwnerID: "50", RepoID: []string{"9", "10", "11", "12", "13"}[i], OwnerLogin: "acme", Name: names[i]}, nil
	}
	host := &hostOfRepos{repos: map[string]*mainFiles{}}
	for _, name := range names {
		host.repos[name] = &mainFiles{fakeChanges: newFakeChanges(map[string]string{})}
		perm := "admin"
		if name == "acme/web" {
			perm = "read"
		}
		if name != "acme/app" {
			o.gh("/repos/"+name+"/installation", `{"id":7,"account":{"login":"acme","id":50}}`)
			o.gh("/repos/"+name+"/collaborators/octo/permission", `{"permission":"`+perm+`","user":{"login":"octo","id":1}}`)
		}
	}
	host.repos["acme/shut"].refuse = http.StatusForbidden
	host.repos["acme/done"].branches["main"] = map[string]string{usageHookPath: "x", usageSettingsPath: `{"hooks":"mergepace-usage.sh"}`}
	o.app.ChangeHost, o.app.RepoFiles = host, host
	o.app.Setup = &fakeSetup{ok: true}
	o.app.BranchPushes, o.app.RevertHost = &fakeBranchPushes{}, &namedHost{}
	o.app.keepVisibility("acme/app", true)
	o.app.keepVisibility("acme/site", false)
	return o, host
}

// postHX sends form as htmx does from the panel.
func (o *levelPageSite) postHX(target string, form url.Values) (int, string) {
	o.t.Helper()
	return o.post(target, form, asHX)
}

func pickRow(t *testing.T, list, repo string) string {
	t.Helper()
	for _, li := range strings.Split(list, `<li class="ui-row">`) {
		if strings.Contains(li, repo+"</span>") {
			return li
		}
	}
	return ""
}

// The row is on Home with two repositories or more, and its panel answers
// without the code host: the list asks for itself.
func TestSeveralOpensAtOnce(t *testing.T) {
	t.Parallel()
	o, host := severalSite(t)
	host.stuck = make(chan struct{})
	t.Cleanup(func() { close(host.stuck) })
	_, page := o.get("/w/acme")
	wantIn(t, "Home", featureRow(t, page, "several"), "Set up several", "/w/acme/panel/several")
	code, panel := o.getHX("/w/acme/panel/several")
	if code != http.StatusOK {
		t.Fatalf("the panel answers %d", code)
	}
	wantIn(t, "panel", panel, "What do you want to turn on?", "Saved work", "Token counts", "Reading your repositories…", `hx-get="/w/acme/several" hx-trigger="load"`, `hx-get="/w/acme/several" hx-trigger="change" hx-include="this" hx-target="#several-list"`)
	wantNotIn(t, "panel", panel, `type="checkbox"`)

	one, _ := projectsPageSite(t)
	one.app.ChangeHost, one.app.Setup = host, &fakeSetup{ok: true}
	_, page = one.get("/w/acme")
	wantNotIn(t, "Home with one repository", page, "Set up several")
}

func TestSeveralLists(t *testing.T) {
	t.Parallel()
	o, _ := severalSite(t)
	code, list := o.getHX("/w/acme/several?what=save")
	if code != http.StatusOK {
		t.Fatalf("the list answers %d: %s", code, list)
	}
	wantIn(t, "private", pickRow(t, list, "acme/app"), `value="acme/app" checked`)
	site := pickRow(t, list, "acme/site")
	wantIn(t, "public", site, `value="acme/site">`, "Public, so anyone can read unfinished edits there.")
	wantIn(t, "not known to be private", pickRow(t, list, "acme/shut"), `value="acme/shut">`, "Public")
	wantNotIn(t, "list", list, "acme/web", "Reading your")
	wantIn(t, "list", list, "1 repository isn't listed", "Turn it on", `name="listed" value="save"`)

	_, list = o.getHX("/w/acme/several?what=tokens")
	wantIn(t, "has it", pickRow(t, list, "acme/done"), "On already")
	wantNotIn(t, "has it", pickRow(t, list, "acme/done"), "checkbox")
	wantIn(t, "public, token counts", pickRow(t, list, "acme/site"), `value="acme/site" checked`)

	// Without script the page has the list itself.
	code, page := o.get("/w/acme?open=several&list=1&what=tokens")
	if code != http.StatusOK {
		t.Fatalf("the page answers %d", code)
	}
	wantIn(t, "page", pickRow(t, page, "acme/site"), `value="acme/site" checked`)
}

// One press answers with a line for each repository, and each line does its
// own: one refused says why, and holds up no other.
func TestSeveralPress(t *testing.T) {
	t.Parallel()
	o, host := severalSite(t)
	code, panel := o.postHX("/w/acme/several", url.Values{"what": {"save"}, "listed": {"save"}, "pick": {"acme/app", "acme/shut", "other/repo"}})
	if code != http.StatusOK {
		t.Fatalf("the press answers %d: %s", code, panel)
	}
	wantIn(t, "panel", panel, `<div id="panel"`, `name="repo" value="acme/app"`, `name="repo" value="acme/shut"`, `hx-trigger="load, submit"`, `hx-sync="closest ul:queue all"`, "Opening its pull request…")
	wantNotIn(t, "panel", panel, "other/repo")
	if w := host.repos["acme/app"].writes; len(w) != 0 {
		t.Fatalf("the first answer wrote %v already", w)
	}

	press := func(repo, what string) string {
		t.Helper()
		code, line := o.postHX("/w/acme/several", url.Values{"what": {what}, "repo": {repo}})
		if code != http.StatusOK || !strings.HasPrefix(strings.TrimSpace(line), `<li class="ui-row"`) {
			t.Fatalf("%s answers %d: %s", repo, code, line)
		}
		return line
	}
	wantIn(t, "refused", press("acme/shut", "tokens"), "Not done", "the GitHub App needs Contents and Pull requests", "on its Setup", `href="/r/acme/shut/setup?open=setup"`)
	wantIn(t, "opened", press("acme/app", "save"), "Opened pull request #41. Merge it to start.", "Open it ↗")
	wantIn(t, "again", press("acme/app", "save"), "Its pull request #41 was open already.")
	wantIn(t, "token counts", press("acme/site", "tokens"), "Opened pull request #41.")
	site := host.repos["acme/site"] // merged:
	site.branches["main"] = site.branches["mergepace/usage-report"]
	site.open = map[string]github.OpenedPull{}
	wantIn(t, "there already", press("acme/site", "tokens"), "Everything was there already.")
	_, list := o.getHX("/w/acme/several?what=save")
	wantIn(t, "waits for its merge", pickRow(t, list, "acme/app"), "Saving is on, but its pull request isn't merged yet.")

	// Without script the page answers, with a button for each repository.
	code, page := o.post("/w/acme/several", url.Values{"what": {"tokens"}, "listed": {"tokens"}, "pick": {"acme/app"}})
	if code != http.StatusOK || !strings.Contains(page, "<body") {
		t.Fatalf("without script the press answers %d", code)
	}
	wantIn(t, "page", page, `name="repo" value="acme/app"`, "Turn it on")
	_, page = o.post("/w/acme/several", url.Values{"what": {"tokens"}, "repo": {"acme/app"}})
	wantIn(t, "page", page, "<body", "Opened pull request #42.")
}

// Every line checks again who presses and where.
func TestSeveralRefuses(t *testing.T) {
	t.Parallel()
	o, host := severalSite(t)
	for name, x := range map[string]struct {
		form url.Values
		prep func(*http.Request) *http.Request
		code int
		says string
	}{
		"only reads it":            {url.Values{"what": {"save"}, "repo": {"acme/web"}}, asHX, http.StatusOK, "Only the repository's admins can do this."},
		"another workspace":        {url.Values{"what": {"save"}, "repo": {"other/repo"}}, asHX, http.StatusUnprocessableEntity, "isn't in this workspace"},
		"nothing ticked":           {url.Values{"what": {"save"}, "listed": {"save"}}, asHX, http.StatusUnprocessableEntity, "tick at least one repository"},
		"ticked in the other list": {url.Values{"what": {"save"}, "listed": {"tokens"}, "pick": {"acme/site"}}, asHX, http.StatusConflict, "press again"},
		"the same, no script":      {url.Values{"what": {"save"}, "listed": {"tokens"}, "pick": {"acme/site"}}, func(r *http.Request) *http.Request { return r }, http.StatusSeeOther, ""},
		"no such thing":            {url.Values{"what": {"all"}, "repo": {"acme/app"}}, asHX, http.StatusUnprocessableEntity, "pick what to turn on"},
		"an access key": {url.Values{"what": {"save"}, "repo": {"acme/app"}}, func(r *http.Request) *http.Request {
			r.Header.Set("Authorization", "Bearer key")
			return r
		}, http.StatusForbidden, ""},
	} {
		code, body := o.post("/w/acme/several", x.form, x.prep)
		if code != x.code || !strings.Contains(body, x.says) {
			t.Errorf("%s: %d %q, want %d with %q", name, code, body, x.code, x.says)
		}
	}
	for repo, h := range host.repos {
		if len(h.writes) != 0 {
			t.Errorf("%s was written to: %v", repo, h.writes)
		}
	}
	// Somebody who is no member of the workspace has no row and no list.
	o.role(`{"message":"Not Found"}`, http.StatusNotFound)
	r := httptest.NewRequest(http.MethodPost, "/w/acme/several", strings.NewReader("what=save&repo=acme/app"))
	r.Host = "localhost"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	if w.Code == http.StatusOK || len(host.repos["acme/app"].writes) != 0 {
		t.Errorf("signed out: %d, wrote %v", w.Code, host.repos["acme/app"].writes)
	}
}
