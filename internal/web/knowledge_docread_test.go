package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/knowledge"
)

const (
	oldPage = "https://docs.example.com/old"
	newPage = "https://docs.example.com/new"
	moved   = "This page moved to " + newPage + " for good. Mergepace never follows a move by itself."
)

// docReads answers the one read of each document by its address.
type docReads map[string]agentrules.Read

func (d docReads) read(_ context.Context, r store.StoredReference) agentrules.Read {
	if got, ok := d[r.Address]; ok {
		return got
	}
	return agentrules.Read{Version: "v1", Text: "Rules"}
}

func docReadSite(t *testing.T) *panelSite {
	t.Helper()
	if sources.MovedTo(moved) != newPage {
		t.Fatalf("no new address in %q", moved)
	}
	p := newPanelSite(t)
	fails := func(why string) agentrules.Read { return agentrules.Read{Err: errors.New(why)} }
	p.app.ReadDoc = docReads{
		"https://docs.example.com/missing": fails("There is no page at this address."),
		"https://docs.example.com/private": fails("The page isn't public: it needs a sign-in, so Mergepace can't read it."),
		"https://docs.example.com/blank":   {Version: "v1", Text: " \n"},
		"https://docs.example.com/long":    {Text: strings.Repeat("a", 100) + "\n\n" + sources.CutNote + "\n"},
		oldPage:                            fails(moved),
	}.read
	return p
}

func (p *panelSite) addDoc(address string) string {
	form := p.form("z_address")
	form.Set("address", address)
	return p.raw(http.MethodPost, "/rules/agent-rules", form)
}

// A document is read once before it is saved. One that can't be read says why
// and is added only when the person says so.
func TestDocumentIsReadBeforeItIsAdded(t *testing.T) {
	t.Parallel()
	for name, why := range map[string]string{"missing": "There is no page at this address.", "private": "it needs a sign-in", "blank": "Mergepace found no text there, so agents would get only its title.", "long": "It is longer than 200 KB, so agents would get only the start of it."} {
		p := docReadSite(t)
		body := p.addDoc("https://docs.example.com/" + name)
		wantIn(t, name, unescaped(body), "Nothing was saved yet. ", why, `value="https://docs.example.com/`+name+`"`, "Add anyway</button>")
		if strings.Contains(body, "Use the new address") || len(agentSaved(t, p.app).AgentReferences) != 0 {
			t.Fatalf("%s: saved, or offers an address it doesn't have\n%s", name, body)
		}
		path, form := panelButton(t, body, "Add anyway")
		wantIn(t, name, unescaped(p.raw(http.MethodPost, path, rawForm(form))), "Saved: “"+name+"” → added")
	}
	p := docReadSite(t)
	wantIn(t, "one that can be read", unescaped(p.addDoc("https://docs.example.com/good")), "Saved: “good” → added")
}

// A link to a file on the code host is saved as that file, a page of an app as
// that app's, and a document listed already says so.
func TestDocumentLinksGoWhereTheyAreRead(t *testing.T) {
	t.Parallel()
	p := docReadSite(t)
	page := "https://app.notion.com/p/Handbook-0123456789abcdef0123456789abcdef"
	p.addDoc(page)
	p.addDoc(p.app.webBase() + "/acme/app/blob/main/docs/rules.md")
	p.addDoc("https://docs.example.com/good")
	var got []string
	for _, r := range agentSaved(t, p.app).AgentReferences {
		got = append(got, r.Ref())
	}
	if want := "notion:" + page + " git:acme/app:docs/rules.md@main web:https://docs.example.com/good"; strings.Join(got, " ") != want {
		t.Fatalf("saved %q, want %q", got, want)
	}
	wantIn(t, "twice", unescaped(p.addDoc("https://docs.example.com/good")), "Agents already get good: it is listed at this repository.")
}

// A document with no text reads "Empty" in the list and says why on its panel.
func TestEmptyDocumentSaysSo(t *testing.T) {
	t.Parallel()
	p := docReadSite(t)
	ref := agentrules.Reference{Source: "web", Address: newPage, Title: "Guide", AddedBy: "1"}
	if _, _, err := p.app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentReferences = []agentrules.Reference{ref} }); err != nil {
		t.Fatal(err)
	}
	p.app.Launch.Store = &fakeRefs{LauncherStore: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, repo: []store.StoredReference{{ID: 7, Reference: ref, Pinned: agentrules.Pinned{Pin: "e3b0c442", State: agentrules.StatePinned}}}}
	list := p.open("docs2")
	wantIn(t, "list", unescaped(list), ">Empty<", "Mergepace found no text in it")
	id := regexp.MustCompile(`/panel/(doc\.[0-9a-f]+)`).FindStringSubmatch(list)[1]
	wantIn(t, "panel", unescaped(p.open(id)), "Mergepace found no text in it")
}

