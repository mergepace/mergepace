package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/knowledge"
)

// manyReposSite is the workspace's page over n repositories (acme/r000 …),
// and acme/app, the first few with rules and documents of their own, and the number of times
// the page asked for the list of repositories and for one repository's own
// record.
func manyReposSite(t *testing.T, n int, own map[string]func(*settings.Settings)) (o *levelPageSite, lists, each *atomic.Int64) {
	t.Helper()
	o = newLevelPageSite(t)
	o.app.Settings = &settings.Store{Base: config.Default()}
	all := []string{"acme/app"} // the page's own repository (newLevelPageSite)
	for i := range n {
		all = append(all, fmt.Sprintf("acme/r%03d", i))
	}
	lists, each = new(atomic.Int64), new(atomic.Int64)
	o.app.listReposFn = func(context.Context, *http.Request) ([]string, error) { lists.Add(1); return all, nil }
	for repo, edit := range own {
		if _, _, err := o.app.Settings.Update(repo, edit); err != nil {
			t.Fatal(err)
		}
	}
	o.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return o.fl })
	return o, lists, each
}

func docs(refs ...agentrules.Reference) func(*settings.Settings) {
	return func(st *settings.Settings) { st.AgentReferences = refs }
}

func both(fs ...func(*settings.Settings)) func(*settings.Settings) {
	return func(st *settings.Settings) {
		for _, f := range fs {
			f(st)
		}
	}
}

// The page asks its question, has the box and the two rows, and what moved
// off Defaults is gone from it.
func TestWorkspaceKnowledgePage(t *testing.T) {
	t.Parallel()
	o, _, _ := manyReposSite(t, 3, nil)
	page := mustGet(t, o, "/w/acme/knowledge")
	wantIn(t, "knowledge", page, "<h1>Knowledge</h1>", "What do agents know in every repository of", "What should agents know?",
		`id="feature-d5"`, `id="feature-d6"`, "For everyone", `href="/w/acme/knowledge"`)
	defaults := mustGet(t, o, "/w/acme/defaults")
	wantNotIn(t, "defaults", defaults, `id="feature-d5"`, `id="feature-d6"`, "House rules for everyone", "What should agents know?")
}

// Its old addresses on Defaults lead to the new page with the panel they
// named; any other panel of Defaults stays.
func TestWorkspaceKnowledgeOldAddresses(t *testing.T) {
	t.Parallel()
	o, _, _ := manyReposSite(t, 3, nil)
	for from, to := range map[string]string{
		"/defaults?open=d5":                    "/knowledge?open=d5",
		"/defaults?open=d6":                    "/knowledge?open=d6",
		"/defaults?open=addrule":               "/knowledge?open=addrule",
		"/defaults?open=docs2":                 "/knowledge?open=docs2",
		"/defaults?connect=confluence":         "/knowledge?connect=confluence&open=d6",
		"/defaults?open=d6&connect=googledocs": "/knowledge?connect=googledocs&open=d6",
		"/defaults?open=d6&signin=x":           "/knowledge?open=d6&signin=x",
	} {
		code, page := o.get("/w/acme" + from)
		if code != http.StatusSeeOther || !strings.Contains(page, `href="/w/acme`+to+`"`) {
			t.Errorf("%s: %d %s, want a redirect to %s", from, code, page, to)
			continue
		}
		wantIn(t, to, mustGet(t, o, "/w/acme"+to), "What should agents know?")
	}
	if code, _ := o.get("/w/acme/defaults?open=d4"); code != http.StatusOK {
		t.Errorf("a panel that stayed on Defaults: %d, want its page", code)
	}
	if code, _ := o.get("/w/nobody/defaults?open=d5"); code != http.StatusNotFound {
		t.Errorf("a workspace that isn't there: %d, want 404, as without the panel", code)
	}
}

// "Further down" lists the 5 that added the most, then See all; a search
// finds repositories among those the person sees and no other.
func TestWorkspaceKnowledgeFurtherDown(t *testing.T) {
	t.Parallel()
	own := map[string]func(*settings.Settings){}
	for i := range 8 {
		repo := fmt.Sprintf("acme/r%03d", i)
		blocks := make([]agentrules.Block, i+1)
		for j := range blocks {
			blocks[j] = agentrules.Block{Title: fmt.Sprintf("Rule %d", j), Text: "Keep it small."}
		}
		own[repo] = both(rules(blocks...))
	}
	own["acme/r009"] = docs(styleRef)
	o, _, _ := manyReposSite(t, 12, own)
	page := mustGet(t, o, "/w/acme/knowledge")
	_, below, _ := strings.Cut(page, `id="further-down"`)
	for _, want := range []string{"acme/r007", "acme/r006", "acme/r005", "acme/r004", "acme/r003", "See all repositories", "In one repository only"} {
		wantIn(t, "further down", below, want)
	}
	wantNotIn(t, "further down", below, "acme/r002", "acme/r011", "NO MATCH")
	wantIn(t, "a repository's rules", below, "8 rules.")

	found := mustGet(t, o, "/w/acme/knowledge?find=r011")
	_, found, _ = strings.Cut(found, `id="further-down"`)
	wantIn(t, "search", found, "acme/r011", "Nothing added of its own.")
	wantNotIn(t, "search", found, "acme/r007")
	wantIn(t, "no match", mustGet(t, o, "/w/acme/knowledge?find=elsewhere"), "No repository matches")
	wantIn(t, "see all", mustGet(t, o, "/w/acme/knowledge?all=1"), "acme/r011", "acme/r000")
}

