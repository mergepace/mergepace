package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/launcher"
)

// wsDecisionsFake is decisionsFake with the decisions of workspaces, as
// store.DB keeps them: the code account at accounts' key is in the
// workspace it names, called names[id].
type wsDecisionsFake struct {
	*decisionsFake
	accounts map[string]string // "host/ownerID" → workspace ID
	names    map[string]string // workspace ID → name
	// full refuses every move with decisions.ErrFull; moves counts the
	// moves made (under mu).
	full  bool
	moves int
}

// MoveDecision is store.DB's: the same row changes place, with its issue,
// who and when, while it stands where it moves from.
func (f *wsDecisionsFake) MoveDecision(_ context.Context, m decisions.Move) (decisions.Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return decisions.Decision{}, f.err
	}
	for i, d := range f.rows {
		here := d.Workspace == "" && d.Repo == m.Repo
		if m.Back {
			here = d.Workspace == m.Workspace
		}
		if d.ID != m.ID || d.Struck != nil || !here {
			continue
		}
		if f.full {
			return decisions.Decision{}, decisions.ErrFull
		}
		d.Repo, d.Workspace = "", m.Workspace
		if m.Back {
			d.Repo, d.Workspace = m.Repo, ""
		}
		f.rows[i] = d
		f.moves++
		return d, nil
	}
	return decisions.Decision{}, decisions.ErrGone
}

func newWSDecisionsFake() *wsDecisionsFake {
	return &wsDecisionsFake{decisionsFake: &decisionsFake{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}},
		accounts: map[string]string{}, names: map[string]string{}}
}

func (f *wsDecisionsFake) StrikeWorkspaceDecision(_ context.Context, ws string, id int64, who string, when time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, d := range f.rows {
		if d.ID == id && d.Workspace != "" && d.Workspace == ws && d.Struck == nil {
			f.rows[i] = d.Strike(who, when)
			return true, nil
		}
	}
	return false, nil
}

func (f *wsDecisionsFake) WorkspaceDecisions(_ context.Context, ws string, limit int) ([]decisions.Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []decisions.Decision
	for i := len(f.rows) - 1; i >= 0 && len(out) < limit; i-- {
		if ws != "" && f.rows[i].Workspace == ws {
			out = append(out, f.rows[i])
		}
	}
	return out, nil
}

func (f *wsDecisionsFake) AccountWorkspaceDecisions(ctx context.Context, host, ownerID string, limit int) (string, []decisions.Decision, error) {
	f.mu.Lock()
	ws := f.accounts[host+"/"+ownerID]
	name := f.names[ws]
	f.mu.Unlock()
	if ws == "" {
		return "", nil, nil
	}
	list, err := f.WorkspaceDecisions(ctx, ws, limit)
	return name, list, err
}

