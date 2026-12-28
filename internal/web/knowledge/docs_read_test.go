package knowledge

import (
	"net/url"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// An address is read for what it is, whatever was picked.
func TestPostedDocReadsTheAddress(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ where, address, source, at, title string }{
		{"git", "https://docs.example.com/handbook", "web", "https://docs.example.com/handbook", "handbook"},
		{WhereAny, "http://docs.example.com/handbook", "web", "https://docs.example.com/handbook", "handbook"},
		{WhereAny, "docs.example.com/handbook", "web", "https://docs.example.com/handbook", "handbook"},
		{"web", "acme/handbook:docs/rules.md", "git", "acme/handbook:docs/rules.md", "rules.md"},
		{WhereAny, "docs/rules.md", "git", "acme/app:docs/rules.md", "rules.md"},
		{WhereAny, "not an address", "git", "not an address", "not an address"},
	} {
		got := PostedDoc(url.Values{WhereField: {c.where}, AddressField: {c.address}}, "acme/app", false)
		if got.Source != c.source || got.Address != c.at || got.Title != c.title {
			t.Errorf("%s as %s: %+v", c.address, c.where, got)
		}
	}
	// Somewhere else, a document keeps a name somebody gave it and all else.
	was := agentrules.Reference{Source: "web", Address: "https://a.example.com/old", Title: "Guide", MustRead: true, Files: []string{"x"}}
	if got := Placed(was, "acme/handbook:docs/rules.md", "acme/app"); got.Source != "git" || got.Title != "Guide" || !got.MustRead || len(got.Files) != 1 {
		t.Errorf("moved: %+v", got)
	}
	skill := agentrules.Reference{Source: "git", Kind: agentrules.KindSkill, Name: "release", Address: "acme/app:a/release"}
	if got := Placed(skill, "acme/app:b/release", "acme/app"); got.Address != "acme/app:b/release" || got.Name != "release" || got.Title != "" {
		t.Errorf("a skill moved: %+v", got)
	}
}

// A document that can't be read comes first, says why, and the page's row
// counts it.
func TestDocsThatCantBeReadComeFirst(t *testing.T) {
	t.Parallel()
	docs := []Doc{{Ref: agentrules.Reference{Title: "Good"}}, {Ref: agentrules.Reference{Title: "New"}, Waiting: true}, {Ref: agentrules.Reference{Title: "Gone"}, Problem: "There is no page at this address."}}
	p := &ui.Panel{}
	Desk{}.Docs(p, docs, 0)
	if r := p.Rows[0]; r.Title != "Gone" || r.Value != "Can't be read" || r.Tone != ui.ToneWarn || len(r.Details) != 1 || p.Rows[1].Title != "Good" || docs[0].Ref.Title != "Good" {
		t.Errorf("rows %+v", p.Rows)
	}
	if v, tone := (DocFacts{Total: 3, Waiting: 1, Unread: 1}).value(); v != "1 can't be read" || tone != ui.ToneWarn {
		t.Errorf("the row says %q %q", v, tone)
	}
}
