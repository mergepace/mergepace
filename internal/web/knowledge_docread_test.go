package web

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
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
	for name, why := range map[string]string{"missing": "There is no page at this address.", "private": "it needs a sign-in", "long": "It is longer than 200 KB, so agents would get only the start of it."} {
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