// A search covers only what the person may see: a repository the page isn't
// given never shows, however its name is typed.
func TestWorkspaceKnowledgeSearchStaysInWhatIsSeen(t *testing.T) {
	t.Parallel()
	o, _, _ := manyReposSite(t, 3, map[string]func(*settings.Settings){"acme/hidden": rules(smallRule)})
	for _, target := range []string{"/w/acme/knowledge?find=hidden", "/w/acme/knowledge?all=1", "/w/acme/knowledge"} {
		wantNotIn(t, target, mustGet(t, o, target), "acme/hidden")
	}
}

// With 312 repositories (and the page's own) the page makes no call for each one: it asks for the
// list once, as with 4, and draws at most 100 rows.
func TestWorkspaceKnowledgeManyRepositories(t *testing.T) {
	t.Parallel()
	small, smallLists, _ := manyReposSite(t, 4, nil)
	mustGet(t, small, "/w/acme/knowledge?all=1")
	big, bigLists, _ := manyReposSite(t, 312, map[string]func(*settings.Settings){"acme/r300": rules(smallRule)})
	page := mustGet(t, big, "/w/acme/knowledge?all=1")
	if bigLists.Load() != smallLists.Load() {
		t.Errorf("listed the repositories %d times with 312, %d with 4", bigLists.Load(), smallLists.Load())
	}
	_, below, _ := strings.Cut(page, `id="further-down"`)
	if rows := strings.Count(below, `class="ui-row"`); rows > 100 || rows < 100 {
		t.Errorf("%d rows drawn, want 100", rows)
	}
	wantIn(t, "many", below, "213 more")
	if _, below, _ := strings.Cut(mustGet(t, big, "/w/acme/knowledge"), `id="further-down"`); strings.Count(below, `class="ui-row"`) != 1 {
		t.Errorf("the first look lists the one repository that added something")
	}
}

// followBox presses Add in the workspace's box with text, as without script
// (the redirect to the page with the panel open) or with it (the panel), and
// answers the page it leads to.
func followBox(t *testing.T, o *levelPageSite, text string, hx bool) string {
	t.Helper()
	r := o.signedIn(httptest.NewRequest(http.MethodGet, "/w/acme/knowledge/add?text="+url.QueryEscape(text), nil))
	if hx {
		r = asHX(r)
	}
	r.Host = "localhost"
	w := httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("%q: %d", text, w.Code)
	}
	target := w.Header().Get("Location")
	if hx {
		_, body := o.getHX(target)
		return body
	}
	return mustGet(t, o, target)
}

// What is typed in the workspace's box goes on in the panel it opens, as in a
// repository's box: a sentence is a new rule, a link is a new document.
func TestWorkspaceKnowledgeBoxKeepsWhatWasTyped(t *testing.T) {
	t.Parallel()
	o, _, _ := manyReposSite(t, 3, nil)
	page := mustGet(t, o, "/w/acme/knowledge")
	wantIn(t, "box", page, `action="/w/acme/knowledge/add"`, "Browse files and pages", "Never log an email address. Or paste a link.")
	wantNotIn(t, "box", page, "ws-knowledge-box")

	for _, hx := range []bool{false, true} {
		rule := followBox(t, o, "Never log an email address.", hx)
		wantIn(t, "rule", rule, `id="new_text"`, "Never log an email address.</textarea>")
		link := followBox(t, o, "https://docs.example.com/handbook", hx)
		wantIn(t, "link", link, `name="new_ref_address" value="https://docs.example.com/handbook"`)
	}
}

// Only a link or a file goes into the new document's form, from a source the
// box knows. Anything else in the address counts as words, for the new rule.
func TestWorkspaceKnowledgeBoxTakesOnlyKnownSources(t *testing.T) {
	t.Parallel()
	o, _, _ := manyReposSite(t, 3, nil)
	for _, as := range []string{knowledge.AsRule, "elsewhere"} {
		page := mustGet(t, o, "/w/acme/knowledge?open=addrule&as="+as+"&text=Never+log+an+address.")
		wantIn(t, as, page, "Never log an address.</textarea>")
		wantNotIn(t, as, page, `name="new_ref_address" value="Never`, `value="elsewhere"`)
	}
	file := mustGet(t, o, "/w/acme/knowledge?open=docs2&as=git&text=acme/r000:docs/a.md")
	wantIn(t, "file", file, `name="new_ref_address" value="acme/r000:docs/a.md"`)
}

// Home's New workspace panel, like the page, shows the install step and not
// the form when no account is free (#2042).
func TestHomeNewWorkspacePanelInstallFirst(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", nil, nil)
	o.gh("/orgs/acme/memberships/octo", `{"state":"active","role":"admin","user":{"login":"octo","id":1},"organization":{"login":"acme","id":50}}`)
	f.setUp = map[string]bool{fabrikamID: true}
	o.app.App = removedAppHost(t, new(atomic.Bool))
	page := mustGet(t, o, "/w/fabrikam?open=newws")
	wantIn(t, "install first", page, "First, install Mergepace on the GitHub account that holds your code.", "Install on GitHub",
		`href="/organizations/new?empty=1"`)
	if strings.Contains(page, `id="new-org-name"`) {
		t.Fatalf("the panel shows the form with the install first\n%s", page)
	}
}