// A page that moved offers its new address with one press, and nothing takes
// it by itself.
func TestDocumentThatMoved(t *testing.T) {
	t.Parallel()
	p := docReadSite(t)
	body := p.addDoc(oldPage)
	wantIn(t, "moved", unescaped(body), "This page moved to "+newPage, "Add anyway</button>")
	if len(agentSaved(t, p.app).AgentReferences) != 0 {
		t.Fatal("the move was followed")
	}
	path, form := panelButton(t, body, "Use the new address")
	wantIn(t, "new address", unescaped(p.raw(http.MethodPost, path, rawForm(form))), "Saved: “new” → added")
	if refs := agentSaved(t, p.app).AgentReferences; len(refs) != 1 || refs[0].Address != newPage {
		t.Fatalf("saved %+v", refs)
	}
}

// A document's address is changed in place: it stays must-read, the checked
// rules that name it follow, nothing is asked, and Undo puts it back.
func TestDocumentAddressInPlace(t *testing.T) {
	t.Parallel()
	p := docReadSite(t)
	ref := agentrules.Reference{Source: "web", Address: oldPage, Title: "Guide", MustRead: true, AddedBy: "1"}
	_, _, err := p.app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.AgentReferences = []agentrules.Reference{ref}
		st.AgentRules = []agentrules.Block{{Title: "Follow the guide", Text: "Follow it.", Principle: agentrules.Principle{CheckedBy: agentrules.ByReviewer, WhenFails: agentrules.Warn, References: []string{ref.Ref()}}}}
	})
	if err != nil {
		t.Fatal(err)
	}
	p.app.Launch.Store = &fakeRefs{LauncherStore: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, repo: []store.StoredReference{{ID: 7, Reference: ref, Pinned: agentrules.Pinned{Problem: "can't read " + ref.Ref() + ": " + moved}}}}

	// Knowledge says it first, and Today once.
	if row := knowledgeRow(knowledgeOf(t, p.c, p.srv.URL), "docs2"); !strings.Contains(row, "1 can't be read") {
		t.Errorf("row %q", row)
	}
	today := liveNow(t, p.app, p.c, p.srv.URL)
	id := regexp.MustCompile(`/panel/(doc\.[0-9a-f]+)`).FindStringSubmatch(p.open("docs2"))[1]
	if n := strings.Count(unescaped(today), "Fix “Guide”: it can't be read"); n != 1 || !strings.Contains(today, "/r/acme/app/knowledge?open="+id) {
		t.Errorf("Today says it %d times\n%s", n, today)
	}

	panel := p.raw(http.MethodGet, "/panel/"+id, nil)
	path, form := panelButton(t, panel, "Use the new address")
	body := unescaped(p.raw(http.MethodPost, path, rawForm(form)))
	wantIn(t, "in place", body, "Saved: “Guide” changed")
	now := agentSaved(t, p.app)
	if r := now.AgentReferences[0]; len(now.AgentReferences) != 1 || r.Address != newPage || r.Title != "Guide" || !r.MustRead || now.AgentRules[0].References[0] != r.Ref() {
		t.Fatalf("saved %+v %+v", now.AgentReferences, now.AgentRules)
	}
	p.press(panelButton(t, body, "Undo"))
	if now = agentSaved(t, p.app); now.AgentReferences[0].Address != oldPage || now.AgentRules[0].References[0] != ref.Ref() {
		t.Fatalf("put back %+v %+v", now.AgentReferences, now.AgentRules)
	}

	// Typed: a refused one keeps what was typed and says why.
	form = p.form(regexp.MustCompile(`/panel/(doc\.[0-9a-f]+)`).FindStringSubmatch(p.open("docs2"))[1])
	form.Set("ref_address.0", "https://docs.example.com/missing")
	body = unescaped(p.raw(http.MethodPost, "/rules/agent-rules", form))
	wantIn(t, "refused", body, "There is no page at this address.", `value="https://docs.example.com/missing"`, "Save anyway</button>")
	form.Set("ref_address.0", "other/handbook:docs/a.md")
	wantIn(t, "another account's", unescaped(p.raw(http.MethodPost, "/rules/agent-rules", form)), "other belongs to another account.")
}

// liveNow is Today's cards once they are read.
func liveNow(t *testing.T, app *Server, c *http.Client, site string) string {
	t.Helper()
	get(t, c, site+"/r/acme/app/live")
	app.WaitLiveReads()
	_, body := get(t, c, site+"/r/acme/app/live")
	return body
}

func unescaped(body string) string {
	return strings.NewReplacer("&#39;", "'", "&#34;", `"`, "&amp;", "&").Replace(body)
}

