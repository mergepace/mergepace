package web

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// levelDocsPanel is the documents panel of acme's own rules.
const levelDocsPanel = "/w/acme/knowledge?open=docs2"

// confluenceConnected is a Confluence fake that answers with serve, and a
// workspace connection to it for levelID that reads space ENG and serves
// mayServe (none: only the workspace's own rules); calls counts what the
// fake was asked.
func confluenceConnected(t *testing.T, levelID string, mayServe []string, serve http.HandlerFunc) (fake *integrationtest.Fake, conns *fakeConnections, sealer *secret.Sealer, calls func() int) {
	t.Helper()
	var mu sync.Mutex
	n := 0
	fake = integrationtest.Start(t, (&sources.Confluence{}).Spec())
	fake.Serve(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		mu.Unlock()
		serve(w, r)
	})
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	opened, _ := json.Marshal(map[string]string{"token": fake.Secret})
	conns = &fakeConnections{rows: map[string]store.Connection{"c-1": {ID: "c-1", Level: "org", LevelID: levelID, Integration: "confluence",
		Options: map[string]string{"url": fake.URL + "/wiki"}, Scope: map[string]string{"spaces": "ENG"}, Audience: store.ConnectionAudienceAdmins,
		MayServe: mayServe, SealedSecret: sealer.Seal("c-1", string(opened))}}}
	return fake, conns, sealer, func() int { mu.Lock(); defer mu.Unlock(); return n }
}

// levelPagesSite is the workspace page site with acme's own Confluence
// connected (no repository named), on a fake that answers with serve; its
// log goes to the buffer returned, and calls counts what the app was asked.
func levelPagesSite(t *testing.T, serve http.HandlerFunc) (o *levelPageSite, conns *fakeConnections, log *lockedBuffer, calls func() int) {
	t.Helper()
	o = newLevelPageSite(t)
	fake, conns, sealer, calls := confluenceConnected(t, apiOrg.ID, nil, serve)
	log = &lockedBuffer{}
	settleBackground(t, o.app)
	o.app.Connections, o.app.Launch.Sealer, o.app.pageClient = conns, sealer, fake.Client
	o.app.Launch.Store = &refsDB{}
	o.app.Log = slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return o, conns, log, calls
}

// confluenceAnswer answers a search with the page "Runbook" in ENG, and one
// the answer says is in HR, which the connection may not read.
func confluenceAnswer(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{
		map[string]any{"id": "7", "title": "Runbook", "space": map[string]any{"key": "ENG"}},
		map[string]any{"id": "9", "title": "Salaries", "space": map[string]any{"key": "HR"}}}})
}

// The workspace's own documents panel offers its connected apps and lists
// their pages by title with the same find box as a repository's, through
// the workspace's own connection; a ticked page is saved as a pasted link
// to it is, and its title is never saved or logged.
func TestLevelPickPages(t *testing.T) {
	t.Parallel()
	o, _, log, calls := levelPagesSite(t, confluenceAnswer)
	_, page := o.get(levelDocsPanel)
	wantIn(t, "panel", page, "Add from your apps", "Where is it?", `<option value="app:confluence" selected>Confluence</option>`, `value="app:notion"`,
		"Find a page", `id="docpick-search"`, "Reading the pages of Confluence.", `hx-get="/w/acme/knowledge/pages?find=&in=app%3Aconfluence&read=1"`,
		"Paste an address", `id="new_ref_address"`)
	wantNotIn(t, "panel", page, "Runbook", "Repositories")
	if n := calls(); n != 0 {
		t.Fatalf("the panel asked the app %d times", n)
	}
	code, list := o.getHX("/w/acme/knowledge/pages?in=app:confluence&find=run")
	if code != http.StatusOK {
		t.Fatalf("list: %d\n%s", code, list)
	}
	wantIn(t, "list", list, "Runbook", "value=\"page confluence ENG:7\tRunbook\"", "1 found.")
	wantNotIn(t, "list", list, "Salaries", "HR:9")
	if n := calls(); n != 1 {
		t.Fatalf("%d calls for one search, want 1", n)
	}

	// Nothing ticked, or only files, saves nothing.
	_, page = o.post("/w/acme/rules", url.Values{"setting": {"agent_rules"}, "action": {"add_docs"}, "v": {"0"}, "rv": {"0"}, "pick": {"document acme/app:docs/a.md"}})
	if len(o.fl.savesMade()) != 0 || !strings.Contains(page, "Nothing was saved. Tick a page first.") {
		t.Errorf("a file was added, or no answer:\n%s", agentRulesFold(t, page))
	}
	form := url.Values{"setting": {"agent_rules"}, "action": {"add_docs"}, "v": {"0"}, "rv": {"0"}, "in": {"app:confluence"},
		"pick": {"page confluence ENG:7", "document acme/app:docs/a.md", "skill acme/app:skills/x"}}
	code, page = o.post("/w/acme/rules", form)
	saves := o.fl.savesMade()
	if code != http.StatusOK || len(saves) != 1 || len(saves[0].changes) != 1 || saves[0].changes[0].Setting != levels.References {
		t.Fatalf("add: %d, %+v\n%s", code, saves, page)
	}
	refs, _ := saves[0].changes[0].Value.([]agentrules.Reference)
	if len(refs) != 1 || refs[0].Source != "confluence" || refs[0].Address != "ENG:7" || refs[0].AddedBy != "1" || strings.Contains(refs[0].Title, "Runbook") {
		t.Fatalf("saved %+v; want only the page, by its address", refs)
	}
	wantIn(t, "added", page, "Saved.", `name="ref_title.0"`, "Not read yet.")
	if strings.Contains(log.String(), "Runbook") {
		t.Errorf("a listed title was logged:\n%s", log)
	}

	// What agents get now says so.
	o.fl.put(apiOrg, levels.References, levels.Entry{Value: refs})
	_, list = o.getHX("/w/acme/knowledge/pages?in=app:confluence")
	wantIn(t, "again", list, "Runbook", "Added")

}

