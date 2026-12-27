package sourcetest_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agentrules/sources/jira"
	"github.com/mergepace/mergepace/internal/agentrules/sources/sourcetest"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
)

// notes is a made-up doc source that passes the suite: copy it. It reads a
// plain-text note at an address of the form notes://<name> from the fake.
type notes struct {
	client *integration.Client
	base   string
}

func (*notes) Name() string { return "notes" }
func (*notes) Spec() integration.Spec {
	return integration.Spec{Name: "notes", Title: "Notes", Area: integration.AreaDocSource, Docs: "docs/doc-sources/notes.md"}
}
func (*notes) Changes() sources.Changes { return sources.ChangesEvent }
func (*notes) Check(address string) error {
	if !strings.HasPrefix(address, "notes://") || len(address) == len("notes://") {
		return errors.New("That isn't a note address. Use one like notes://handbook.")
	}
	return nil
}
func (n *notes) Read(ctx context.Context, address string) (sources.Doc, error) {
	if err := n.Check(address); err != nil {
		return sources.Doc{}, err
	}
	resp, err := n.client.Do(ctx, integration.Request{URL: n.base + "/" + strings.TrimPrefix(address, "notes://")})
	if err != nil {
		return sources.Doc{}, err
	}
	if resp.Status != 200 {
		return sources.Doc{}, errors.New("The notes service didn't give that note. Check the address.")
	}
	return sources.Doc{Title: "A note", Text: string(resp.Body)}, nil
}

func TestMadeUpSourcePasses(t *testing.T) {
	t.Parallel()
	sourcetest.Run(t, sourcetest.Fixture{
		Bad: []string{"", "notes://", "https://example.com/a"},
		New: func(t *testing.T, f *integrationtest.Fake) sourcetest.Setup {
			return sourcetest.Setup{
				Source:  &notes{client: f.Client, base: f.URL},
				Address: "notes://handbook?m=" + f.Marker,
				Render:  func(text string) (string, []byte) { return "text/plain", []byte(text) },
			}
		},
	})
}

// Each source that reads through a connection places the one entry "Let it
// read this document" adds, from the address alone (#1259).
func TestEachSourcePlacesItsEntry(t *testing.T) {
	t.Parallel()
	const page = "0123456789abcdef0123456789abcdef"
	const pageID = "01234567-89ab-cdef-0123-456789abcdef"
	const doc = "1AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"
	cf := integration.Connection{Options: map[string]string{sources.ConfluenceOptionURL: "https://acme.atlassian.net/wiki"}, Scope: map[string]string{sources.ConfluenceScopeSpaces: "OPS"}}
	jc := integration.Connection{Options: map[string]string{jira.OptURL: "https://acme.atlassian.net", jira.OptEmail: "bot@example.com"}, Scope: map[string]string{jira.ScopeKey: "OPS"}}
	none := integration.Connection{}
	for _, tc := range []struct {
		name     string
		src      sources.Through
		cases    []sourcetest.Widening
		unplaced []sourcetest.Widening
	}{
		{"confluence", &sources.Confluence{},
			[]sourcetest.Widening{
				{Conn: cf, Address: "https://acme.atlassian.net/wiki/spaces/ENG/pages/12345/Handbook", Key: sources.ConfluenceScopeSpaces, Entry: "ENG"},
				{Conn: cf, Address: "ENG:12345+", Key: sources.ConfluenceScopeSpaces, Entry: "ENG"},
			},
			[]sourcetest.Widening{
				{Conn: cf, Address: "12345"}, // no space named
				{Conn: cf, Address: "https://other.atlassian.net/wiki/spaces/ENG/pages/1/A"},
				{Conn: none, Address: "ENG:12345"}, // no Confluence address saved
			}},
		{"jira", &jira.Jira{},
			[]sourcetest.Widening{{Conn: jc, Address: "MOB-123", Key: jira.ScopeKey, Entry: "MOB"}},
			[]sourcetest.Widening{{Conn: jc, Address: "not an issue"}, {Conn: none, Address: "MOB-1"}}},
		{"notion", &sources.Notion{},
			[]sourcetest.Widening{
				{Conn: none, Address: "https://www.notion.so/Handbook-" + page, Key: sources.NotionScopePages, Entry: pageID},
				{Conn: none, Address: "https://www.notion.so/Handbook-" + page + "+", Key: sources.NotionScopePages, Entry: pageID},
			},
			[]sourcetest.Widening{{Conn: none, Address: "https://example.com/page"}}},
		{"googledocs", &sources.GoogleDocs{},
			[]sourcetest.Widening{{Conn: none, Address: "https://docs.google.com/document/d/" + doc + "/edit", Key: sources.GoogleDocsScope, Entry: doc}},
			[]sourcetest.Widening{{Conn: none, Address: "https://docs.google.com/spreadsheets/d/" + doc + "/edit"}}},
		{"sharepoint", &sources.SharePoint{},
			[]sourcetest.Widening{{Conn: none, Address: "https://contoso.sharepoint.com/sites/Handbook/Shared%20Documents/Rules.docx", Key: "sites", Entry: "contoso.sharepoint.com/sites/handbook"}},
			[]sourcetest.Widening{{Conn: none, Address: "https://1drv.ms/w/s!abc"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sourcetest.Widen(t, tc.src, tc.cases, tc.unplaced)
		})
	}
}

// Every source that reads through a connection is in the test above.
func TestEveryConnectedSourceIsWidenTested(t *testing.T) {
	t.Parallel()
	tested := map[string]bool{"confluence": true, "jira-docs": true, "notion": true, "googledocs": true, "sharepoint": true}
	for _, src := range sources.Default.All() {
		if _, ok := sources.ThroughOf(src); ok && !tested[src.Name()] {
			t.Errorf("%s reads through a connection: add it to TestEachSourcePlacesItsEntry", src.Name())
		}
	}
}