// Pages ticked in the picker are read before they are saved, as one whose
// address is pasted is: those that can't be are named, with a way to add the
// others alone, and each gets its own title.
func TestPickedPagesAreReadBeforeTheyAreAdded(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.ReadDoc = docReads{
		"ENG:7": {Version: "1", Title: "Runbook", Text: "Call Ann."},
		"ENG:8": {Err: errors.New("Confluence has no page 8 in the space ENG that the token can see.")},
	}.read
	form := url.Values{"action": {"add_docs"}, "v": {agentRulesVersion(agentSaved(t, p.app))}, "pick": {"page confluence ENG:7", "page confluence ENG:8\tHolidays", "document acme/app:docs/a.md"}}
	body := p.raw(http.MethodPost, "/rules/agent-rules", form)
	wantIn(t, "one can't", unescaped(body), "Nothing was saved yet. Holidays: Confluence has no page 8", "Add the 2 others</button>", "Add anyway</button>")
	if refs := agentSaved(t, p.app).AgentReferences; len(refs) != 0 {
		t.Fatalf("saved %+v", refs)
	}
	path, rest := panelButton(t, body, "Add the 2 others")
	wantIn(t, "the others", p.raw(http.MethodPost, path, rawForm(rest)), "Saved:")
	if refs := agentSaved(t, p.app).AgentReferences; len(refs) != 2 || refs[0].Title != "Runbook" {
		t.Errorf("saved %+v", refs)
	}
}

// Read it again now reads the saved document at once and says what came of
// it, beside the text agents get; only for someone who may change it.
func TestReadADocumentAgainNow(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	page := agentrules.Reference{Source: "web", Address: "https://docs.example.com/guide", Title: "Guide"}
	form := url.Values{"action": {"add_doc"}, "v": {agentRulesVersion(agentSaved(t, p.app))}, "address": {page.Address}, "where": {"any"}}
	wantIn(t, "added", p.raw(http.MethodPost, "/rules/agent-rules", form), "Saved:")
	ref := agentSaved(t, p.app).AgentReferences[0]
	saved := store.StoredReference{ID: 7, Reference: ref, LastGood: p.app.Now(), Pinned: agentrules.Pinned{Pin: "v1", PinnedText: "The old <b>text</b>", State: agentrules.StatePinned}}
	p.app.Launch.Store = &fakeRefs{repo: []store.StoredReference{saved}}
	now, asked := saved, []int64{}
	now.Pin = "v2"
	p.app.ReadAgain = func(_ context.Context, id int64) (store.StoredReference, bool, error) {
		asked = append(asked, id)
		return now, true, nil
	}
	id := knowledge.DocKey(ref)
	wantIn(t, "panel", unescaped(p.open(id)), "Read it again now</button>", "See the text agents get", "The old <b>text</b>")
	again := url.Values{"action": {agentRulesReadAgain}, "doc": {"7"}, "doc_at": {"0"}}
	wantIn(t, "again", unescaped(p.raw(http.MethodPost, "/rules/agent-rules", again)), "agents get the new text now.")
	now.Problem = "the page answered 503."
	wantIn(t, "still down", unescaped(p.raw(http.MethodPost, "/rules/agent-rules", again)), "still can't be read.")
	again.Set("doc", "8")
	wantIn(t, "another one", unescaped(p.raw(http.MethodPost, "/rules/agent-rules", again)), "isn't listed any more")
	p.setPerm("write")
	again.Set("doc", "7")
	p.raw(http.MethodPost, "/rules/agent-rules", again)
	if len(asked) != 2 {
		t.Errorf("read %v", asked)
	}
}

// Pages of one connected app that can't be read are one item in Needs you
// (#1857): one page alone and a page read with no app stay as they are.
func TestUnreadPagesOfOneAppAreOneItem(t *testing.T) {
	t.Parallel()
	page := func(title, source, why string, must bool) unreadRef {
		return unreadRef{Title: title, Own: true, Source: source, Why: why, Must: must}
	}
	const gone = "The sign-in was taken away."
	one := []unreadRef{page("A", "confluence", gone, false), page("B", "confluence", gone, true), page("C", "web", "No page here.", false)}
	rows := unreadRows(one, "acme/app")
	if len(rows) != 2 {
		t.Fatalf("%d rows, want the app's pages as one plus the web page: %+v", len(rows), rows)
	}
	g := rows[0]
	if g.Title != "Fix Confluence: 2 pages can't be read" || g.Line != gone || g.Pill.Text != "Must read" || len(g.Details) != 2 || !strings.Contains(g.Action.Href, "docs2") {
		t.Errorf("group row %+v", g)
	}
	if !strings.HasPrefix(rows[1].Title, "Fix “C”") {
		t.Errorf("the page with no app changed: %+v", rows[1])
	}
	if got := unreadRows(one[:1], "acme/app"); len(got) != 1 || !strings.HasPrefix(got[0].Title, "Fix “A”") {
		t.Errorf("one page alone changed: %+v", got)
	}
	mixed := unreadRows([]unreadRef{page("A", "confluence", "x", false), page("B", "confluence", "y", false)}, "acme/app")
	if len(mixed) != 1 || mixed[0].Line != "They fail for different reasons." || mixed[0].Details[1] != "“B”: y" || mixed[0].Pill.Text != "Document" {
		t.Errorf("different reasons: %+v", mixed)
	}
	var many []unreadRef
	for i := range 12 {
		many = append(many, page(fmt.Sprint("P", i), "confluence", gone, false))
	}
	if r := unreadRows(many, "acme/app")[0]; len(r.Details) != unreadGroupMax+1 || r.Details[unreadGroupMax] != "And 2 more." {
		t.Errorf("cap: %+v", r.Details)
	}
}
