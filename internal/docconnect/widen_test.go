package docconnect_test

import (
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/store"
)

func confluenceConn(spaces string) store.Connection {
	return store.Connection{Integration: "confluence", Options: map[string]string{sources.ConfluenceOptionURL: "https://acme.atlassian.net/wiki"},
		Scope: map[string]string{sources.ConfluenceScopeSpaces: spaces}}
}

func TestWideningAddsTheOneEntryTheAddressNeeds(t *testing.T) {
	t.Parallel()
	src := &sources.Confluence{}
	w, ok, err := docconnect.WideningFor(src, confluenceConn("OPS"), "https://acme.atlassian.net/wiki/spaces/ENG/pages/12345/Handbook")
	if err != nil || !ok {
		t.Fatalf("WideningFor = %v, %v; want a widening", ok, err)
	}
	if w.Key != sources.ConfluenceScopeSpaces || w.Entry != "ENG" || w.Scope[sources.ConfluenceScopeSpaces] != "OPS\nENG" {
		t.Errorf("widening = %+v, want the space ENG added after OPS", w)
	}
	if got := w.Looser(); got != "Confluence for this workspace may also read spaces: ENG." {
		t.Errorf("Looser() = %q", got)
	}
	if got := w.Refused(); got != "Confluence can't read this document yet. Ask an admin of the workspace." {
		t.Errorf("Refused() = %q", got)
	}
}

func TestWideningIsNotOfferedWhenItReadsAlready(t *testing.T) {
	t.Parallel()
	_, ok, err := docconnect.WideningFor(&sources.Confluence{}, confluenceConn("ENG"), "ENG:12345")
	if err != nil || ok {
		t.Errorf("WideningFor = %v, %v; want nothing to add", ok, err)
	}
}

func TestWideningRefusesWhatItCantPlace(t *testing.T) {
	t.Parallel()
	// A page number alone names no space (with two listed).
	for _, address := range []string{"12345", "not a page", "https://other.atlassian.net/wiki/spaces/ENG/pages/1/A"} {
		if _, ok, err := docconnect.WideningFor(&sources.Confluence{}, confluenceConn("OPS\nFIN"), address); err == nil || ok {
			t.Errorf("WideningFor(%q) = %v, %v; want it refused", address, ok, err)
		}
	}
}

func TestReadsOfListsEachEntryByTitleWhereKnown(t *testing.T) {
	t.Parallel()
	conn := confluenceConn("ENG\nOPS")
	refs := []agentrules.Reference{
		{Source: "web", Address: "https://example.com/ENG", Title: "Not Confluence"},
		{Source: "confluence", Address: "eng:12345", Title: "Handbook"},
		{Source: "confluence", Address: "ENG:9", Title: "Second"},
	}
	got := docconnect.ReadsOf(&sources.Confluence{}, conn, refs)
	if len(got) != 2 {
		t.Fatalf("ReadsOf = %+v, want two entries", got)
	}
	if got[0].Entry != "ENG" || got[0].Title != "Handbook" || got[0].Line() != "Spaces: ENG" {
		t.Errorf("first = %+v (%q), want ENG titled Handbook", got[0], got[0].Line())
	}
	if got[1].Entry != "OPS" || got[1].Title != "" {
		t.Errorf("second = %+v, want OPS with no title known", got[1])
	}
}

func TestWithoutRemovesOneEntry(t *testing.T) {
	t.Parallel()
	conn := confluenceConn("ENG\nOPS")
	scope, ok := docconnect.Without(&sources.Confluence{}, conn, sources.ConfluenceScopeSpaces, "eng")
	if !ok || scope[sources.ConfluenceScopeSpaces] != "OPS" {
		t.Errorf("Without = %q, %v; want only OPS left", scope[sources.ConfluenceScopeSpaces], ok)
	}
	if conn.Scope[sources.ConfluenceScopeSpaces] != "ENG\nOPS" {
		t.Error("Without changed the connection it was given")
	}
	if _, ok := docconnect.Without(&sources.Confluence{}, conn, "options", "ENG"); ok {
		t.Error("Without removed from a key the Spec has no scope option for")
	}
	if _, ok := docconnect.Without(&sources.Confluence{}, conn, sources.ConfluenceScopeSpaces, "FIN"); ok {
		t.Error("Without said it removed an entry that isn't there")
	}
}

func TestPickInsteadNamesTheChooser(t *testing.T) {
	t.Parallel()
	w := docconnect.Widening{Title: "Google Docs"}
	if got := w.PickInstead("Choose documents in Google"); got != "Google Docs can't read this document yet. A workspace admin can pick it with Choose documents in Google, under the workspace's Knowledge › Documents." {
		t.Errorf("PickInstead = %q", got)
	}
}

func TestWithoutDocumentTakesOffOnlyThatDocument(t *testing.T) {
	t.Parallel()
	eng := agentrules.Reference{Source: "confluence", Address: "https://acme.atlassian.net/wiki/spaces/ENG/pages/1", Title: "Handbook"}
	ops := agentrules.Reference{Source: "confluence", Address: "https://acme.atlassian.net/wiki/spaces/OPS/pages/2"}
	same := agentrules.Reference{Source: " Confluence ", Address: eng.Address + " ", Title: "Another title"}
	if !docconnect.SameDocument(eng, same) {
		t.Fatal("the same source and address, with other case, spaces and title, is the same document")
	}
	if docconnect.SameDocument(eng, ops) || docconnect.SameDocument(eng, agentrules.Reference{Source: "notion", Address: eng.Address}) {
		t.Fatal("another address or another source is another document")
	}
	refs := []agentrules.Reference{eng, ops}
	got := docconnect.WithoutDocument(refs, same)
	if len(got) != 1 || !agentrules.SameReference(got[0], ops) {
		t.Fatalf("WithoutDocument = %+v, want only the other document", got)
	}
	if len(refs) != 2 || refs[0].Title != "Handbook" {
		t.Fatalf("the list given was changed: %+v", refs)
	}
	if got := docconnect.WithoutDocument(nil, eng); len(got) != 0 {
		t.Fatalf("WithoutDocument(nil) = %+v", got)
	}
}
