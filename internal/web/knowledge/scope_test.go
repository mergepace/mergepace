package knowledge

import (
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/web/ui"
)

var acme = Scope{Repo: "acme/api", Workspace: "acme", All: true, Who: "an owner of acme", Reach: 12, Public: 3}

// This repository is picked first; everyone is offered with how many
// repositories it reaches and what the public ones don't get.
func TestScopeGroup(t *testing.T) {
	t.Parallel()
	g, ok := acme.Group(ScopeDoc, "")
	if !ok || g.Name != ScopeField || len(g.Items) != 2 {
		t.Fatalf("got %+v, %v", g, ok)
	}
	if here, all := g.Items[0], g.Items[1]; here.Title != "Only acme/api" || !here.On || all.Title != "Everyone in acme" || all.On {
		t.Fatalf("got %+v", g.Items)
	}
	if got := g.Items[1].Line; got != "12 repositories. The 3 public ones don't get a file of a private repository, or a page of a connected app." {
		t.Fatalf("doc line: %q", got)
	}
	g, _ = acme.Group(ScopeRule, ScopeAll)
	if !g.Items[1].On || g.Items[0].On || g.Items[1].Line != "12 repositories. On the 3 public ones, only people and agents with write access get it." {
		t.Fatalf("rule: %+v", g.Items)
	}
}

// Someone who may not change what everyone gets is offered nothing to
// pick: one line says who can. Nothing is asked outside a workspace, or in
// a workspace of one.
func TestScopeOnly(t *testing.T) {
	t.Parallel()
	member := acme
	member.All = false
	if _, ok := member.Group(ScopeRule, ScopeAll); ok {
		t.Fatal("a member was offered everyone")
	}
	var p ui.Panel
	member.Ask(&p, ScopeRule, "")
	if len(p.Groups) != 0 || p.Cost != "Only acme/api gets it. To give it to everyone in acme, ask an owner of acme." {
		t.Fatalf("got %+v", p)
	}
	for _, s := range []Scope{{Repo: "acme/api", All: true}, {Repo: "acme/api", Workspace: "acme", All: true, Reach: 1}} {
		var p ui.Panel
		s.Ask(&p, ScopeRule, "")
		if len(p.Groups) != 0 || p.Cost != "" || s.Move("x", "/m") != nil {
			t.Fatalf("%+v asked: %+v", s, p)
		}
	}
	if acme.Move("Small PRs", "/m") == nil || member.Move("Small PRs", "/m") != nil {
		t.Fatal("move offered wrongly")
	}
}

// How many repositories are reached, from what is kept; an unknown number
// isn't said.
func TestScopeReaches(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		s    Scope
		kind string
		want string
	}{
		{Scope{Workspace: "acme"}, ScopeRule, "Every repository in acme."},
		{Scope{Workspace: "acme", Reach: 4}, ScopeDoc, "4 repositories."},
		{Scope{Workspace: "acme", Reach: 2, Public: 2}, ScopeDoc, "2 repositories. They are public, so they don't get a file of a private repository, or a page of a connected app."},
		{Scope{Workspace: "acme", Reach: 2, Public: 2}, ScopeDecision, "2 repositories. They are public, so only people and agents with write access get it."},
	} {
		if got := c.s.Reaches(c.kind); got != c.want {
			t.Errorf("%+v %s: got %q, want %q", c.s, c.kind, got, c.want)
		}
	}
}

// Everyone is saved only where it was offered; an answer of another kind
// is refused (fail closed).
func TestScopeForAll(t *testing.T) {
	t.Parallel()
	member := acme
	member.All = false
	for _, c := range []struct {
		s           Scope
		who         string
		all, wantOK bool
	}{
		{acme, "", false, true}, {acme, ScopeHere, false, true}, {acme, ScopeAll, true, true}, {acme, "org", false, false},
		{member, ScopeAll, true, false}, {Scope{Repo: "acme/api"}, ScopeAll, true, false},
	} {
		all, ok := c.s.ForAll(url.Values{ScopeField: {c.who}})
		if all != c.all || ok != c.wantOK {
			t.Errorf("%q for %+v: got %v %v", c.who, c.s, all, ok)
		}
	}
}

// Add asks who gets it; for everyone, a rule to check is told, and checking
// it in this repository only is one press away.
func TestAddAsksWhoGetsIt(t *testing.T) {
	t.Parallel()
	d := Desk{Base: "/r/acme/api", May: true, Scope: acme}
	var p ui.Panel
	d.Add(&p)
	if len(p.Groups) != 3 || p.Groups[2].Name != ScopeField {
		t.Fatalf("groups: %+v", p.Groups)
	}
	d.Posted = url.Values{WordsField: {"Every change comes with a test."}, CheckField: {"yes"}, ScopeField: {ScopeAll}}
	p = ui.Panel{}
	d.Add(&p)
	if p.Save == nil || p.Save.Label != "Tell everyone in acme" || field(&p, CheckField) != "no" || field(&p, ScopeField) != ScopeAll {
		t.Fatalf("save: %+v", p.Save)
	}
	if p.Second == nil || p.Second.Label != "Check it in acme/api only" || !strings.Contains(p.About, "one repository at a time") {
		t.Fatalf("second: %+v, %q", p.Second, p.About)
	}
}