// record saves a decision of the repository (ws "") or of workspace ws.
func (f *wsDecisionsFake) record(t *testing.T, repo, ws, text string, hour int) decisions.Decision {
	t.Helper()
	when := time.Date(2026, 12, 1, hour, 0, 0, 0, time.UTC)
	d, err := decisions.New(repo, 0, text, "octo", when)
	if ws != "" {
		d, err = decisions.NewForWorkspace(ws, text, "octo", when)
	}
	if err != nil {
		t.Fatal(err)
	}
	if d, err = f.SaveDecision(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	return d
}

// blockTexts is a block's decisions as "text" or "text (from)".
func blockTexts(b *decisions.Data) string {
	if b == nil {
		return ""
	}
	var out []string
	for _, d := range b.Decisions {
		if d.From != "" {
			out = append(out, d.Text+" ("+d.From+")")
			continue
		}
		out = append(out, d.Text)
	}
	return strings.Join(out, " | ")
}

// #1547: agents of a repository get its workspace's decisions beside its
// own, once, marked with where they come from. On a repository that isn't
// private, only a caller with write access there gets them, as for the
// workspace's rules; without a caller, none.
func TestWorkspaceDecisionsReachAgents(t *testing.T) {
	t.Parallel()
	const ws = "0192f0a0-0000-7000-8000-0000000000b1"
	setup := func(perm string, private bool) (*Server, *wsDecisionsFake) {
		app, _, _ := rulesLevelsApp(t, perm)
		app.keepRepoFacts("acme/app", private, 5)
		f := newWSDecisionsFake()
		f.accounts["github.com/5"], f.names[ws] = ws, "Acme"
		f.record(t, "acme/app", "", "Use Postgres", 1)
		f.record(t, "", ws, "Dates are UTC", 2)
		f.record(t, "", "0192f0a0-0000-7000-8000-0000000000b2", "Another workspace's", 3)
		app.Launch.Store = f
		return app, f
	}
	ctx := connectorCtx("octo", 1)
	both := "Use Postgres | Dates are UTC (workspace Acme)"

	app, f := setup("read", true)
	b := app.startDecisions(ctx, "acme/app")
	if got := blockTexts(b); got != both || b.Note != decisions.NoteWithWorkspace {
		t.Fatalf("private, reader: %q (%q), want %q", got, b.Note, both)
	}
	// Struck, it goes; only struck ones left, the block is the repository's.
	f.mu.Lock()
	for i, d := range f.rows {
		if d.Workspace == ws {
			f.rows[i] = d.Strike("octo", d.When)
		}
	}
	f.mu.Unlock()
	if b := app.startDecisions(ctx, "acme/app"); blockTexts(b) != "Use Postgres" || b.Note != decisions.Note {
		t.Errorf("struck: %q, want the repository's own", blockTexts(b))
	}

	app, _ = setup("read", false)
	if got := blockTexts(app.startDecisions(ctx, "acme/app")); got != "Use Postgres" {
		t.Errorf("public, reader: %q, want only the repository's", got)
	}
	if got := blockTexts(app.startDecisions(context.Background(), "acme/app")); got != "Use Postgres" {
		t.Errorf("public, no caller: %q, want only the repository's", got)
	}
	app, _ = setup("write", false)
	if got := blockTexts(app.startDecisions(ctx, "acme/app")); got != both {
		t.Errorf("public, writer: %q, want %q", got, both)
	}

	// The account in no workspace, or the owner no longer the saved one:
	// none of the workspace's.
	app, f = setup("read", true)
	f.mu.Lock()
	delete(f.accounts, "github.com/5")
	f.mu.Unlock()
	if got := blockTexts(app.startDecisions(ctx, "acme/app")); got != "Use Postgres" {
		t.Errorf("in no workspace: %q", got)
	}
	app, _ = setup("read", true)
	app.keepRepoFacts("acme/app", true, 6) // the code host names another owner now
	if got := blockTexts(app.startDecisions(ctx, "acme/app")); got != "Use Postgres" {
		t.Errorf("moved to another owner: %q, want only the repository's", got)
	}
}

// wsDecisionSite is the workspace page of FABRIKAM with its decisions kept
// in a wsDecisionsFake and Record it and Strike routed.
func wsDecisionSite(t *testing.T) (*levelPageSite, *wsDecisionsFake) {
	t.Helper()
	o, _ := newOrgPageSite(t, "", nil, nil)
	f := newWSDecisionsFake()
	o.app.Launch.Store = f
	mux, ok := o.h.(*http.ServeMux)
	if !ok {
		t.Fatalf("the site's handler is a %T", o.h)
	}
	workspaceDecisionsRoutes(o.app, mux)
	return o, f
}

// #1547: only people who may change the workspace's rules record or strike
// a decision for it, kept by the workspace's ID; members, access keys and
// an unknown workspace are refused, and nothing is saved.
func TestWorkspaceDecisionRecordAndStrike(t *testing.T) {
	t.Parallel()
	o, f := wsDecisionSite(t)
	code, page := o.post("/w/fabrikam/decisions", form("text", "  Use Postgres, not MySQL  "))
	if code != http.StatusOK || !strings.Contains(page, "Decision recorded for everyone in this workspace.") {
		t.Fatalf("record: %d\n%s", code, page)
	}
	list, _ := f.WorkspaceDecisions(context.Background(), fabrikamID, 10)
	if len(list) != 1 || list[0].Text != "Use Postgres, not MySQL" || list[0].Who != "octo" || list[0].Repo != "" || list[0].Issue != 0 {
		t.Fatalf("saved %+v", list)
	}
	id := list[0].ID

	// Refusals save nothing.
	for name, c := range map[string]struct {
		path string
		vals []string
		prep []func(*http.Request) *http.Request
		want int
	}{
		"empty":             {"/w/fabrikam/decisions", []string{"text", "  "}, nil, http.StatusUnprocessableEntity},
		"too long":          {"/w/fabrikam/decisions", []string{"text", strings.Repeat("a", decisions.MaxText+1)}, nil, http.StatusUnprocessableEntity},
		"an access key":     {"/w/fabrikam/decisions", []string{"text", "Sneaky"}, []func(*http.Request) *http.Request{bearer("shared-token")}, http.StatusForbidden},
		"no such workspace": {"/w/nobody/decisions", []string{"text", "Sneaky"}, nil, http.StatusNotFound},
		"strike, no id":     {"/w/fabrikam/decisions/strike", []string{"id", "x"}, nil, http.StatusBadRequest},
		"strike, unknown":   {"/w/fabrikam/decisions/strike", []string{"id", "999"}, nil, http.StatusConflict},
	} {
		if code, _ := o.post(c.path, form(c.vals...), c.prep...); code != c.want {
			t.Errorf("%s: %d, want %d", name, code, c.want)
		}
	}
	if list, _ := f.WorkspaceDecisions(context.Background(), fabrikamID, 10); len(list) != 1 || list[0].Struck != nil {
		t.Fatalf("after refusals: %+v", list)
	}
	// A repository's decision isn't struck from the workspace's page.
	rd := f.record(t, "acme/app", "", "Repo only", 1)
	if code, _ := o.post("/w/fabrikam/decisions/strike", form("id", itoa64(rd.ID))); code != http.StatusConflict {
		t.Errorf("strike a repository's: %d, want 409", code)
	}

	code, page = o.post("/w/fabrikam/decisions/strike", form("id", itoa64(id)))
	if code != http.StatusOK || !strings.Contains(page, "Marked as no longer true.") {
		t.Fatalf("strike: %d\n%s", code, page)
	}
	if list, _ := f.WorkspaceDecisions(context.Background(), fabrikamID, 10); list[0].Struck == nil || list[0].Struck.Who != "octo" {
		t.Fatalf("not struck: %+v", list)
	}
	if code, _ := o.post("/w/fabrikam/decisions/strike", form("id", itoa64(id))); code != http.StatusConflict {
		t.Errorf("strike twice: %d, want 409", code)
	}
}

// #1547: a member of the workspace's organization who isn't an admin
// may not record or strike one of its decisions: refused, nothing saved.
func TestWorkspaceDecisionMemberRefused(t *testing.T) {
	t.Parallel()
	o, f := wsDecisionSite(t)
	o.role(acmeMember, http.StatusOK)
	o.perm("write")
	d := f.record(t, "", fabrikamID, "Kept", 1)
	if code, page := o.post("/w/fabrikam/decisions", form("text", "Members can't")); code != http.StatusForbidden || !strings.Contains(page, "Nothing was recorded") {
		t.Errorf("member's record: %d\n%s", code, page)
	}
	if code, page := o.post("/w/fabrikam/decisions/strike", form("id", itoa64(d.ID))); code != http.StatusForbidden || !strings.Contains(page, "Nothing was struck") {
		t.Errorf("member's strike: %d\n%s", code, page)
	}
	if list, _ := f.WorkspaceDecisions(context.Background(), fabrikamID, 10); len(list) != 1 || list[0].Struck != nil {
		t.Fatalf("after the member's presses: %+v", list)
	}
}

func itoa64(n int64) string { return strconv.FormatInt(n, 10) }

// #1547: the workspace's Knowledge page has Decisions for everyone under
// For everyone, with how many stand. Its panel asks "What was decided?" and
// lists them, each with Strike posted to the workspace's address; pressed
// in the panel, Record it answers the panel as it is now.
func TestWorkspaceDecisionsPanel(t *testing.T) {
	t.Parallel()
	o, f := wsDecisionSite(t)
	f.record(t, "", fabrikamID, "Dates are UTC", 1)
	f.record(t, "acme/app", "", "Only the repository's", 2)
	struck := f.record(t, "", fabrikamID, "Old and replaced", 3)
	if _, err := f.StrikeWorkspaceDecision(context.Background(), fabrikamID, struck.ID, "octo", struck.When); err != nil {
		t.Fatal(err)
	}

	code, page := o.get("/w/fabrikam/knowledge")
	row := between(page, `id="feature-wsdec"`, "</li>")
	if code != http.StatusOK || !strings.Contains(row, "Decisions for everyone") || !strings.Contains(row, "1 decision<") {
		t.Fatalf("Knowledge: %d, row %q", code, row)
	}

	code, panel := o.getHX("/w/fabrikam/panel/wsdec")
	if code != http.StatusOK {
		t.Fatalf("panel: %d\n%s", code, panel)
	}
	for _, want := range []string{"What was decided?", "Record it", `action="/w/fabrikam/decisions"`, "Dates are UTC", "Old and replaced", `/w/fabrikam/decisions/strike`} {
		if !strings.Contains(panel, want) {
			t.Errorf("panel lacks %q\n%s", want, panel)
		}
	}
	if strings.Contains(panel, "Only the repository's") {
		t.Errorf("panel lists a repository's own decision\n%s", panel)
	}

	code, panel = o.postHX("/w/fabrikam/decisions", form("text", "Use Postgres"))
	if code != http.StatusOK || !strings.Contains(panel, "Decision recorded for everyone in this workspace.") || !strings.Contains(panel, "Use Postgres") || strings.Contains(panel, "<html") {
		t.Fatalf("record in the panel: %d\n%s", code, panel)
	}
	// Refused, the panel says why and keeps what was typed.
	long := strings.Repeat("a", decisions.MaxText+1)
	if _, panel = o.postHX("/w/fabrikam/decisions", form("text", long)); !strings.Contains(panel, long+"</textarea>") || strings.Contains(panel, "Decision recorded") {
		t.Errorf("refused in the panel: what was typed is gone, or it says recorded\n%s", panel)
	}
}

// #1547: a member who may not change the workspace's rules sees its
// decisions, without the form or Strike, and is told who may.
func TestWorkspaceDecisionsPanelMember(t *testing.T) {
	t.Parallel()
	o, f := wsDecisionSite(t)
	o.role(acmeMember, http.StatusOK)
	o.perm("write")
	f.record(t, "", fabrikamID, "Dates are UTC", 1)
	code, panel := o.getHX("/w/fabrikam/panel/wsdec")
	if code != http.StatusOK || !strings.Contains(panel, "Dates are UTC") || !strings.Contains(panel, "can record or strike these.") {
		t.Fatalf("member's panel: %d\n%s", code, panel)
	}
	if strings.Contains(panel, "Record it") || strings.Contains(panel, "No longer true") {
		t.Errorf("member's panel offers Record it or Strike\n%s", panel)
	}
}

// #1547: a sentence typed in the workspace's "What should agents know?" and
// said to be a decision opens the Decisions panel with the text filled in,
// with script and without; nothing is saved until Record it.
func TestWorkspaceKnowledgeBoxOpensDecision(t *testing.T) {
	t.Parallel()
	o, f := wsDecisionSite(t)
	text := "Dates are kept in UTC"
	for _, hx := range []bool{false, true} {
		r := o.signedIn(httptest.NewRequest(http.MethodGet, "/w/fabrikam/knowledge/add?"+url.Values{"text": {text}, "as": {"decision"}}.Encode(), nil))
		if hx {
			r = asHX(r)
		}
		r.Host = "localhost"
		w := httptest.NewRecorder()
		o.h.ServeHTTP(w, r)
		to := w.Header().Get("Location")
		if w.Code != http.StatusSeeOther || !strings.Contains(to, wsDecisionsID) {
			t.Fatalf("hx %v: %d to %q, want the %s panel", hx, w.Code, to, wsDecisionsID)
		}
		get := o.get
		if hx {
			get = o.getHX
		}
		code, page := get(to)
		if code != http.StatusOK || !strings.Contains(page, "What was decided?") || !strings.Contains(page, text+"</textarea>") || !strings.Contains(page, "Record it") {
			t.Errorf("hx %v: %d, the decision panel lacks the typed text\n%s", hx, code, page)
		}
		if list, _ := f.WorkspaceDecisions(context.Background(), fabrikamID, 10); len(list) != 0 {
			t.Fatalf("hx %v: saved before Record it: %+v", hx, list)
		}
	}
}

// #1752: a decision moved from a repository to its workspace reaches the
// agents as the workspace's, marked so, and without the issue number it
// answered in its repository. On a repository that isn't
// private, still only a caller with write access there gets it.
func TestMovedDecisionReachesAgents(t *testing.T) {
	t.Parallel()
	const ws = "0192f0a0-0000-7000-8000-0000000000b1"
	ctx := connectorCtx("octo", 1)
	for _, c := range []struct {
		perm    string
		private bool
		want    string
	}{
		{"read", true, "Dates are UTC (workspace Acme)"},
		{"read", false, ""},
		{"write", false, "Dates are UTC (workspace Acme)"},
	} {
		app, _, _ := rulesLevelsApp(t, c.perm)
		app.keepRepoFacts("acme/app", c.private, 5)
		f := newWSDecisionsFake()
		f.accounts["github.com/5"], f.names[ws] = ws, "Acme"
		d, err := f.SaveDecision(context.Background(), decisions.Decision{Repo: "acme/app", Issue: 4, Text: "Dates are UTC", Who: "alex", When: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.MoveDecision(context.Background(), decisions.Move{ID: d.ID, Repo: "acme/app", Workspace: ws, When: d.When}); err != nil {
			t.Fatal(err)
		}
		app.Launch.Store = f // before the first request
		b := app.startDecisions(ctx, "acme/app")
		if got := blockTexts(b); got != c.want {
			t.Errorf("%s, private %v: %q, want %q", c.perm, c.private, got, c.want)
		}
		if b != nil && b.Decisions[0].Issue != 0 {
			t.Errorf("%s, private %v: given the issue of the repository it came from: %+v", c.perm, c.private, b.Decisions[0])
		}
	}
}
