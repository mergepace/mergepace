package sources_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
)

// cfCloud plays Confluence Cloud as it is now: the older paths are gone for
// good (410). Space 77 is ENG, whose start page is 7; 88 is HR.
type cfCloud struct {
	mu    sync.Mutex
	paths []string
	kids  []map[string]any
}

func (c *cfCloud) handler(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	c.paths = append(c.paths, r.URL.RequestURI())
	c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	path, newer := strings.CutPrefix(r.URL.Path, "/wiki/api/v2/")
	id := strings.TrimPrefix(path, "pages/")
	switch {
	case !newer || !strings.HasPrefix(r.Header.Get("Authorization"), "Basic "):
		w.WriteHeader(http.StatusGone)
	case path == "spaces" && r.URL.Query().Get("keys") == "ENG":
		w.Write([]byte(`{"results":[{"id":"77","key":"ENG","homepageId":"7"}]}`))
	case path == "spaces":
		w.Write([]byte(`{"results":[]}`))
	case id == "7/direct-children":
		json.NewEncoder(w).Encode(map[string]any{"results": c.kids})
	case r.URL.Query().Get("body-format") != "export_view":
		w.WriteHeader(http.StatusBadRequest)
	case id == "7":
		json.NewEncoder(w).Encode(cfCloudJSON("7", "Start", "77", 3, "<p>Top.</p>"))
	case id == "9":
		json.NewEncoder(w).Encode(cfCloudJSON("9", "Payroll", "88", 1, "<p>secret pay</p>"))
	case id == "98319":
		json.NewEncoder(w).Encode(cfCloudJSON("98319", "Short", "77", 2, "<p>By a short link.</p>"))
	default:
		n, _ := strconv.Atoi(id)
		if n < 100 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		json.NewEncoder(w).Encode(cfCloudJSON(id, "Child "+id, "77", 1, "<p>Text "+id+".</p>"))
	}
}

func cfCloudSetup(t *testing.T, spaces string) (*sources.Confluence, *cfCloud, integration.Connection) {
	t.Helper()
	f := integrationtest.Start(t, (&sources.Confluence{}).Spec())
	s := &cfCloud{}
	f.Serve(s.handler)
	conn := integration.Connection{Options: map[string]string{"url": f.URL + "/wiki", "email": "me@example.com"},
		Scope: map[string]string{"spaces": spaces}, Secrets: map[string]string{"token": f.Secret}}
	return &sources.Confluence{Client: f.Client, Connection: func(context.Context) (integration.Connection, error) { return conn, nil }}, s, conn
}

// Atlassian took the older paths away: a Cloud page is read through the newer
// ones, by any address people copy, within the scope check.
func TestConfluenceCloudReads(t *testing.T) {
	t.Parallel()
	c, _, conn := cfCloudSetup(t, "ENG")
	base := conn.Options["url"]
	ctx := integration.WithGuard(context.Background(), &integration.Guard{Spec: c.Spec(), Scope: conn.Scope, Test: true})
	for address, want := range map[string]string{
		"ENG:7":                                    "Start|Top.|3",
		base + "/spaces/ENG/pages/7/Start":         "Start|Top.|3",
		base + "/spaces/ENG/pages/edit-v2/7":       "Start|Top.|3",
		base + "/spaces/ENG/overview":              "Start|Top.|3",
		base + "/spaces/ENG":                       "Start|Top.|3",
		base + "/spaces/ENG/overview?homepageId=7": "Start|Top.|3",
		base + "/x/D4AB":                           "Short|By a short link.|2",
	} {
		doc, err := sources.Fetch(ctx, c, address)
		if got := doc.Title + "|" + doc.Text + "|" + doc.Version; err != nil || got != want {
			t.Errorf("%s: %q, err %v, want %q", address, got, err, want)
		}
	}
	if msg, err := c.Test(ctx, conn); err != nil || msg != "Read 1 of the connection's spaces." {
		t.Errorf("Test = %q, %v", msg, err)
	}
}

// Child pages are read one by one; what isn't a page (a folder, a board) and
// what isn't published is left out.
func TestConfluenceCloudChildren(t *testing.T) {
	t.Parallel()
	c, s, _ := cfCloudSetup(t, "ENG")
	kid := func(id, kind, status string) map[string]any {
		return map[string]any{"id": id, "type": kind, "status": status}
	}
	s.kids = []map[string]any{kid("101", "page", "current"), kid("102", "folder", "current"), kid("103", "page", "archived"), kid("104", "page", "current")}
	doc, err := sources.Fetch(context.Background(), c, "ENG:7+")
	if want := "Top.\n\n## Child 101\n\nText 101.\n\n## Child 104\n\nText 104."; err != nil || doc.Text != want || doc.Version != "3;101=1;104=1" {
		t.Errorf("doc %+v, err %v", doc, err)
	}
	s.kids = append(s.kids, kid("9", "page", "current")) // in HR
	if doc, err := sources.Fetch(context.Background(), c, "ENG:7+"); err == nil || strings.Contains(doc.Text, "secret pay") {
		t.Errorf("a child in another space: %q, err %v", doc.Text, err)
	}
	s.kids = nil
	for i := range 60 {
		s.kids = append(s.kids, kid(strconv.Itoa(200+i), "page", "current"))
	}
	if doc, err := sources.Fetch(context.Background(), c, "ENG:7+"); err != nil || !strings.HasSuffix(doc.Text, "Read the first 50 of 60 documents in this folder.") {
		t.Errorf("60 children: err %v, ends %q", err, doc.Text[max(0, len(doc.Text)-80):])
	}
}