// The panel of one of the repository's own told rules, documents or
// skills offers to give it to everyone, with what the move compares with.
func TestMoveOffered(t *testing.T) {
	t.Parallel()
	d := Desk{At: at, Base: "/r/acme/api", May: true, Scope: acme, MovePrint: "fp1", MoveLevel: "3-4"}
	b := agentrules.Block{Title: "Small PRs", Text: "Keep them small."}
	var p ui.Panel
	d.Show(&p, Own([]agentrules.Block{b}, "")[0])
	if len(p.Ways) != 1 || p.Ways[0].Post != "/r/acme/api"+MovePath || p.Ways[0].Label != "Give it to everyone in acme" {
		t.Fatalf("ways: %+v", p.Ways)
	}
	got := map[string]string{}
	for _, f := range p.Ways[0].Fields {
		got[f.Name] = f.Value
	}
	if got[MoveKind] != ScopeRule || got[MoveKey] != Print(b) || got[MovePrint] != "fp1" || got[MoveLevel] != "3-4" {
		t.Fatalf("fields: %v", got)
	}
	ref := agentrules.Reference{Source: "web", Address: "https://x.example/a", Title: "A"}
	p = ui.Panel{}
	d.Doc(&p, Doc{ID: DocKey(ref), Ref: ref})
	if len(p.Ways) != 1 || p.Ways[0].Fields[1].Value != Print(ref.Key()) {
		t.Fatalf("doc ways: %+v", p.Ways)
	}
	p = ui.Panel{}
	d.Show(&p, Rule{ID: "rule.x", Block: b, From: "the workspace"})
	if len(p.Ways) != 0 {
		t.Fatal("a rule from above offered a move")
	}
}

func sameTitle() Same {
	return Same{Rule: func(a, b agentrules.Block) bool { return a.Title == b.Title },
		Ref: func(a, b agentrules.Reference) bool { return a.Address == b.Address }}
}

// A move takes it out of one side and puts it on the other once; back is
// the other way; something that isn't there any more isn't moved.
func TestPlanMove(t *testing.T) {
	t.Parallel()
	small := agentrules.Block{Title: "Small PRs", Text: "Keep them small."}
	other := agentrules.Block{Title: "Other", Text: "Other."}
	doc := agentrules.Reference{Source: "web", Address: "https://x.example/a", Title: "A", AddedBy: "7"}
	l := Lists{HereRules: []agentrules.Block{other, small}, HereRefs: []agentrules.Reference{doc}}
	m, ok := PlanMove(l, ScopeRule, Print(small), false, "1", sameTitle())
	if !ok || len(m.HereRules) != 1 || m.HereRules[0].Title != "Other" || len(m.AllRules) != 1 || m.AllRules[0].Title != "Small PRs" || m.Noun() != "the rule “Small PRs”" {
		t.Fatalf("up: %+v", m)
	}
	if len(l.HereRules) != 2 {
		t.Fatal("the lists read were changed")
	}
	back, ok := PlanMove(m.Lists, ScopeRule, m.Key(), true, "1", sameTitle())
	if !ok || len(back.HereRules) != 2 || len(back.AllRules) != 0 {
		t.Fatalf("back: %+v", back)
	}
	m, ok = PlanMove(l, ScopeDoc, Print(doc.Key()), false, "1", sameTitle())
	if !ok || len(m.HereRefs) != 0 || len(m.AllRefs) != 1 || m.AllRefs[0].AddedBy != "" {
		t.Fatalf("doc up: %+v", m)
	}
	if back, _ = PlanMove(m.Lists, ScopeDoc, m.Key(), true, "1", sameTitle()); len(back.HereRefs) != 1 || back.HereRefs[0].AddedBy != "1" {
		t.Fatalf("doc back: %+v", back)
	}
	had := Lists{HereRules: []agentrules.Block{small}, AllRules: []agentrules.Block{small}}
	if m, _ = PlanMove(had, ScopeRule, Print(small), false, "1", sameTitle()); len(m.AllRules) != 1 || len(m.HereRules) != 0 {
		t.Fatalf("a second copy: %+v", m)
	}
	for _, c := range []struct{ kind, key string }{{ScopeRule, "gone"}, {ScopeDoc, "gone"}, {"checked", Print(small)}} {
		if _, ok := PlanMove(l, c.kind, c.key, false, "1", sameTitle()); ok {
			t.Errorf("%s %s moved", c.kind, c.key)
		}
	}
	checked := agentrules.Block{Title: "Checked", Principle: agentrules.Principle{ID: "p1", CheckedBy: agentrules.ByRule}}
	if _, ok := PlanMove(Lists{HereRules: []agentrules.Block{checked}}, ScopeRule, Print(checked), false, "1", sameTitle()); ok {
		t.Fatal("a checked rule moved")
	}
}

// The picker asks too, or says who can.
func TestAskPick(t *testing.T) {
	t.Parallel()
	if v := acme.AskPick(Pick{Page: "/x"}, ""); v.Who == nil || v.Only != "" || v.Page != "/x" {
		t.Fatalf("got %+v", v)
	}
	member := acme
	member.All = false
	if v := member.AskPick(Pick{}, ""); v.Who != nil || !strings.HasPrefix(v.Only, "Only acme/api gets it.") {
		t.Fatalf("got %+v", v)
	}
}