// The panel shows at once when the app never answers: the list is asked
// for behind it.
func TestLevelPickPagesAppNeverAnswers(t *testing.T) {
	t.Parallel()
	o, _, _, calls := levelPagesSite(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	code, page := o.get(levelDocsPanel)
	if code != http.StatusOK {
		t.Fatalf("panel: %d", code)
	}
	wantIn(t, "panel", page, "Add from your apps", "Reading the pages of Confluence.", `hx-trigger="load"`)
	if n := calls(); n != 0 {
		t.Errorf("the panel asked the app %d times", n)
	}
}

// An app with no connection for the workspace offers Connect in a new tab
// and reads again on coming back, asking the app nothing; a connection gone
// meanwhile keeps what is ticked.
func TestLevelPickPagesNotConnected(t *testing.T) {
	t.Parallel()
	o, conns, _, calls := levelPagesSite(t, confluenceAnswer)
	_, list := o.getHX("/w/acme/knowledge/pages?in=app:notion")
	wantIn(t, "notion", list, "Notion isn't connected for this workspace.", `href="/w/acme/knowledge?open=d6&connect=notion" target="_blank"`, `hx-trigger="focus from:window"`)
	_, page := o.get("/w/acme/knowledge?open=docs2&in=app:notion")
	wantIn(t, "panel", page, `<option value="app:notion" selected>`, "Notion isn't connected for this workspace.")
	conns.mu.Lock()
	conns.rows = nil
	conns.mu.Unlock()
	_, list = o.getHX("/w/acme/knowledge/pages?in=app:confluence&pick=page+confluence+ENG:7")
	wantIn(t, "gone", list, "Confluence isn't connected for this workspace.", `value="page confluence ENG:7" checked`)
	if n := calls(); n != 0 {
		t.Errorf("%d calls to an app that may not be read", n)
	}
}

// Only someone who may change the workspace's rules can list pages: anyone
// else gets no title, and no picker.
func TestLevelPickPagesOnlyForAdmins(t *testing.T) {
	t.Parallel()
	o, _, _, calls := levelPagesSite(t, confluenceAnswer)
	o.role(acmeMember, http.StatusOK)
	code, list := o.getHX("/w/acme/knowledge/pages?in=app:confluence")
	if code != http.StatusForbidden || strings.Contains(list, "Runbook") {
		t.Fatalf("a member listed: %d\n%s", code, list)
	}
	_, page := o.get(levelDocsPanel)
	wantNotIn(t, "member", page, "Add from your apps", "docpick")
	if n := calls(); n != 0 {
		t.Errorf("%d calls for someone who may not list", n)
	}
	// Without script the list is the page itself.
	code, _ = o.get("/w/acme/knowledge/pages?in=app:confluence")
	if code != http.StatusSeeOther {
		t.Errorf("without htmx: %d, want a redirect to the page", code)
	}
}