// Nothing of a page outside the connection's spaces is used, whatever its
// address says, and the scope check knows each call.
func TestConfluenceCloudStaysInsideTheScope(t *testing.T) {
	t.Parallel()
	c, s, conn := cfCloudSetup(t, "ENG")
	if doc, err := sources.Fetch(context.Background(), c, "ENG:9"); err == nil || !strings.Contains(err.Error(), "isn't in the space ENG") || doc.Text != "" {
		t.Errorf("a page of another space: %+v, err %v", doc, err)
	}
	before := len(s.paths)
	if _, err := sources.Fetch(context.Background(), c, conn.Options["url"]+"/spaces/HR/pages/9"); err == nil || len(s.paths) != before {
		t.Errorf("a space that isn't listed: err %v after %d calls", err, len(s.paths)-before)
	}
	reaches := c.Spec().Reaches
	for call, want := range map[string]bool{
		"/api/v2/pages/7?body-format=export_view": true, "/api/v2/pages/7/direct-children?limit=250": true, "/api/v2/spaces?keys=ENG": true,
		"/api/v2/spaces": false, "/api/v2/spaces?keys=HR": false, "/api/v2/spaces?keys=ENG&keys=HR": false, "/api/v2/spaces?keys=ENG&ids=88": false,
		"/api/v2/pages": false, "/api/v2/spaces/88/pages": false, "/api/v2/pages/7/footer-comments": false,
	} {
		at, ok := reaches(integration.Request{URL: "https://acme.atlassian.net/wiki" + call, Header: http.Header{"X-Mergepace-Space": {"ENG"}}})
		if ok != want || ok && at.Entry != "ENG" {
			t.Errorf("%s: placed %v in %q, want %v", call, ok, at.Entry, want)
		}
	}
}

// What can't be read says what to do; a path Atlassian took away says that it
// is ours to fix.
func TestConfluenceCloudSaysWhatToDo(t *testing.T) {
	t.Parallel()
	c, _, conn := cfCloudSetup(t, "ENG\nOPS")
	base := conn.Options["url"]
	for address, want := range map[string]string{
		"ENG:12":                       "no page 12 in the space ENG",
		"OPS:12":                       "no space OPS that the token can see",
		base + "/x/D4AB":               "reads more than one",
		base + "/spaces/ENG/folder/12": "a Confluence folder",
	} {
		if _, err := sources.Fetch(context.Background(), c, address); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err %v, want one saying %q", address, err, want)
		}
	}
	if _, err := c.List(context.Background(), conn, "", 10); err == nil || !strings.Contains(err.Error(), "ours to fix") {
		t.Errorf("a path that is gone: %v", err)
	}
}

// An app's page is never taken for a web page, and a web page never for an
// app's.
func TestAppOf(t *testing.T) {
	t.Parallel()
	const id = "0123456789abcdef0123456789abcdef"
	for address, want := range map[string]string{
		"https://app.notion.com/p/Handbook-" + id:                                      "notion",
		"https://www.notion.so/Handbook-" + id + "+":                                   "notion",
		"https://acme.notion.site/Handbook-" + id:                                      "notion",
		"https://www.notion.com/help/share-your-work":                                  "",
		"https://notion.com.example.com/p/" + id:                                       "",
		"https://acme.atlassian.net/wiki/spaces/ENG/pages/7":                           "confluence",
		"https://wiki.example.com/wiki/spaces/ENG/pages/7":                             "",
		"https://docs.google.com/document/d/" + id + "/edit":                           "googledocs",
		"https://docs.google.com/document/d/e/2PACX-1vQabcdefghijklmnopqrstuvwxyz/pub": "",
		"https://acme.sharepoint.com/sites/eng/Shared/Rules.docx":                      "sharepoint",
		"https://example.com/handbook":                                                 "",
		"acme/app:docs/rules.md":                                                       "",
		"ENG:7":                                                                        "",
	} {
		got := ""
		if src, ok := sources.AppOf(address); ok {
			got = src.Name()
		}
		if got != want {
			t.Errorf("AppOf(%q) = %q, want %q", address, got, want)
		}
	}
}

// A folder's text is split at its files and nowhere else.
func TestFolderDocs(t *testing.T) {
	t.Parallel()
	folder := "Read the first 50 of 60 documents in this folder.\n\n## docs/a.md\n\n## Setup\n\nA\n\n## docs/a.md\n\n## docs/b.md\nB\n"
	names, bodies, ok := sources.FolderDocs("git", "acme/app:docs", folder)
	if !ok || !slices.Equal(names, []string{"docs/a.md", "docs/b.md"}) || !slices.Equal(bodies, []string{"## Setup\n\nA\n\n## docs/a.md", "B"}) {
		t.Errorf("a folder: %q %q %v", names, bodies, ok)
	}
	if names, _, ok := sources.FolderDocs("sharepoint", "https://acme.sharepoint.com/sites/eng/Rules", "## Rules.docx\n\nA\n\n## Notes\n\n## Plan.docx\n\nB"); !ok || !slices.Equal(names, []string{"Rules.docx", "Plan.docx"}) {
		t.Errorf("a SharePoint folder: %q %v", names, ok)
	}
	for _, one := range []struct{ source, address, text string }{
		{"web", "https://example.com/plan", "## Plan\n\nShip it."},
		{"git", "acme/app:docs/a.md", "## docs/a.md\n\nA"},
		{"git", "acme/app:docs", "## Setup\n\nA"},
		{"git", "acme/app:docs", ""},
		{"confluence", "ENG:7+", "## Child\n\nA"},
		{"nowhere", "x", "## a.md\n\nA"},
	} {
		if names, _, ok := sources.FolderDocs(one.source, one.address, one.text); ok {
			t.Errorf("%s %s read as a folder of %q", one.source, one.address, names)
		}
	}
}
